package browserrun

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func chromeOrSkip(t *testing.T) string {
	t.Helper()
	p, err := FindChrome("")
	if err != nil {
		t.Skip("no Chrome or Chromium on this machine")
	}
	return p
}

// shop is a small test site: a login form, a button that works, one whose script is broken, one covered by an
// overlay, a page that answers 500 and a redirect to another host.
func shop(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `<!doctype html><title>Shop</title><body style="margin:0;background:#fff">
<h1>Shop</h1>
<input id="card" style="position:absolute;left:20px;top:120px;width:300px;height:40px;background:#ff0;color:#c00" autocomplete="off">
<input id="pw" type="password" style="position:absolute;left:20px;top:180px;width:300px;height:40px">
<button id="good" style="position:absolute;left:20px;top:240px" onclick="document.getElementById('out').textContent='Order confirmed'">Pay</button>
<button id="broken" style="position:absolute;left:120px;top:240px" onclick="undefinedFunction()">Pay (broken)</button>
<button id="covered" style="position:absolute;left:260px;top:240px" onclick="document.getElementById('out').textContent='Order confirmed'">Pay (covered)</button>
<div style="position:absolute;left:250px;top:230px;width:150px;height:60px;background:rgba(0,0,0,.01)"></div>
<p id="out" style="position:absolute;left:20px;top:300px"></p></body>`)
	})
	mux.HandleFunc("/boom", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "internal error", 500) })
	return httptest.NewServer(mux)
}

func journey(name string, base string, steps ...Step) *Journey {
	return &Journey{Name: name, CheckID: "c1", TokenEnv: "ODB_TEST_TOKEN", Steps: append([]Step{{Name: "Open the shop", Goto: base + "/"}}, steps...)}
}

func TestAWorkingJourneyPassesWithTimingPerStep(t *testing.T) {
	chrome := chromeOrSkip(t)
	site := shop(t)
	defer site.Close()
	j := journey("ok", site.URL,
		Step{Fill: "#card", Value: "4242"}, Step{Click: "#good"}, Step{Name: "Confirmation", WaitText: "Order confirmed", Timeout: "3s"}, Step{AssertNotText: "Error"})
	r := j.Run(context.Background(), chrome, true)
	if !r.OK || r.Infra != nil || len(r.Steps) != 5 || r.FailedStep != 0 || r.Screenshot != nil {
		t.Fatalf("%+v", r)
	}
	for _, s := range r.Steps {
		if !s.OK || s.MS < 0 {
			t.Fatalf("%+v", s)
		}
	}
	if r.Steps[3].Name != "Confirmation" || r.Steps[1].Name != "fill #card" {
		t.Fatalf("names: %+v", r.Steps)
	}
	p := r.Payload()
	if p["status"] != "ok" || p["screenshot"] != nil {
		t.Fatalf("%v", p)
	}
}

func TestABrokenButtonFailsTheStepThatNeedsItAndKeepsAMaskedScreenshot(t *testing.T) {
	chrome := chromeOrSkip(t)
	site := shop(t)
	defer site.Close()
	t.Setenv("ODB_SECRET", "hunter2-do-not-leak")
	j := journey("broken", site.URL,
		Step{Fill: "#card", ValueEnv: "ODB_SECRET"}, // a secret step: its field is blacked out without being listed
		Step{Fill: "#pw", Value: "p4ssw0rd-visible?"},
		Step{Click: "#broken"}, Step{Name: "Confirmation", WaitText: "Order confirmed", Timeout: "1s"})
	r := j.Run(context.Background(), chrome, true)
	if r.OK || r.FailedStep != 5 || r.Steps[4].OK || !strings.Contains(r.Steps[4].Error, `"Order confirmed" not found`) || !strings.Contains(r.Steps[4].Error, "within 1s") {
		t.Fatalf("%+v", r)
	}
	if !r.Steps[1].OK || !r.Steps[2].OK || !r.Steps[3].OK || r.Steps[4].MS < 900 {
		t.Fatalf("steps before the failure should pass, the failing one should show its wait: %+v", r.Steps)
	}
	if !strings.Contains(r.Message(), `step 5 "Confirmation" failed`) {
		t.Fatal(r.Message())
	}
	if !bytes.HasPrefix(r.Screenshot, []byte("\x89PNG")) || len(r.Screenshot) > maxScreenshot {
		t.Fatalf("screenshot: %d bytes", len(r.Screenshot))
	}
	img, err := png.Decode(bytes.NewReader(r.Screenshot))
	if err != nil {
		t.Fatal(err)
	}
	// The secret field was bright yellow; in the picture it is black, and so is the password field.
	for name, pt := range map[string][2]int{"secret field": {100, 140}, "password field": {100, 200}} {
		cr, cg, cb, _ := img.At(pt[0], pt[1]).RGBA()
		if cr>>8 > 40 || cg>>8 > 40 || cb>>8 > 40 {
			t.Errorf("%s is not blacked out: %d,%d,%d", name, cr>>8, cg>>8, cb>>8)
		}
	}
	if cr, _, _, _ := img.At(700, 100).RGBA(); cr>>8 < 200 {
		t.Error("the rest of the page should be left alone")
	}
	// Nothing typed travels in the report.
	body, _ := json.Marshal(r.Payload())
	for _, secret := range []string{"hunter2-do-not-leak", "p4ssw0rd-visible?"} {
		if bytes.Contains(body, []byte(secret)) {
			t.Fatalf("%q is in the payload", secret)
		}
	}
	p := r.Payload()
	if p["status"] != "critical" || p["screenshot"] == nil || p["details"].(map[string]any)["failed_step"] != 5 {
		t.Fatalf("%v", p)
	}
}

