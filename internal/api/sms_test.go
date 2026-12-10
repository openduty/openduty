package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/openduty/openduty/internal/notify"
	"github.com/openduty/openduty/internal/timerq"
	"github.com/openduty/openduty/internal/twilio"
)

const twToken = "tw-auth-token"

// providerMock records what core sends to the (mock) Twilio-compatible API.
type providerMock struct {
	mu    sync.Mutex
	calls []url.Values
	auth  []string
	paths []string
}

func (p *providerMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	v, _ := url.ParseQuery(string(b))
	p.mu.Lock()
	p.calls, p.paths = append(p.calls, v), append(p.paths, r.URL.Path)
	u, pw, _ := r.BasicAuth()
	p.auth = append(p.auth, u+":"+pw)
	p.mu.Unlock()
	w.Write([]byte(`{"sid":"SM123"}`))
}

// deliverVia runs timers and a notify worker whose "sms" and "voice" adapters talk to the mock provider.
func (e *env) deliverVia(prov *httptest.Server) {
	e.t.Helper()
	ctx := context.Background()
	cfg := notify.Config{BaseURL: e.s.BaseURL, Signer: e.s.Signer}
	api := notify.TwilioAPI{Cfg: cfg, SID: "ACsid", Token: twToken, From: "+15559990000", Base: prov.URL}
	tw := &timerq.Worker{ID: "t", Store: e.store, ClaimPool: e.claim, Handlers: e.s.Engine.Handlers()}
	e.drain(tw)
	nw := &notify.Worker{ID: "n", Store: e.store, ClaimPool: e.claim, Cfg: cfg,
		Notifiers: map[string]notify.Notifier{"sms": notify.SMS{API: api}, "voice": notify.Voice{API: api}}}
	for i := 0; i < 5; i++ {
		if n, err := nw.RunOnce(ctx); err != nil {
			e.t.Fatal(err)
		} else if n == 0 {
			break
		}
	}
}

