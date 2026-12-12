package probe

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const tokenValue = "tok-7f3a9c21-very-secret"
const apiKeyValue = "key-5d2e8b-very-secret"

// shop is a small site with a login, a session cookie and an authenticated page.
func shop(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ User, Password string }
		json.NewDecoder(r.Body).Decode(&in)
		if in.User != "alice" || in.Password != "pw-from-secret-store" {
			http.Error(w, "bad login", 401)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "cookie-1", Path: "/"})
		json.NewEncoder(w).Encode(map[string]any{"token": tokenValue, "user": map[string]any{"id": 42}})
	})
	mux.HandleFunc("/me", func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("sid")
		if err != nil || c.Value != "cookie-1" || r.Header.Get("Authorization") != "Bearer "+tokenValue {
			http.Error(w, "not logged in", 401)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"email": "alice@example.test", "plan": "pro"})
	})
	mux.HandleFunc("/broken", func(w http.ResponseWriter, r *http.Request) {
		// A misbehaving upstream that echoes what it was sent.
		http.Error(w, "failed for "+r.Header.Get("Authorization")+" "+r.URL.RawQuery, 500)
	})
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ P string }
		json.NewDecoder(r.Body).Decode(&in)
		json.NewEncoder(w).Encode(map[string]any{"q": r.URL.Query().Get("q"), "p": in.P})
	})
	mux.HandleFunc("/huge", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"v": strings.Repeat("a", MaxVarBytes+1)})
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) { time.Sleep(300 * time.Millisecond) })
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/elsewhere", 302)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func jstep(m map[string]any) map[string]any { return m }

func journey(target string, secrets map[string]any, steps ...any) Spec {
	cfg := map[string]any{"steps": steps}
	if secrets != nil {
		cfg["secret_vars"] = secrets
	}
	return Spec{ID: "j", Kind: "journey", Target: target, Timeout: 5 * time.Second, Config: cfg}
}

var loginStep = jstep(map[string]any{"name": "login", "method": "POST", "url": "/login",
	"body": `{"user":"alice","password":"{{secret.password}}"}`, "headers": map[string]any{"Content-Type": "application/json"},
	"expect_status": []any{float64(200)}, "extract": map[string]any{"token": "json:$.token", "uid": "json:$.user.id"}})

var meStep = jstep(map[string]any{"name": "profile", "url": "/me", "headers": map[string]any{"Authorization": "Bearer {{var.token}}"},
	"json_path": "$.plan", "json_equals": "pro"})

var pw = map[string]any{"password": "pw-from-secret-store"}

func TestJourneyLoginThenAuthenticatedRequest(t *testing.T) {
	srv := shop(t)
	r := Run(context.Background(), journey(srv.URL, pw, loginStep, meStep))
	if !r.OK {
		t.Fatalf("a working login and profile fetch failed: %s", r.Error)
	}
	steps := r.Detail["steps"].([]map[string]any)
	if len(steps) != 2 || steps[0]["name"] != "login" || steps[1]["status"] != 200 {
		t.Fatalf("detail %+v", r.Detail)
	}
	for _, s := range steps {
		if _, has := s["ms"]; !has || s["ok"] != true {
			t.Fatalf("every step reports its timing: %+v", s)
		}
	}
}

func TestJourneyReportsTheFirstFailureAndKeepsSecretsOut(t *testing.T) {
	srv := shop(t)
	// The second step is sent without the extracted token, so the site refuses it.
	bad := jstep(map[string]any{"name": "profile", "url": "/me", "headers": map[string]any{"X-Note": "no token"}})
	r := Run(context.Background(), journey(srv.URL, pw, loginStep, bad, jstep(map[string]any{"name": "never", "url": "/me"})))
	if r.OK || !strings.HasPrefix(r.Error, "step 2 (profile): unexpected status 401") {
		t.Fatalf("%v %q", r.OK, r.Error)
	}
	if r.Detail["failed_step"] != 2 {
		t.Fatalf("%+v", r.Detail)
	}
	if got := len(r.Detail["steps"].([]map[string]any)); got != 2 {
		t.Fatalf("the step after the failure must not run: %d steps reported", got)
	}
	whole, _ := json.Marshal(r)
	for _, secret := range []string{tokenValue, "pw-from-secret-store"} {
		if strings.Contains(string(whole)+r.Error+r.DetailJSON(), secret) {
			t.Fatalf("%q leaked into the result", secret)
		}
	}
}