func TestAListedSelectorIsBlackedOutAndAnUnlistedFieldIsNot(t *testing.T) {
	chrome := chromeOrSkip(t)
	site := shop(t)
	defer site.Close()
	shot := func(mask []string) []byte {
		j := journey("mask", site.URL, Step{Fill: "#card", Value: "1234"}, Step{AssertText: "never on the page"})
		j.Mask = mask
		r := j.Run(context.Background(), chrome, true)
		if r.OK || r.Screenshot == nil {
			t.Fatalf("%+v", r)
		}
		return r.Screenshot
	}
	at := func(b []byte) (r, g, bl uint32) {
		img, err := png.Decode(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		r, g, bl, _ = img.At(100, 140).RGBA()
		return r >> 8, g >> 8, bl >> 8
	}
	if r, g, b := at(shot(nil)); r < 200 || g < 200 || b > 80 {
		t.Fatalf("an unlisted plain field should show as it is: %d,%d,%d", r, g, b)
	}
	if r, g, b := at(shot([]string{"#card"})); r > 40 || g > 40 || b > 40 {
		t.Fatalf("a listed field should be black: %d,%d,%d", r, g, b)
	}
}

func TestACoveredButtonAnErrorPageAndARedirectOffTheAllowedHostAreFailures(t *testing.T) {
	chrome := chromeOrSkip(t)
	site := shop(t)
	defer site.Close()
	cases := []struct {
		name string
		j    *Journey
		want string
	}{
		{"covered", journey("c", site.URL, Step{Click: "#covered", Timeout: "1s"}), "is covered by another element"},
		{"missing", journey("m", site.URL, Step{Click: "#nope", Timeout: "1s"}), "no element matches"},
		{"500", &Journey{Name: "e", CheckID: "c", TokenEnv: "X", Steps: []Step{{Goto: site.URL + "/boom"}}}, "HTTP 500"},
		{"unreachable", &Journey{Name: "u", CheckID: "c", TokenEnv: "X", Steps: []Step{{Goto: "http://127.0.0.1:1/"}}}, "could not load the page"},
	}
	for _, c := range cases {
		r := c.j.Run(context.Background(), chrome, true)
		if r.OK || r.Infra != nil || !strings.Contains(r.Steps[len(r.Steps)-1].Error, c.want) {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
	// A redirect to a host that is not allowed.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "elsewhere") }))
	defer other.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1), 302)
	}))
	defer redir.Close()
	j := &Journey{Name: "r", CheckID: "c", TokenEnv: "X", AllowHosts: []string{"127.0.0.1"}, Steps: []Step{{Goto: redir.URL}}}
	if r := j.Run(context.Background(), chrome, true); r.OK || !strings.Contains(r.Steps[0].Error, "not in allow_hosts") {
		t.Fatalf("%+v", r)
	}
}

func TestAJourneyThatRunsOutOfTimeFailsAtTheStepItWasOn(t *testing.T) {
	chrome := chromeOrSkip(t)
	site := shop(t)
	defer site.Close()
	j := journey("slow", site.URL, Step{WaitText: "never appears", Timeout: "60s"})
	j.Timeout = "5s"
	start := time.Now()
	r := j.Run(context.Background(), chrome, true)
	if r.OK || r.FailedStep != 2 || !strings.Contains(r.Steps[1].Error, "timed out after 5s") || time.Since(start) > 20*time.Second {
		t.Fatalf("%+v after %s", r, time.Since(start))
	}
}