// postSigned sends a provider-style webhook with a valid signature.
func (e *env) postSigned(path string, form url.Values, token string) (int, string) {
	e.t.Helper()
	full := e.s.BaseURL + path
	req, _ := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if token != "" {
		req.Header.Set("X-Twilio-Signature", twilio.Signature(token, full, form))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestSMSDeliveryCarriesReplyCodeAndReplyAcknowledges(t *testing.T) {
	e := newEnv(t)
	e.s.TwilioAuthToken = twToken
	pm := &providerMock{}
	prov := httptest.NewServer(pm)
	defer prov.Close()
	e.enqueue(trigger(e.svcTok, "sms1"), 202)
	e.deliverVia(prov)

	if len(pm.calls) != 1 || !strings.HasSuffix(pm.paths[0], "/Accounts/ACsid/Messages.json") || pm.auth[0] != "ACsid:"+twToken {
		t.Fatalf("provider calls: %v %v", pm.paths, pm.auth)
	}
	sent := pm.calls[0]
	id := e.openIncidents()[0].ID
	code := e.s.Signer.SMSCode(id)
	if sent.Get("To") != "+15550001" || sent.Get("From") != "+15559990000" || !strings.Contains(sent.Get("Body"), "ACK "+code) {
		t.Fatalf("sms: %v", sent)
	}
	// Unsigned and wrongly signed webhooks are refused before anything is read.
	reply := url.Values{"From": {"+15550001"}, "Body": {"ACK " + code}}
	if c, _ := e.postSigned("/webhooks/sms", reply, ""); c != 403 {
		t.Fatalf("unsigned: %d", c)
	}
	if c, _ := e.postSigned("/webhooks/sms", reply, "wrong-token"); c != 403 {
		t.Fatalf("wrong signature: %d", c)
	}
	if st := e.incidentState(id); st != "triggered" {
		t.Fatalf("refused webhook still acted: %s", st)
	}
	// A reply from a number that was never notified does nothing.
	stranger := url.Values{"From": {"+15557776666"}, "Body": {"ACK " + code}}
	if c, body := e.postSigned("/webhooks/sms", stranger, twToken); c != 200 || !strings.Contains(body, "No matching open incident") {
		t.Fatalf("stranger: %d %s", c, body)
	}
	if st := e.incidentState(id); st != "triggered" {
		t.Fatalf("stranger acknowledged: %s", st)
	}
	// Free text is not a command.
	if _, body := e.postSigned("/webhooks/sms", url.Values{"From": {"+15550001"}, "Body": {"please ack the thing"}}, twToken); !strings.Contains(body, "Reply ACK") {
		t.Fatalf("free text: %s", body)
	}
	if st := e.incidentState(id); st != "triggered" {
		t.Fatal("free text acted")
	}
	// A wrong code does not match; the right one acknowledges.
	if _, body := e.postSigned("/webhooks/sms", url.Values{"From": {"+15550001"}, "Body": {"ACK ZZZZ"}}, twToken); !strings.Contains(body, "No matching") {
		t.Fatalf("wrong code: %s", body)
	}
	c, body := e.postSigned("/webhooks/sms", reply, twToken)
	if c != 200 || !strings.Contains(body, "Acknowledged") || !strings.Contains(body, "<Response>") {
		t.Fatalf("ack reply: %d %s", c, body)
	}
	if st := e.incidentState(id); st != "acknowledged" {
		t.Fatalf("state %s", st)
	}
	// The actor is recorded with a masked number, never the full one.
	var tl struct {
		Events []struct{ Actor string } `json:"events"`
	}
	raw := e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, &tl)
	if !strings.Contains(string(raw), "sms:…0001") || strings.Contains(string(raw), "+15550001") {
		t.Fatalf("actor/mask: %s", raw)
	}
}

func TestSMSCodelessReplyOnlyWorksWithExactlyOneOpenIncident(t *testing.T) {
	e := newEnv(t)
	e.s.TwilioAuthToken = twToken
	prov := httptest.NewServer(&providerMock{})
	defer prov.Close()
	e.enqueue(trigger(e.svcTok, "one"), 202)
	e.enqueue(trigger(e.svcTok, "two"), 202)
	e.deliverVia(prov)
	_, body := e.postSigned("/webhooks/sms", url.Values{"From": {"+15550001"}, "Body": {"ack"}}, twToken)
	if !strings.Contains(body, "More than one incident") {
		t.Fatalf("ambiguous reply acted: %s", body)
	}
	for _, i := range e.openIncidents() {
		if i.State != "triggered" {
			t.Fatalf("ambiguous reply changed %s", i.ID)
		}
	}
	// Resolving one with its code leaves exactly one, after which "ack" is unambiguous.
	first := e.openIncidents()[0].ID
	e.postSigned("/webhooks/sms", url.Values{"From": {"+15550001"}, "Body": {"RES " + e.s.Signer.SMSCode(first)}}, twToken)
	if _, body := e.postSigned("/webhooks/sms", url.Values{"From": {"+15550001"}, "Body": {"1"}}, twToken); !strings.Contains(body, "Acknowledged") {
		t.Fatalf("single-incident ack: %s", body)
	}
}

func TestVoiceCallCarriesTokensAndKeypressActs(t *testing.T) {
	e := newEnv(t)
	e.s.TwilioAuthToken = twToken
	ctx := context.Background()
	// Make this user's plan use voice instead of sms.
	var vm struct{ ID string }
	e.call("POST", "/api/v1/me/contact-methods", e.token, map[string]any{"kind": "voice", "address": "+15550002"}, 201, &vm)
	e.call("POST", "/api/v1/me/notification-rules", e.token, map[string]any{"contact_method_id": vm.ID, "delay_seconds": 0}, 201, nil)
	pm := &providerMock{}
	prov := httptest.NewServer(pm)
	defer prov.Close()
	e.enqueue(trigger(e.svcTok, "voice1"), 202)
	e.deliverVia(prov)
	_ = ctx

	var twiml string
	for i, p := range pm.paths {
		if strings.HasSuffix(p, "/Calls.json") {
			twiml = pm.calls[i].Get("Twiml")
		}
	}
	if twiml == "" || !strings.Contains(twiml, "Press 1 to acknowledge") || !strings.Contains(twiml, "/webhooks/voice?") {
		t.Fatalf("twiml: %q", twiml)
	}
	// Pull the signed gather URL out of the TwiML the way the provider would.
	start := strings.Index(twiml, `action="`) + len(`action="`)
	action := strings.ReplaceAll(twiml[start:start+strings.Index(twiml[start:], `"`)], "&amp;", "&")
	path := strings.TrimPrefix(action, e.s.BaseURL)
	id := e.openIncidents()[0].ID

	if c, _ := e.postSigned(path, url.Values{"Digits": {"1"}, "To": {"+15550002"}}, ""); c != 403 {
		t.Fatalf("unsigned keypress: %d", c)
	}
	if _, body := e.postSigned(path, url.Values{"Digits": {"9"}, "To": {"+15550002"}}, twToken); !strings.Contains(body, "not one of the options") {
		t.Fatalf("bad digit: %s", body)
	}
	if st := e.incidentState(id); st != "triggered" {
		t.Fatal("bad digit acted")
	}
	// A tampered action token is refused even with a valid provider signature.
	bad := strings.Replace(path, "a=", "a=x", 1)
	if _, body := e.postSigned(bad, url.Values{"Digits": {"1"}, "To": {"+15550002"}}, twToken); !strings.Contains(body, "no longer valid") {
		t.Fatalf("tampered token: %s", body)
	}
	if _, body := e.postSigned(path, url.Values{"Digits": {"1"}, "To": {"+15550002"}}, twToken); !strings.Contains(body, "Acknowledged") {
		t.Fatalf("ack keypress: %s", body)
	}
	if st := e.incidentState(id); st != "acknowledged" {
		t.Fatalf("state %s", st)
	}
	if _, body := e.postSigned(path, url.Values{"Digits": {"3"}, "To": {"+15550002"}}, twToken); !strings.Contains(body, "Resolved") {
		t.Fatalf("resolve keypress: %s", body)
	}
}
