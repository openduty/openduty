package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/status"
	"github.com/openduty/openduty/internal/web"
)

// entry builds the server the way the binary does: the API underneath, the plain pages (not the default) and the
// status pages on top, behind the custom-host wrapper.
func entry(t *testing.T, e *env, classic bool) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("/", e.s.Handler())
	(&web.Server{Store: e.store, Engine: e.s.Engine, BaseURL: "https://od.test", Classic: classic}).Routes(mux)
	st := &status.Server{Pool: e.poolForStatus(), SingleOrg: false}
	st.Routes(mux)
	srv := httptest.NewServer(st.HostHandler(mux, "od.test"))
	t.Cleanup(srv.Close)
	return srv
}

func noFollow(t *testing.T, method, url string, hdr map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, url, nil)
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
		} else {
			req.Header.Set(k, v)
		}
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func TestTheStyledAppIsTheEntryAndTheOldAddressesLeadToIt(t *testing.T) {
	e := newEnv(t)
	srv := entry(t, e, false)
	id := "3f1c0a9e-1111-4222-8333-444455556666"
	for path, want := range map[string]string{
		"/":                               "/app/",
		"/login":                          "/app/login/",
		"/login/sso":                      "/app/login/?sso=1",
		"/agents":                         "/app/agents/",
		"/incidents/" + id:                "/app/incidents/detail/?id=" + id,
		"/incidents/not-an-id":            "/app/incidents/",
		"/incidents/" + id + "%0d%0aX: y": "/app/incidents/",
	} {
		resp := noFollow(t, "GET", srv.URL+path, nil)
		loc := resp.Header.Get("Location")
		if resp.StatusCode != http.StatusFound || loc != want {
			t.Errorf("%s: %d %q, want %q", path, resp.StatusCode, loc, want)
		}
		if resp.Header.Get("Set-Cookie") != "" || !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
			t.Errorf("%s: cookie or caching: %v", path, resp.Header)
		}
		// Relative, so a reverse proxy or any host name keeps working.
		if u, _ := url.Parse(loc); u.Host != "" || u.Scheme != "" {
			t.Errorf("%s: not relative: %q", path, loc)
		}
	}
	// Behind a proxy that rewrites the host and scheme, the answer is the same.
	resp := noFollow(t, "GET", srv.URL+"/", map[string]string{"X-Forwarded-Host": "evil.example", "X-Forwarded-Proto": "http", "Host": "od.test"})
	if loc := resp.Header.Get("Location"); loc != "/app/" {
		t.Errorf("behind a proxy: %q", loc)
	}
}

func TestTheLoginRedirectCarriesOnlyASafeNextAndAKnownReason(t *testing.T) {
	e := newEnv(t)
	srv := entry(t, e, false)
	loc := func(q string) string {
		resp := noFollow(t, "GET", srv.URL+"/login?"+q, nil)
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("%s: %d", q, resp.StatusCode)
		}
		return resp.Header.Get("Location")
	}
	if got := loc("next=" + url.QueryEscape("/incidents/detail/?id=x")); got != "/app/login/?next=%2Fincidents%2Fdetail%2F%3Fid%3Dx" {
		t.Errorf("%q", got)
	}
	if got := loc("sso_error=expired"); got != "/app/login/?sso_error=expired" {
		t.Errorf("%q", got)
	}
	for _, q := range []string{
		"next=//evil.example", "next=" + url.QueryEscape(`/\evil.example`), "next=https://evil.example", "next=javascript:alert(1)",
		"next=" + url.QueryEscape("/a\r\nSet-Cookie: x=1"), "next=" + url.QueryEscape("/a\\b"), "next=evil", "next=" + url.QueryEscape("/"+strings.Repeat("a", 600)),
		"sso_error=%3Cscript%3E", "sso_error=made-up",
	} {
		if got := loc(q); got != "/app/login/" {
			t.Errorf("%s was carried over: %q", q, got)
		}
	}
}

func TestThePlainPagesStillServeWhenAskedFor(t *testing.T) {
	e := newEnv(t)
	srv := entry(t, e, true)
	resp, err := http.Get(srv.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("explicit fallback: %d", resp.StatusCode)
	}
	// By default the plain forms are gone, so nothing posts credentials to a page nobody sees.
	def := entry(t, e, false)
	for _, p := range []string{"/login", "/login/2fa", "/logout", "/org"} {
		r := noFollow(t, "POST", def.URL+p, nil)
		if r.StatusCode >= 300 && r.StatusCode < 400 || r.StatusCode == 200 {
			t.Errorf("POST %s answered %d", p, r.StatusCode)
		}
	}
}

func TestACustomStatusDomainIsNotRedirected(t *testing.T) {
	e := newEnv(t)
	srv := entry(t, e, false)
	var pg struct{ ID string }
	e.call("POST", "/api/v1/status-pages", e.token, map[string]any{"slug": strings.ToLower(strings.ReplaceAll(uniq("pg"), "_", "-")), "title": "Acme Status", "published": true}, 201, &pg)
	e.call("POST", "/api/v1/status-pages/"+pg.ID+"/publish", e.token, map[string]any{"published": true}, 200, nil)
	host := strings.ToLower(strings.ReplaceAll(uniq("st"), "_", "-")) + ".example.test"
	e.call("POST", "/api/v1/status-pages/"+pg.ID+"/domains", e.token, map[string]any{"hostname": host}, 201, nil)
	code, body, _ := get(t, srv.URL+"/", host, nil)
	if code != 200 || !strings.Contains(body, "Acme Status") {
		t.Fatalf("the status page on its own domain: %d %.200s", code, body)
	}
	// The primary host, on the same server, goes to the app.
	if resp := noFollow(t, "GET", srv.URL+"/", map[string]string{"Host": "od.test"}); resp.Header.Get("Location") != "/app/" {
		t.Fatalf("primary host: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}
