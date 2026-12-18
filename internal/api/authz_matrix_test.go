package api

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Routes that are meant to answer without a login (or carry their own credential in the URL, body or a signature).
// Anything not on this list must refuse a caller with no credentials.
var openRoutes = map[string]string{
	"POST " + inboxPath:                      "rate-limited temporary inbox",
	"OPTIONS " + inboxPath:                   "browser preflight",
	"OPTIONS " + inboxPath + "/{id}":         "browser preflight",
	"OPTIONS " + inboxPath + "/{id}/{write}": "browser preflight",

	"POST /api/v1/public/{org}/broadcast-subscriptions/{id}": "pinned announcement signature",

	"GET /api/v1/public/validator":                    "public validator lookup",
	"GET /api/v1/public/{org}/broadcasts":             "public announcements",
	"GET /api/v1/public/{org}/broadcasts/{id}":        "public announcement",
	"GET /api/v1/public/{org}/broadcasts/{id}/verify": "public signature verification",
	"GET /.well-known/openduty/keys":                  "public issuer key history",
	"GET /api/v1/openapi.json":                        "public description",
	"GET /api/v1/auth/config":                         "sign-in page needs it",
	"POST /api/v1/auth/login":                         "sign-in",
	"POST /api/v1/auth/invite":                        "one-time invitation",
	"POST /api/v1/auth/forgot-password":               "rate limited, generic reply",
	"POST /api/v1/auth/reset-password":                "single-use email proof",
	"POST /api/v1/auth/register":                      "open registration (gated by the setting)",
	"POST /api/v1/auth/verify":                        "the signed link in the email is the proof; answers the same for a bad link",
	"POST /api/v1/auth/verify/resend":                 "answers the same whether or not the address has an account; limited per client and per address",
	"GET /ping/{token}":                               "heartbeat token in the URL",
	"POST /ping/{token}":                              "heartbeat token in the URL",
	"HEAD /ping/{token}":                              "heartbeat token in the URL",
	"POST /v2/enqueue":                                "routing key in the body",
	"GET /api/v1/auth/oidc/start":                     "starts single sign-on; redirects to the identity provider",
	"GET /api/v1/auth/oidc/callback":                  "single sign-on return; validates state and code itself",
	"POST /api/v1/auth/logout":                        "ending a session needs no proof; an unknown token is a no-op",
	"POST /api/v1/webpush/renew":                      "signed token in the body is the proof",
}

var pathParam = regexp.MustCompile(`\{[^}]+\}`)

// TestEveryRouteRefusesACallerWithNoCredentials walks the route table the server really registers and calls each
// operation with no credentials at all. A route that answers with success (or crashes) is either public on purpose,
// and then it is listed above with the reason, or it is a hole.
func TestEveryRouteRefusesACallerWithNoCredentials(t *testing.T) {
	e := newEnv(t)
	var spec struct {
		Paths map[string]map[string]any
	}
	if err := json.Unmarshal(e.s.spec, &spec); err != nil {
		t.Fatal(err)
	}
	var routes []string
	for p, ops := range spec.Paths {
		for m := range ops {
			routes = append(routes, strings.ToUpper(m)+" "+p)
		}
	}
	sort.Strings(routes)
	if len(routes) < 150 {
		t.Fatalf("only %d routes", len(routes))
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, r := range routes {
		method, path, _ := strings.Cut(r, " ")
		url := e.srv.URL + pathParam.ReplaceAllString(path, "00000000-0000-0000-0000-000000000000")
		var body io.Reader
		if method != "GET" && method != "HEAD" && method != "DELETE" {
			body = strings.NewReader("{}")
		}
		req, _ := http.NewRequest(method, url, body)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Errorf("%s: %v", r, err)
			continue
		}
		resp.Body.Close()
		if _, open := openRoutes[r]; open {
			continue
		}
		if resp.StatusCode >= 500 {
			t.Errorf("%s with no credentials: server error %d", r, resp.StatusCode)
		}
		if resp.StatusCode < 400 {
			t.Errorf("%s with no credentials answered %d: either list it as open with the reason, or it is a hole", r, resp.StatusCode)
		}
	}
	for r := range openRoutes {
		found := false
		for _, x := range routes {
			if x == r {
				found = true
			}
		}
		if !found {
			t.Errorf("open route %q is not registered; remove it from the list", r)
		}
	}
}

// A viewer may change things about themselves (their own contact methods, sessions, devices) and nothing else.
// These routes act on the caller's own account, so a viewer succeeding on them is expected.
var viewerMayWrite = map[string]bool{
	"POST " + inboxPath:                 true,
	"POST /api/v1/auth/logout":          true,
	"POST /api/v1/auth/login":           true,
	"POST /api/v1/auth/invite":          true,
	"POST /api/v1/auth/forgot-password": true,
	"POST /api/v1/auth/reset-password":  true,
	"POST /api/v1/auth/register":        true,
	"POST /api/v1/auth/verify":          true,
	"POST /api/v1/auth/verify/resend":   true,
	"POST /api/v1/webpush/renew":        true,
	"POST /v2/enqueue":                  true,
	"POST /ping/{token}":                true,
}

