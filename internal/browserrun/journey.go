package browserrun

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

// Config is the runner's file: where OpenDuty is, and the journeys to run.
type Config struct {
	Server    string    `json:"server"`     // https://duty.example.com
	Chrome    string    `json:"chrome"`     // optional path to the browser
	NoSandbox bool      `json:"no_sandbox"` // needed when the browser runs as root in a container
	Journeys  []Journey `json:"journeys"`
}

// Journey is one scheduled run: an ordered list of steps, reported to one external check.
type Journey struct {
	Name     string   `json:"name"`
	CheckID  string   `json:"check_id"`
	TokenEnv string   `json:"token_env"` // the environment variable holding the check's result token
	Every    string   `json:"every"`     // 1m..24h, default 5m
	Timeout  string   `json:"timeout"`   // the whole journey, default 90s, at most 5m
	Viewport Viewport `json:"viewport"`
	// AllowHosts, when set, limits navigation to these hosts: a step that would load anything else fails.
	AllowHosts []string `json:"allow_hosts"`
	// Mask lists CSS selectors blacked out in the failure screenshot, on top of every password field and every
	// field a secret step fills.
	Mask  []string `json:"mask"`
	Steps []Step   `json:"steps"`
}

type Viewport struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// Step is exactly one action. Waits poll until the Timeout (default 10s).
type Step struct {
	Name          string `json:"name"`
	Goto          string `json:"goto"`
	Fill          string `json:"fill"`  // selector of the field
	Value         string `json:"value"` // what to type
	ValueEnv      string `json:"value_env"`
	Secret        bool   `json:"secret"` // the value is a secret: it is masked in the screenshot and never reported
	Click         string `json:"click"`
	WaitText      string `json:"wait_text"`
	AssertText    string `json:"assert_text"`
	AssertNotText string `json:"assert_not_text"`
	Timeout       string `json:"timeout"`
}

const (
	MaxSteps       = 30
	defaultStepTO  = 10 * time.Second
	defaultJourney = 90 * time.Second
	maxJourney     = 5 * time.Minute
)

func (s Step) action() (kind, arg string) {
	n := 0
	for k, v := range map[string]string{"goto": s.Goto, "fill": s.Fill, "click": s.Click, "wait_text": s.WaitText, "assert_text": s.AssertText, "assert_not_text": s.AssertNotText} {
		if v != "" {
			n++
			kind, arg = k, v
		}
	}
	if n != 1 {
		return "", ""
	}
	return kind, arg
}

// label is the step's name in results: its own, or what it does. It never contains a typed value.
func (s Step) label() string {
	if s.Name != "" {
		return s.Name
	}
	k, a := s.action()
	if k == "" {
		return "step"
	}
	return strings.ReplaceAll(k, "_", " ") + " " + a
}

func parseDur(v string, def, min, max time.Duration) (time.Duration, error) {
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < min || d > max {
		return 0, fmt.Errorf("%q is not a duration between %s and %s", v, min, max)
	}
	return d, nil
}

// Validate checks a journey before it ever runs, so a typo is found at start-up and not at 3 a.m.
func (j *Journey) Validate() error {
	if strings.TrimSpace(j.Name) == "" {
		return errors.New("a journey needs a name")
	}
	if j.CheckID == "" || j.TokenEnv == "" {
		return errors.New("check_id and token_env are required")
	}
	if os.Getenv(j.TokenEnv) == "" {
		return fmt.Errorf("the environment variable %s (token_env) is empty", j.TokenEnv)
	}
	if _, err := parseDur(j.Every, 5*time.Minute, time.Minute, 24*time.Hour); err != nil {
		return fmt.Errorf("every: %w", err)
	}
	if _, err := parseDur(j.Timeout, defaultJourney, 5*time.Second, maxJourney); err != nil {
		return fmt.Errorf("timeout: %w", err)
	}
	if len(j.Steps) == 0 || len(j.Steps) > MaxSteps {
		return fmt.Errorf("a journey has 1 to %d steps", MaxSteps)
	}
	for i, s := range j.Steps {
		k, a := s.action()
		if k == "" {
			return fmt.Errorf("step %d: give exactly one of goto, fill, click, wait_text, assert_text, assert_not_text", i+1)
		}
		if _, err := parseDur(s.Timeout, defaultStepTO, 0, time.Minute); err != nil {
			return fmt.Errorf("step %d: timeout: %w", i+1, err)
		}
		if k == "goto" {
			u, err := url.Parse(a)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return fmt.Errorf("step %d: goto must be an http or https address", i+1)
			}
			if !j.hostAllowed(u.Hostname()) {
				return fmt.Errorf("step %d: %s is not in allow_hosts", i+1, u.Hostname())
			}
		}
		if k == "fill" && (s.Value == "") == (s.ValueEnv == "") {
			return fmt.Errorf("step %d: fill needs exactly one of value and value_env", i+1)
		}
		if s.ValueEnv != "" && os.Getenv(s.ValueEnv) == "" {
			return fmt.Errorf("step %d: the environment variable %s (value_env) is empty", i+1, s.ValueEnv)
		}
		if k != "fill" && (s.Value != "" || s.ValueEnv != "" || s.Secret) {
			return fmt.Errorf("step %d: value, value_env and secret belong to fill steps", i+1)
		}
	}
	if j.Viewport.Width < 0 || j.Viewport.Height < 0 || j.Viewport.Width > 3840 || j.Viewport.Height > 2160 {
		return errors.New("viewport is at most 3840x2160")
	}
	return nil
}

