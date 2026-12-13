package browserrun

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// maxScreenshot matches what OpenDuty accepts.
const maxScreenshot = 512 * 1024

// page is one browser tab driven over DevTools.
type page struct {
	c      *cdp
	mu     sync.Mutex
	loaded chan struct{}
	status map[string]int // loaderId -> HTTP status of the document
}

func openPage(ctx context.Context, wsURL string, vp Viewport) (*page, error) {
	c, err := dialCDP(ctx, wsURL)
	if err != nil {
		return nil, fmt.Errorf("connect to the browser: %w", err)
	}
	p := &page{c: c, loaded: make(chan struct{}, 8), status: map[string]int{}}
	c.onEvent = p.event
	var tgt struct {
		TargetID string `json:"targetId"`
	}
	if err := c.call(ctx, "Target.createTarget", map[string]any{"url": "about:blank"}, &tgt); err != nil {
		c.close()
		return nil, err
	}
	var att struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.call(ctx, "Target.attachToTarget", map[string]any{"targetId": tgt.TargetID, "flatten": true}, &att); err != nil {
		c.close()
		return nil, err
	}
	c.session = att.SessionID
	for _, m := range []string{"Page.enable", "Runtime.enable", "Network.enable"} {
		if err := c.call(ctx, m, nil, nil); err != nil {
			c.close()
			return nil, err
		}
	}
	_ = c.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{"width": vp.Width, "height": vp.Height, "deviceScaleFactor": 1, "mobile": false}, nil)
	return p, nil
}

func (p *page) close() { p.c.close() }

func (p *page) event(method string, params json.RawMessage) {
	switch method {
	case "Page.loadEventFired":
		select {
		case p.loaded <- struct{}{}:
		default:
		}
	case "Network.responseReceived":
		var e struct {
			LoaderID string `json:"loaderId"`
			Type     string `json:"type"`
			Response struct {
				Status int `json:"status"`
			} `json:"response"`
		}
		if json.Unmarshal(params, &e) == nil && e.Type == "Document" {
			p.mu.Lock()
			p.status[e.LoaderID] = e.Response.Status
			p.mu.Unlock()
		}
	}
}