// TestAViewerCannotChangeAnythingOnAnyRoute logs in as a viewer and sends an empty write to every operation that
// changes state. Whatever the route says (forbidden, not found, bad request), it must never be a success.
func TestAViewerCannotChangeAnythingOnAnyRoute(t *testing.T) {
	e := newEnv(t)
	viewer := e.makeMember("viewer")
	var spec struct {
		Paths map[string]map[string]any
	}
	if err := json.Unmarshal(e.s.spec, &spec); err != nil {
		t.Fatal(err)
	}
	var routes []string
	for p, ops := range spec.Paths {
		for m := range ops {
			m = strings.ToUpper(m)
			if m == "GET" || m == "HEAD" || m == "OPTIONS" {
				continue
			}
			routes = append(routes, m+" "+p)
		}
	}
	sort.Strings(routes)
	tried := 0
	for _, r := range routes {
		method, path, _ := strings.Cut(r, " ")
		// Everything under /me acts on the caller's own account, which any member may change.
		if viewerMayWrite[r] || strings.HasPrefix(path, "/api/v1/me/") {
			continue
		}
		url := e.srv.URL + pathParam.ReplaceAllString(path, "00000000-0000-0000-0000-000000000000")
		req, _ := http.NewRequest(method, url, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+viewer)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Errorf("%s: %v", r, err)
			continue
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		tried++
		if resp.StatusCode < 400 {
			t.Errorf("a viewer got %d from %s: %s", resp.StatusCode, r, b)
		}
		if resp.StatusCode >= 500 {
			t.Errorf("%s as a viewer: server error %d: %s", r, resp.StatusCode, b)
		}
	}
	if tried < 80 {
		t.Fatalf("only %d write routes were tried", tried)
	}
}

// TestAResponderCannotUseAnAdminRoute reads the route registrations themselves, picks out every one that demands
// the manage (admin) action, and calls each as a responder. Responders may act on incidents, never configure the
// organization.
func TestAResponderCannotUseAnAdminRoute(t *testing.T) {
	e := newEnv(t)
	responder := e.makeMember("responder")
	files, _ := filepath.Glob("*.go")
	re := regexp.MustCompile(`HandleFunc\("([A-Z]+ [^"]+)",\s*s\.with\(tenancy\.Action(Manage|ManageOwners)\b`)
	var routes []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			routes = append(routes, m[1])
		}
	}
	if len(routes) < 40 {
		t.Fatalf("found only %d admin routes in the source", len(routes))
	}
	for _, r := range routes {
		method, path, _ := strings.Cut(r, " ")
		url := e.srv.URL + pathParam.ReplaceAllString(path, "00000000-0000-0000-0000-000000000000")
		var body io.Reader
		if method != "GET" && method != "DELETE" {
			body = strings.NewReader("{}")
		}
		req, _ := http.NewRequest(method, url, body)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+responder)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Errorf("%s: %v", r, err)
			continue
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("a responder got %d (want 403) from %s: %s", resp.StatusCode, r, b)
		}
	}
}

// TestAnAutomationTokenReachesOnlyItsListedRoutes gives a token the most it can be given (responder role, every
// scope) and calls every route that is not on the automation list. All must refuse it: a machine principal never
// configures the organization, whatever its scopes say.
func TestAnAutomationTokenReachesOnlyItsListedRoutes(t *testing.T) {
	e := newEnv(t)
	tok := e.newAgent(uniq("matrix"), "responder", agentScopes...).Token
	var spec struct {
		Paths map[string]map[string]any
	}
	if err := json.Unmarshal(e.s.spec, &spec); err != nil {
		t.Fatal(err)
	}
	tried := 0
	for p, ops := range spec.Paths {
		for m := range ops {
			r := strings.ToUpper(m) + " " + p
			if _, ok := agentRoutes[r]; ok {
				continue
			}
			if _, ok := openRoutes[r]; ok || p == "/mcp" || p == "/v2/enqueue" || strings.HasPrefix(p, "/api/v1/ingest") || strings.HasPrefix(p, "/ping/") || strings.HasPrefix(p, "/webhooks/") || strings.HasPrefix(p, "/ical/") || strings.HasPrefix(p, "/a/") {
				continue // these take their own credentials and never look at a bearer session
			}
			method := strings.ToUpper(m)
			var body io.Reader
			if method != "GET" && method != "HEAD" && method != "DELETE" {
				body = strings.NewReader("{}")
			}
			req, _ := http.NewRequest(method, e.srv.URL+pathParam.ReplaceAllString(p, "00000000-0000-0000-0000-000000000000"), body)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+tok)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Errorf("%s: %v", r, err)
				continue
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			tried++
			if strings.HasPrefix(p, inboxPath+"/") {
				if resp.StatusCode != http.StatusNotFound {
					t.Errorf("automation token got %d from %s, want 404", resp.StatusCode, r)
				}
				continue
			}
			// 403 from the session routes; 401 from routes with their own credential, which do not accept this one.
			if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("automation token got %d (want 403 or 401) from %s: %s", resp.StatusCode, r, b)
			}
		}
	}
	if tried < 100 {
		t.Fatalf("only %d routes tried", tried)
	}
}