func TestJourneyNeverEchoesAnExtractedOrSecretValue(t *testing.T) {
	srv := shop(t)
	// /broken echoes the Authorization header and query string in its body and fails; a keyword check on a body
	// that holds the token, and a failed json_equals on the token field, must not print the values either.
	steps := []any{loginStep,
		jstep(map[string]any{"name": "echo", "url": "/broken?k={{secret.apikey}}", "headers": map[string]any{"Authorization": "Bearer {{var.token}}"}, "expect_status": []any{float64(200)}})}
	r := Run(context.Background(), journey(srv.URL, map[string]any{"password": "pw-from-secret-store", "apikey": apiKeyValue}, steps...))
	all := r.Error + r.DetailJSON()
	if r.OK || strings.Contains(all, tokenValue) || strings.Contains(all, apiKeyValue) {
		t.Fatalf("%v %q", r.OK, all)
	}

	r = Run(context.Background(), journey(srv.URL, pw, loginStep, jstep(map[string]any{"name": "tok", "url": "/me",
		"headers": map[string]any{"Authorization": "Bearer {{var.token}}"}, "json_path": "$.email", "json_equals": tokenValue})))
	if r.OK || strings.Contains(r.Error+r.DetailJSON(), tokenValue) || strings.Contains(r.Error, "alice@example.test") {
		t.Fatalf("a failed comparison must not print the value: %q", r.Error)
	}

	// A transport error on a URL that carries a secret in its query.
	r = Run(context.Background(), journey("http://127.0.0.1:1", map[string]any{"apikey": apiKeyValue},
		jstep(map[string]any{"name": "down", "url": "/x?key={{secret.apikey}}"})))
	if r.OK || strings.Contains(r.Error+r.DetailJSON(), apiKeyValue) {
		t.Fatalf("%q", r.Error)
	}
}

func TestJourneyScrubHidesValuesThatSlipThrough(t *testing.T) {
	j := &journeyState{vars: map[string]string{"t": tokenValue}, secrets: map[string]string{"k": apiKeyValue}}
	got := j.scrub("failed: " + tokenValue + " and " + apiKeyValue + " end")
	if strings.Contains(got, "very-secret") || !strings.Contains(got, "***") {
		t.Fatal(got)
	}
	// short values are left alone: masking every "1" would make messages unreadable
	j2 := &journeyState{vars: map[string]string{"n": "42"}}
	if j2.scrub("status 42") != "status 42" {
		t.Fatal("short values must not be masked")
	}
}

func TestJourneyExtractionAndVariableErrors(t *testing.T) {
	srv := shop(t)
	cases := []struct {
		name string
		step map[string]any
		want string
	}{
		{"missing field", map[string]any{"name": "s", "method": "POST", "url": "/login", "body": `{"user":"alice","password":"pw-from-secret-store"}`, "extract": map[string]any{"x": "json:$.nope"}}, "cannot extract x: json_path $.nope not found"},
		{"not a single value", map[string]any{"name": "s", "method": "POST", "url": "/login", "body": `{"user":"alice","password":"pw-from-secret-store"}`, "extract": map[string]any{"x": "json:$.user"}}, "is not a single value"},
		{"missing header", map[string]any{"name": "s", "method": "POST", "url": "/login", "body": `{"user":"alice","password":"pw-from-secret-store"}`, "extract": map[string]any{"x": "header:X-Absent"}}, "header X-Absent is missing"},
		{"unset variable", map[string]any{"name": "s", "url": "/me?t={{var.never}}"}, "var.never is not set"},
		{"unset secret", map[string]any{"name": "s", "url": "/me", "headers": map[string]any{"X-A": "{{secret.nothing}}"}}, "secret.nothing is not set"},
	}
	for _, c := range cases {
		r := Run(context.Background(), journey(srv.URL, nil, c.step))
		if r.OK || !strings.Contains(r.Error, c.want) {
			t.Errorf("%s: ok=%v %q, want %q", c.name, r.OK, r.Error, c.want)
		}
	}
	// header extraction works and is usable
	r := Run(context.Background(), journey(srv.URL, pw,
		jstep(map[string]any{"name": "s1", "method": "POST", "url": "/login", "body": `{"user":"alice","password":"{{secret.password}}"}`, "extract": map[string]any{"ct": "header:Content-Type"}}),
		jstep(map[string]any{"name": "s2", "url": "/me", "headers": map[string]any{"X-Echo": "{{var.ct}}"}, "expect_status": []any{float64(401)}})))
	if !r.OK {
		t.Fatalf("%s", r.Error)
	}
}

func TestJourneyStaysOnOneHost(t *testing.T) {
	srv := shop(t)
	r := Run(context.Background(), journey(srv.URL, nil, jstep(map[string]any{"name": "other", "url": "http://127.0.0.1:1/x"})))
	if r.OK || !strings.Contains(r.Error, "must be a path on") {
		t.Fatalf("%q", r.Error)
	}
	// A redirect to another host is not followed: the step is judged on the redirect itself.
	r = Run(context.Background(), journey(srv.URL, nil, jstep(map[string]any{"name": "away", "url": "/away", "expect_status": []any{float64(200)}})))
	if r.OK || !strings.Contains(r.Error, "unexpected status 302") {
		t.Fatalf("%q", r.Error)
	}
}

