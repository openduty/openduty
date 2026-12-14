package api

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/web"
)

type browser struct {
	t    *testing.T
	c    *http.Client
	base string
}

func newBrowser(t *testing.T, e *env) *browser {
	mux := http.NewServeMux()
	ui := httptest.NewServer(mux)
	t.Cleanup(ui.Close)
	mux.Handle("/", e.s.Handler())
	(&web.Server{Store: e.store, Engine: e.s.Engine, BaseURL: ui.URL, Classic: true}).Routes(mux)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &browser{t: t, c: c, base: ui.URL}
}

func (b *browser) do(method, path string, form url.Values, origin string) (int, string, string) {
	b.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, b.base+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out), resp.Header.Get("Location")
}

func TestWebLoginListAckAndCSRF(t *testing.T) {
	e := newEnv(t)
	b := newBrowser(t, e)
	e.enqueue(trigger(e.svcTok, "web1"), 202)
	id := e.openIncidents()[0].ID

	// Anonymous users are sent to login.
	if code, _, loc := b.do("GET", "/", nil, ""); code != 303 || loc != "/login" {
		t.Fatalf("anon: %d %s", code, loc)
	}
	// A login POST from another origin is refused; so is a wrong password.
	if code, _, _ := b.do("POST", "/login", url.Values{"email": {e.email}, "password": {"correct-horse-1"}}, "https://evil.example"); code != 403 {
		t.Fatalf("cross-origin login: %d", code)
	}
	if code, body, _ := b.do("POST", "/login", url.Values{"email": {e.email}, "password": {"nope"}}, b.base); code != 401 || !strings.Contains(body, "Wrong email or password") {
		t.Fatalf("bad password: %d", code)
	}
	if code, _, _ := b.do("POST", "/login", url.Values{"email": {e.email}, "password": {"correct-horse-1"}}, b.base); code != 303 {
		t.Fatalf("login: %d", code)
	}
	code, body, _ := b.do("GET", "/", nil, "")
	if code != 200 || !strings.Contains(body, "db down") {
		t.Fatalf("list: %d %s", code, body)
	}
	// The incident title is escaped (HTML in an alert title must not run).
	e.enqueue(map[string]any{"routing_key": e.svcTok, "event_action": "trigger", "dedup_key": "xss",
		"payload": map[string]any{"summary": `<script>alert(1)</script>`, "source": "s", "severity": "critical"}}, 202)
	_, body, _ = b.do("GET", "/", nil, "")
	if strings.Contains(body, "<script>alert(1)") || !strings.Contains(body, "&lt;script&gt;") {
		t.Fatalf("title not escaped: %s", body)
	}
	// A cross-site POST that carries the cookie is still refused.
	if code, _, _ := b.do("POST", "/incidents/"+id+"/ack", nil, "https://evil.example"); code != 403 {
		t.Fatalf("cross-origin ack: %d", code)
	}
	if e.incidentState(id) != "triggered" {
		t.Fatal("cross-origin request acted")
	}
	if code, _, loc := b.do("POST", "/incidents/"+id+"/ack", nil, b.base); code != 303 || !strings.HasSuffix(loc, id) {
		t.Fatalf("ack: %d %s", code, loc)
	}
	if e.incidentState(id) != "acknowledged" {
		t.Fatal("not acknowledged")
	}
	// Acting again is harmless; unknown ids and actions 404.
	if code, _, _ := b.do("POST", "/incidents/"+id+"/ack", nil, b.base); code != 303 {
		t.Fatalf("repeat ack: %d", code)
	}
	if code, _, _ := b.do("POST", "/incidents/"+id+"/explode", nil, b.base); code != 404 {
		t.Fatalf("unknown action: %d", code)
	}
	if code, _, _ := b.do("GET", "/incidents/not-a-uuid", nil, ""); code != 404 {
		t.Fatalf("bad id: %d", code)
	}
	if code, _, _ := b.do("POST", "/incidents/"+id+"/resolve", url.Values{"note": {"rebooted"}}, b.base); code != 303 || e.incidentState(id) != "resolved" {
		t.Fatalf("resolve: %d", code)
	}
	// Sign out kills the session server-side.
	b.do("POST", "/logout", nil, b.base)
	if code, _, loc := b.do("GET", "/", nil, ""); code != 303 || loc != "/login" {
		t.Fatalf("after logout: %d %s", code, loc)
	}
}

func TestWebViewerCannotAct(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	b := newBrowser(t, e)
	e.enqueue(trigger(e.svcTok, "webv"), 202)
	id := e.openIncidents()[0].ID
	email := uniq("viewer") + "@x.test"
	uid, err := e.store.Register(ctx, "", email, "V", "correct-horse-1")
	if err != nil {
		t.Fatal(err)
	}
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1,$2,'viewer')`, uid, e.org)
		return err
	})
	b.do("POST", "/login", url.Values{"email": {email}, "password": {"correct-horse-1"}}, b.base)
	// The viewer belongs to a personal org as well as ours; select ours.
	b.do("POST", "/org", url.Values{"org": {e.org}}, b.base)
	_, body, _ := b.do("GET", "/incidents/"+id, nil, "")
	if strings.Contains(body, "Acknowledge") {
		t.Fatal("viewer is shown action buttons")
	}
	if code, _, _ := b.do("POST", "/incidents/"+id+"/ack", nil, b.base); code != 403 || e.incidentState(id) != "triggered" {
		t.Fatalf("viewer ack: %d", code)
	}
}