func TestABrowserThatCannotStartReportsNothingBecauseItIsNotAVerdictOnTheSite(t *testing.T) {
	var hits int32
	od := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { atomic.AddInt32(&hits, 1) }))
	defer od.Close()
	t.Setenv("ODB_TEST_TOKEN", "tok")
	cfg := &Config{Server: od.URL, Chrome: "/usr/bin/false", Journeys: []Journey{*journey("x", "http://127.0.0.1:1")}}
	ok, err := Run(context.Background(), cfg, Options{Once: true})
	if err != nil || ok || atomic.LoadInt32(&hits) != 0 {
		t.Fatalf("ok=%v err=%v hits=%d", ok, err, hits)
	}
	if _, err := FindChrome("/nonexistent/chrome-xyz"); err != nil && !strings.Contains(err.Error(), "OPENDUTY_BROWSER") {
		t.Fatal(err)
	}
}

func TestRunReportsEachJourneyToItsCheckWithItsOwnToken(t *testing.T) {
	chrome := chromeOrSkip(t)
	site := shop(t)
	defer site.Close()
	type got struct {
		Path, Auth string
		Body       map[string]any
	}
	var mu sync.Mutex
	var seen []got
	od := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		seen = append(seen, got{r.URL.Path, r.Header.Get("Authorization"), m})
		mu.Unlock()
		_, _ = io.WriteString(w, `{"state":"up"}`)
	}))
	defer od.Close()
	t.Setenv("ODB_A", "token-a")
	t.Setenv("ODB_B", "token-b")
	a := journey("good", site.URL, Step{Click: "#good"}, Step{WaitText: "Order confirmed", Timeout: "3s"})
	a.CheckID, a.TokenEnv = "check-a", "ODB_A"
	b := journey("bad", site.URL, Step{Click: "#broken"}, Step{WaitText: "Order confirmed", Timeout: "1s"})
	b.CheckID, b.TokenEnv = "check-b", "ODB_B"
	cfg := &Config{Server: od.URL, NoSandbox: true, Chrome: chrome, Journeys: []Journey{*a, *b}}
	ok, err := Run(context.Background(), cfg, Options{Once: true})
	if err != nil || ok || len(seen) != 2 {
		t.Fatalf("ok=%v err=%v seen=%d", ok, err, len(seen))
	}
	if seen[0].Path != "/api/v1/checks/check-a/result" || seen[0].Auth != "Bearer token-a" || seen[0].Body["status"] != "ok" {
		t.Fatalf("%+v", seen[0])
	}
	if seen[1].Path != "/api/v1/checks/check-b/result" || seen[1].Auth != "Bearer token-b" || seen[1].Body["status"] != "critical" {
		t.Fatalf("%+v", seen[1])
	}
	shot, _ := base64.StdEncoding.DecodeString(seen[1].Body["screenshot"].(string))
	if !bytes.HasPrefix(shot, []byte("\x89PNG")) {
		t.Fatal("the failing result carries no picture")
	}
	// Dry run reports nothing.
	seen = nil
	if _, err := Run(context.Background(), cfg, Options{Once: true, DryRun: true}); err != nil || len(seen) != 0 {
		t.Fatalf("%v %d", err, len(seen))
	}
}

func TestTheReporterRetriesTransientFailuresAndStopsOnARefusal(t *testing.T) {
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch atomic.AddInt32(&n, 1) {
		case 1:
			w.WriteHeader(503)
		case 2:
			w.WriteHeader(429)
		default:
			w.WriteHeader(200)
		}
	}))
	defer srv.Close()
	rep := &Reporter{Server: srv.URL, Backoff: time.Millisecond}
	if err := rep.Report(context.Background(), "c1", "t", map[string]any{"status": "ok"}); err != nil || n != 3 {
		t.Fatalf("%v after %d", err, n)
	}
	refuse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "invalid token", 401) }))
	defer refuse.Close()
	n = 0
	rep = &Reporter{Server: refuse.URL, Backoff: time.Millisecond}
	err := rep.Report(context.Background(), "c1", "t", map[string]any{"status": "ok"})
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "invalid token") {
		t.Fatal(err)
	}
}