func TestJourneyTimeouts(t *testing.T) {
	srv := shop(t)
	r := Run(context.Background(), journey(srv.URL, nil, jstep(map[string]any{"name": "slow", "url": "/slow", "timeout_ms": 50})))
	if r.OK || !strings.Contains(r.Error, "timed out") {
		t.Fatalf("per-step timeout: %q", r.Error)
	}
	r = Run(context.Background(), journey(srv.URL, nil, jstep(map[string]any{"name": "slow", "url": "/slow", "max_ms": 50})))
	if r.OK || !strings.Contains(r.Error, "slower than the 50ms limit") {
		t.Fatalf("per-step limit: %q", r.Error)
	}
	// The overall limit is the check's timeout: two slow steps cannot exceed it.
	s := journey(srv.URL, nil, jstep(map[string]any{"name": "a", "url": "/slow"}), jstep(map[string]any{"name": "b", "url": "/slow"}), jstep(map[string]any{"name": "c", "url": "/slow"}))
	s.Timeout = 500 * time.Millisecond
	start := time.Now()
	r = Run(context.Background(), s)
	if r.OK || time.Since(start) > 900*time.Millisecond {
		t.Fatalf("the overall limit did not hold: ok=%v after %s: %q", r.OK, time.Since(start), r.Error)
	}
}

func TestJourneyConfigErrors(t *testing.T) {
	srv := shop(t)
	if r := Run(context.Background(), journey(srv.URL, nil)); r.OK || !strings.Contains(r.Error, "at least one step") {
		t.Fatalf("%q", r.Error)
	}
	many := make([]any, MaxJourneySteps+1)
	for i := range many {
		many[i] = jstep(map[string]any{"url": "/me"})
	}
	if r := Run(context.Background(), journey(srv.URL, nil, many...)); r.OK || !strings.Contains(r.Error, "at most") {
		t.Fatalf("%q", r.Error)
	}
}

func TestJourneyKeywordAssertions(t *testing.T) {
	srv := shop(t)
	ok := Run(context.Background(), journey(srv.URL, pw, loginStep, jstep(map[string]any{"name": "p", "url": "/me", "headers": map[string]any{"Authorization": "Bearer {{var.token}}"}, "keyword": "alice", "keyword_absent": "error"})))
	if !ok.OK {
		t.Fatal(ok.Error)
	}
	r := Run(context.Background(), journey(srv.URL, pw, loginStep, jstep(map[string]any{"name": "p", "url": "/me", "headers": map[string]any{"Authorization": "Bearer {{var.token}}"}, "keyword": "enterprise"})))
	if r.OK || !strings.Contains(r.Error, "keyword not found") {
		t.Fatal(r.Error)
	}
	r = Run(context.Background(), journey(srv.URL, pw, loginStep, jstep(map[string]any{"name": "p", "url": "/me", "headers": map[string]any{"Authorization": "Bearer {{var.token}}"}, "keyword_absent": "alice"})))
	if r.OK || !strings.Contains(r.Error, "forbidden keyword") {
		t.Fatal(r.Error)
	}
}

func TestJourneyValuesAreEscapedWhereTheyAreUsed(t *testing.T) {
	srv := shop(t)
	// A value with characters that matter in a URL query and in a JSON string.
	odd := `a b&c="d"\e`
	r := Run(context.Background(), journey(srv.URL, map[string]any{"odd": odd},
		jstep(map[string]any{"name": "q", "url": "/echo?q={{secret.odd}}", "json_path": "$.q", "json_equals": odd}),
		jstep(map[string]any{"name": "b", "method": "POST", "url": "/echo", "body": `{"p":"{{secret.odd}}"}`, "json_path": "$.p", "json_equals": odd})))
	if !r.OK {
		t.Fatalf("a value with special characters must arrive intact: %s", r.Error)
	}
}

func TestJourneyRefusesAnOversizedExtractedValue(t *testing.T) {
	srv := shop(t)
	r := Run(context.Background(), journey(srv.URL, nil, jstep(map[string]any{"name": "h", "url": "/huge", "extract": map[string]any{"v": "json:$.v"}})))
	if r.OK || !strings.Contains(r.Error, "too long") {
		t.Fatalf("%q", r.Error)
	}
}

func TestURLErrorTextDropsTheURL(t *testing.T) {
	inner := errors.New("connection refused")
	got := urlErrorText(&url.Error{Op: "Get", URL: "http://h/x?key=" + apiKeyValue, Err: inner})
	if got != "connection refused" {
		t.Fatalf("%q", got)
	}
	if urlErrorText(inner) != "connection refused" {
		t.Fatal("plain errors pass through")
	}
}

func TestJourneyOnAHostedLocationOnlyReachesPublicAddresses(t *testing.T) {
	srv := shop(t) // 127.0.0.1: not public
	s := journey(srv.URL, nil, jstep(map[string]any{"name": "a", "url": "/me", "expect_status": []any{float64(401)}}))
	s.Public = true
	r := Run(context.Background(), s)
	if r.OK || !strings.Contains(r.Error, "not a public internet address") {
		t.Fatalf("a hosted journey reached a private address: ok=%v %q", r.OK, r.Error)
	}
	s.Public = false
	if r := Run(context.Background(), s); !r.OK {
		t.Fatalf("the same journey on a private agent should work: %s", r.Error)
	}
}