// eval runs a JavaScript expression in the page and decodes its JSON value into out.
func (p *page) eval(ctx context.Context, expr string, out any) error {
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception *struct {
			Text      string `json:"text"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := p.c.call(ctx, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true}, &r); err != nil {
		return err
	}
	if r.Exception != nil {
		return errors.New("the page script failed")
	}
	if out != nil && len(r.Result.Value) > 0 {
		return json.Unmarshal(r.Result.Value, out)
	}
	return nil
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

// poll calls fn every 100 ms until it reports done or the timeout passes; the last reason becomes the error.
func poll(ctx context.Context, timeout time.Duration, fn func() (done bool, why string, err error)) error {
	deadline := time.Now().Add(timeout)
	for {
		done, why, err := fn()
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		if !time.Now().Before(deadline) {
			return errors.New(why)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (p *page) do(ctx context.Context, j *Journey, s Step, timeout time.Duration, mask *[]string) error {
	kind, arg := s.action()
	switch kind {
	case "goto":
		return p.gotoURL(ctx, j, arg, timeout)
	case "fill":
		val := s.Value
		if s.ValueEnv != "" {
			val = os.Getenv(s.ValueEnv)
		}
		if s.Secret || s.ValueEnv != "" {
			*mask = append(*mask, arg)
		}
		return p.fill(ctx, arg, val, timeout)
	case "click":
		return p.click(ctx, arg, timeout)
	case "wait_text", "assert_text":
		if kind == "assert_text" && s.Timeout == "" {
			timeout = 0
		}
		return poll(ctx, timeout, func() (bool, string, error) {
			var ok bool
			if err := p.eval(ctx, `document.body ? document.body.innerText.includes(`+js(arg)+`) : false`, &ok); err != nil {
				return false, "", err
			}
			return ok, fmt.Sprintf("text %q not found on the page", arg) + within(timeout), nil
		})
	case "assert_not_text":
		var ok bool
		if err := p.eval(ctx, `document.body ? document.body.innerText.includes(`+js(arg)+`) : false`, &ok); err != nil {
			return err
		}
		if ok {
			return fmt.Errorf("text %q is on the page", arg)
		}
		return nil
	}
	return errors.New("unknown step")
}

func within(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return fmt.Sprintf(" within %s", d)
}

func (p *page) gotoURL(ctx context.Context, j *Journey, raw string, timeout time.Duration) error {
	if timeout < 15*time.Second {
		timeout = 15 * time.Second // loading a page takes longer than finding a button
	}
	for len(p.loaded) > 0 {
		<-p.loaded
	}
	var nav struct {
		LoaderID  string `json:"loaderId"`
		ErrorText string `json:"errorText"`
	}
	if err := p.c.call(ctx, "Page.navigate", map[string]any{"url": raw}, &nav); err != nil {
		return err
	}
	if nav.ErrorText != "" {
		return fmt.Errorf("could not load the page: %s", strings.TrimPrefix(nav.ErrorText, "net::"))
	}
	select {
	case <-p.loaded:
	case <-time.After(timeout):
		return fmt.Errorf("the page did not finish loading within %s", timeout)
	case <-ctx.Done():
		return ctx.Err()
	}
	p.mu.Lock()
	st := p.status[nav.LoaderID]
	p.mu.Unlock()
	if st >= 400 {
		return fmt.Errorf("the page answered HTTP %d", st)
	}
	return p.checkHost(ctx, j)
}

// checkHost fails a step that ended on a host outside allow_hosts (a redirect, a link followed).
func (p *page) checkHost(ctx context.Context, j *Journey) error {
	if len(j.AllowHosts) == 0 {
		return nil
	}
	var href string
	if err := p.eval(ctx, `location.href`, &href); err != nil {
		return err
	}
	if u, err := url.Parse(href); err == nil && href != "about:blank" && !j.hostAllowed(u.Hostname()) {
		return fmt.Errorf("the browser ended up on %s, which is not in allow_hosts", u.Hostname())
	}
	return nil
}

func (p *page) fill(ctx context.Context, sel, value string, timeout time.Duration) error {
	err := poll(ctx, timeout, func() (bool, string, error) {
		var r string
		err := p.eval(ctx, `(()=>{const e=document.querySelector(`+js(sel)+`);if(!e)return 'no element matches';const r=e.getBoundingClientRect();if(!(r.width>0&&r.height>0))return 'is not visible';if(e.disabled||e.readOnly)return 'is disabled';e.scrollIntoView({block:'center'});e.focus();if(e.select)e.select();return 'ok'})()`, &r)
		return r == "ok", fmt.Sprintf("%s: %s", sel, r) + within(timeout), err
	})
	if err != nil {
		return err
	}
	if value == "" {
		return p.eval(ctx, `(()=>{const e=document.activeElement;e.value='';e.dispatchEvent(new Event('input',{bubbles:true}));e.dispatchEvent(new Event('change',{bubbles:true}))})()`, nil)
	}
	return p.c.call(ctx, "Input.insertText", map[string]any{"text": value}, nil)
}

func (p *page) click(ctx context.Context, sel string, timeout time.Duration) error {
	var x, y float64
	err := poll(ctx, timeout, func() (bool, string, error) {
		var r struct {
			S    string `json:"s"`
			X, Y float64
		}
		err := p.eval(ctx, `(()=>{const e=document.querySelector(`+js(sel)+`);if(!e)return {s:'no element matches'};e.scrollIntoView({block:'center',inline:'center'});const r=e.getBoundingClientRect();if(!(r.width>0&&r.height>0))return {s:'is not visible'};if(e.disabled)return {s:'is disabled'};const x=r.left+r.width/2,y=r.top+r.height/2;const t=document.elementFromPoint(x,y);if(!t||!(t===e||e.contains(t)))return {s:'is covered by another element'};return {s:'ok',x:x,y:y}})()`, &r)
		x, y = r.X, r.Y
		return r.S == "ok", fmt.Sprintf("%s: %s", sel, r.S) + within(timeout), err
	})
	if err != nil {
		return err
	}
	// A real mouse click at the element's centre, as a visitor would make it: a button that is covered, or whose
	// script is broken, fails here like it fails for a person.
	for _, ev := range []map[string]any{
		{"type": "mouseMoved", "x": x, "y": y},
		{"type": "mousePressed", "x": x, "y": y, "button": "left", "clickCount": 1},
		{"type": "mouseReleased", "x": x, "y": y, "button": "left", "clickCount": 1},
	} {
		if err := p.c.call(ctx, "Input.dispatchMouseEvent", ev, nil); err != nil {
			return err
		}
	}
	// Give the page a moment to react (navigation, a script) before the next step looks at it.
	select {
	case <-time.After(150 * time.Millisecond):
	case <-ctx.Done():
	}
	return nil
}

const maskScript = `(sels=>{for(const s of sels){let n;try{n=document.querySelectorAll(s)}catch(_){continue}n.forEach(e=>{if(e.matches('input,textarea,select')){try{e.value=''}catch(_){}e.setAttribute('placeholder','');for(const [k,v] of [['background','#000'],['color','transparent'],['border-color','#000']])e.style.setProperty(k,v,'important')}else{e.style.setProperty('visibility','hidden','important')}})}})`

// screenshot takes a PNG of the visible page with every password field and listed selector blacked out first.
// It returns nil when no picture could be made or it would be too large to send.
func (p *page) screenshot(ctx context.Context, mask []string) []byte {
	sels := append([]string{"input[type=password]"}, mask...)
	_ = p.eval(ctx, maskScript+`(`+js(sels)+`)`, nil)
	for _, scale := range []float64{1, 0.5} {
		params := map[string]any{"format": "png"}
		if scale != 1 {
			var m struct {
				V struct{ ClientWidth, ClientHeight float64 } `json:"cssVisualViewport"`
			}
			if p.c.call(ctx, "Page.getLayoutMetrics", nil, &m) != nil || m.V.ClientWidth == 0 {
				return nil
			}
			params["clip"] = map[string]any{"x": 0, "y": 0, "width": m.V.ClientWidth, "height": m.V.ClientHeight, "scale": scale}
		}
		var r struct {
			Data string `json:"data"`
		}
		if err := p.c.call(ctx, "Page.captureScreenshot", params, &r); err != nil {
			return nil
		}
		b, err := base64.StdEncoding.DecodeString(r.Data)
		if err == nil && len(b) > 0 && len(b) <= maxScreenshot {
			return b
		}
	}
	return nil
}