func (j *Journey) hostAllowed(h string) bool {
	if len(j.AllowHosts) == 0 {
		return true
	}
	for _, a := range j.AllowHosts {
		if strings.EqualFold(a, h) {
			return true
		}
	}
	return false
}

// StepResult is one step as reported. Error holds the reason, never a typed value.
type StepResult struct {
	Name  string `json:"name"`
	OK    bool   `json:"ok"`
	MS    int    `json:"ms"`
	Error string `json:"error,omitempty"`
}

// Result is a whole run.
type Result struct {
	OK         bool
	Steps      []StepResult
	FailedStep int // 1-based, 0 when OK
	TotalMS    int
	Screenshot []byte // PNG of the page at the failed step, masked; nil when OK or none could be taken
	// Infra is set when the browser itself could not run. That is not a verdict on the site, so nothing is
	// reported: the check goes quiet, which OpenDuty raises as a missing result.
	Infra error
}

// Message is the one line shown with a failing result.
func (r Result) Message() string {
	if r.OK || r.FailedStep == 0 {
		return ""
	}
	s := r.Steps[r.FailedStep-1]
	return fmt.Sprintf("step %d %q failed: %s", r.FailedStep, s.Name, s.Error)
}

// Payload builds the body for POST /api/v1/checks/{id}/result.
func (r Result) Payload() map[string]any {
	p := map[string]any{"status": "ok", "latency_ms": min(r.TotalMS, 600000),
		"details": map[string]any{"steps": r.Steps}}
	if !r.OK {
		p["status"] = "critical"
		msg := r.Message()
		if rs := []rune(msg); len(rs) > 500 {
			msg = string(rs[:499]) + "…"
		}
		p["message"] = msg
		p["details"] = map[string]any{"steps": r.Steps, "failed_step": r.FailedStep}
		if len(r.Screenshot) > 0 {
			p["screenshot"] = base64.StdEncoding.EncodeToString(r.Screenshot)
		}
	}
	return p
}

// Run executes the journey in a fresh browser.
func (j *Journey) Run(ctx context.Context, chromePath string, noSandbox bool) Result {
	to, _ := parseDur(j.Timeout, defaultJourney, 5*time.Second, maxJourney)
	ctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	vp := j.Viewport
	if vp.Width == 0 {
		vp.Width = 1280
	}
	if vp.Height == 0 {
		vp.Height = 800
	}
	start := time.Now()
	bw, err := launch(ctx, launchOpts{Path: chromePath, Width: vp.Width, Height: vp.Height, NoSandbox: noSandbox})
	if err != nil {
		return Result{Infra: err}
	}
	defer bw.close()
	pg, err := openPage(ctx, bw.ws, vp)
	if err != nil {
		return Result{Infra: err}
	}
	defer pg.close()

	res := Result{OK: true}
	mask := append([]string{}, j.Mask...)
	for i, s := range j.Steps {
		t0 := time.Now()
		sr := StepResult{Name: s.label(), OK: true}
		stepTO, _ := parseDur(s.Timeout, defaultStepTO, 0, time.Minute)
		if err := pg.do(ctx, j, s, stepTO, &mask); err != nil {
			sr.OK, sr.Error = false, err.Error()
			if ctx.Err() != nil {
				sr.Error = fmt.Sprintf("the journey timed out after %s", to)
			}
		}
		sr.MS = int(time.Since(t0).Milliseconds())
		res.Steps = append(res.Steps, sr)
		if !sr.OK {
			res.OK, res.FailedStep = false, i+1
			// The context may be the thing that ran out; the picture is worth a few more seconds.
			sctx, scancel := context.WithTimeout(context.Background(), 8*time.Second)
			res.Screenshot = pg.screenshot(sctx, mask)
			scancel()
			break
		}
	}
	res.TotalMS = int(time.Since(start).Milliseconds())
	return res
}