func TestConfigIsValidatedBeforeAnythingRuns(t *testing.T) {
	t.Setenv("ODB_TEST_TOKEN", "t")
	t.Setenv("ODB_PW", "p")
	good := func() *Config {
		return &Config{Server: "https://od.example", Journeys: []Journey{*journey("j", "https://shop.example", Step{Fill: "#a", ValueEnv: "ODB_PW", Secret: true}, Step{Click: "#b"})}}
	}
	if err := good().Validate(); err != nil {
		t.Fatal(err)
	}
	mut := map[string]func(c *Config){
		"server":          func(c *Config) { c.Server = "ftp://x" },
		"no journeys":     func(c *Config) { c.Journeys = nil },
		"name":            func(c *Config) { c.Journeys[0].Name = " " },
		"token env empty": func(c *Config) { c.Journeys[0].TokenEnv = "ODB_NOT_SET" },
		"every":           func(c *Config) { c.Journeys[0].Every = "5s" },
		"timeout":         func(c *Config) { c.Journeys[0].Timeout = "1h" },
		"two actions":     func(c *Config) { c.Journeys[0].Steps[1].Click = "#x"; c.Journeys[0].Steps[1].WaitText = "y" },
		"no action":       func(c *Config) { c.Journeys[0].Steps[1] = Step{Name: "nothing"} },
		"goto scheme":     func(c *Config) { c.Journeys[0].Steps[0].Goto = "file:///etc/passwd" },
		"goto host":       func(c *Config) { c.Journeys[0].AllowHosts = []string{"other.example"} },
		"fill both":       func(c *Config) { c.Journeys[0].Steps[1].Value = "v" },
		"fill neither":    func(c *Config) { c.Journeys[0].Steps[1].ValueEnv = "" },
		"value env empty": func(c *Config) { c.Journeys[0].Steps[1].ValueEnv = "ODB_NOT_SET" },
		"value on click":  func(c *Config) { c.Journeys[0].Steps[2].Value = "v" },
		"step timeout":    func(c *Config) { c.Journeys[0].Steps[2].Timeout = "5m" },
		"too many steps":  func(c *Config) { c.Journeys[0].Steps = append(c.Journeys[0].Steps, make([]Step, MaxSteps)...) },
		"viewport":        func(c *Config) { c.Journeys[0].Viewport = Viewport{Width: 9000, Height: 100} },
		"duplicate check": func(c *Config) { c.Journeys = append(c.Journeys, c.Journeys[0]) },
	}
	two := good()
	two.Journeys[0].Steps[2] = Step{Click: "#x", WaitText: "y"}
	if err := two.Validate(); err == nil {
		t.Error("a step with two actions was accepted")
	}
	for name, f := range mut {
		c := good()
		f(c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A misspelt key is refused rather than ignored.
	dir := t.TempDir()
	p := filepath.Join(dir, "b.json")
	_ = os.WriteFile(p, []byte(`{"server":"https://od.example","journeys":[{"name":"j","check_id":"c","token_env":"ODB_TEST_TOKEN","steps":[{"goto":"https://x.example","clck":"#a"}]}]}`), 0o600)
	if _, err := LoadConfig(p); err == nil || !strings.Contains(err.Error(), "clck") {
		t.Fatalf("%v", err)
	}
}

func TestStepLabelsNeverContainTypedValues(t *testing.T) {
	s := Step{Fill: "#pw", Value: "super-secret"}
	if l := s.label(); strings.Contains(l, "super-secret") || l != "fill #pw" {
		t.Fatal(l)
	}
	if (Step{Name: "Log in", Fill: "#a", Value: "x"}).label() != "Log in" {
		t.Fatal("a given name wins")
	}
}

func TestAFailureMessageIsCutToWhatOpenDutyAccepts(t *testing.T) {
	r := Result{FailedStep: 1, Steps: []StepResult{{Name: "x", Error: strings.Repeat("é", 900)}}}
	if n := len([]rune(r.Payload()["message"].(string))); n > 500 {
		t.Fatalf("%d", n)
	}
}

func TestAFailureWithoutAPictureSendsNoScreenshotField(t *testing.T) {
	r := Result{FailedStep: 1, Steps: []StepResult{{Name: "x", Error: "boom"}}}
	if _, ok := r.Payload()["screenshot"]; ok {
		t.Fatal("an empty screenshot field was sent")
	}
	r.Screenshot = []byte("\x89PNG....")
	if _, ok := r.Payload()["screenshot"]; !ok {
		t.Fatal("the screenshot was dropped")
	}
}
