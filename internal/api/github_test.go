package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/github"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

const ghSecret = "gh-webhook-secret"

func (e *env) ghDeliver(event string, payload any, secret string) (int, string) {
	e.t.Helper()
	b, _ := json.Marshal(payload)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(b)
	req, _ := http.NewRequest("POST", e.srv.URL+"/webhooks/github", bytes.NewReader(b))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(m.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]string
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out["result"]
}

func wfRun(inst int64, repo, branch, conclusion string, runID int64) map[string]any {
	return map[string]any{"action": "completed", "installation": map[string]any{"id": inst}, "repository": map[string]any{"full_name": repo},
		"workflow_run": map[string]any{"id": runID, "workflow_id": 7, "name": "CI", "head_branch": branch, "conclusion": conclusion, "html_url": "https://github.com/" + repo + "/actions/runs/1"}}
}

func newGitHubEnv(t *testing.T) *env {
	e := newEnv(t)
	e.s.GitHub = &github.Handler{Store: e.store, Engine: e.s.Engine, Secret: ghSecret}
	return e
}

func (e *env) addRoute(inst int64, pattern string, want int) {
	e.call("POST", "/api/v1/github/routes", e.token, map[string]any{"installation_id": inst, "repo_pattern": pattern, "service_id": e.svc}, want, nil)
}

func TestGitHubWebhookPagesOnFailureAndResolvesOnLaterSuccess(t *testing.T) {
	e := newGitHubEnv(t)
	inst := int64(time_nano() % 1_000_000_000)
	e.addRoute(inst, "acme/*", 201)

	if code, _ := e.ghDeliver("workflow_run", wfRun(inst, "acme/api", "main", "failure", 11), "wrong-secret"); code != 401 {
		t.Fatalf("bad signature: %d", code)
	}
	if n := len(e.openIncidents()); n != 0 {
		t.Fatal("unsigned delivery created an incident")
	}
	code, res := e.ghDeliver("workflow_run", wfRun(inst, "acme/api", "main", "failure", 11), ghSecret)
	if code != 202 || res != "triggered" {
		t.Fatalf("%d %s", code, res)
	}
	inc := e.openIncidents()
	if len(inc) != 1 || !strings.Contains(inc[0].Title, `acme/api: workflow "CI" failed on main`) {
		t.Fatalf("%+v", inc)
	}
	// Redelivery / second failure on the same branch dedups.
	e.ghDeliver("workflow_run", wfRun(inst, "acme/api", "main", "failure", 12), ghSecret)
	if n := len(e.openIncidents()); n != 1 {
		t.Fatalf("duplicate incidents: %d", n)
	}
	// A green run on a different branch does not resolve main's incident.
	e.ghDeliver("workflow_run", wfRun(inst, "acme/api", "feature", "success", 13), ghSecret)
	if n := len(e.openIncidents()); n != 1 {
		t.Fatal("other branch resolved main's incident")
	}
	// Cancelled runs neither page nor clear.
	if _, res := e.ghDeliver("workflow_run", wfRun(inst, "acme/api", "main", "cancelled", 14), ghSecret); res != "ignored" || len(e.openIncidents()) != 1 {
		t.Fatalf("cancelled: %s", res)
	}
	// Green on main resolves.
	if _, res := e.ghDeliver("workflow_run", wfRun(inst, "acme/api", "main", "success", 15), ghSecret); res != "resolved" {
		t.Fatalf("%s", res)
	}
	if n := len(e.openIncidents()); n != 0 {
		t.Fatalf("still open: %d", n)
	}
}

func TestGitHubRoutingSpecificityAndUnroutedAndInstallationOwnership(t *testing.T) {
	a, b := newGitHubEnv(t), newGitHubEnv(t)
	inst := int64(time_nano() % 1_000_000_000)
	a.addRoute(inst, "acme/*", 201)
	// org B cannot attach to org A's installation.
	b.call("POST", "/api/v1/github/routes", b.token, map[string]any{"installation_id": inst, "repo_pattern": "*", "service_id": b.svc}, 409, nil)
	// invalid patterns are refused
	a.call("POST", "/api/v1/github/routes", a.token, map[string]any{"installation_id": inst, "repo_pattern": "a/b/c", "service_id": a.svc}, 400, nil)
	// unrouted repo (other owner) is ignored, not an error
	if code, res := a.ghDeliver("workflow_run", wfRun(inst, "other/repo", "main", "failure", 1), ghSecret); code != 202 || res != "ignored" {
		t.Fatalf("unrouted: %d %s", code, res)
	}
	// unknown installation is ignored
	if _, res := a.ghDeliver("workflow_run", wfRun(inst+1, "acme/api", "main", "failure", 1), ghSecret); res != "ignored" {
		t.Fatalf("unknown installation: %s", res)
	}
	// Non-workflow events are ignored.
	if _, res := a.ghDeliver("push", map[string]any{"installation": map[string]any{"id": inst}}, ghSecret); res != "ignored" {
		t.Fatalf("push: %s", res)
	}
	// check_run failure pages too
	cr := map[string]any{"action": "completed", "installation": map[string]any{"id": inst}, "repository": map[string]any{"full_name": "acme/web"},
		"check_run": map[string]any{"id": 5, "name": "lint", "conclusion": "failure", "html_url": "u", "check_suite": map[string]any{"head_branch": "main"}}}
	if _, res := a.ghDeliver("check_run", cr, ghSecret); res != "triggered" {
		t.Fatalf("check_run: %s", res)
	}
	if n := len(b.openIncidents()); n != 0 {
		t.Fatalf("org B received org A's incident: %d", n)
	}
}

func TestGitHubDisabledWithoutSecret(t *testing.T) {
	e := newEnv(t)
	if code, _ := e.ghDeliver("workflow_run", wfRun(1, "a/b", "main", "failure", 1), ghSecret); code != 404 {
		t.Fatalf("%d", code)
	}
}

// fake GitHub that checks the App JWT and serves jobs and a log.
func fakeGitHub(t *testing.T, pub *rsa.PublicKey, calls *[]string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls = append(*calls, r.Method+" "+r.URL.Path)
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch {
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			parts := strings.Split(auth, ".")
			if len(parts) != 3 {
				w.WriteHeader(401)
				return
			}
			sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
			sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
			if rsa.VerifyPKCS1v15(pub, 5, sum[:], sig) != nil { // crypto.SHA256 == 5
				w.WriteHeader(401)
				return
			}
			var perms struct{ Permissions map[string]string }
			b := new(bytes.Buffer)
			b.ReadFrom(r.Body)
			json.Unmarshal(b.Bytes(), &perms)
			if perms.Permissions["actions"] != "read" || len(perms.Permissions) != 3 {
				t.Errorf("token request asks for more than read-only: %s", b)
			}
			w.WriteHeader(201)
			fmt.Fprint(w, `{"token":"inst-token","expires_at":"2099-01-01T00:00:00Z"}`)
		case auth != "inst-token":
			w.WriteHeader(401)
		case strings.HasSuffix(r.URL.Path, "/jobs"):
			fmt.Fprint(w, `{"jobs":[{"id":99,"name":"build","conclusion":"failure","steps":[{"name":"checkout","conclusion":"success"},{"name":"go test","conclusion":"failure"}]},{"id":98,"name":"lint","conclusion":"success","steps":[]}]}`)
		case strings.HasSuffix(r.URL.Path, "/logs"):
			fmt.Fprint(w, "ok line\nrunning tests\n--- FAIL: TestThing\nerror: connection refused\nAPI_KEY=supersecretvalue123 used\nexit code 1\n")
		default:
			w.WriteHeader(404)
		}
	}))
}

func TestGitHubEvidenceUsesAppJWTReadOnlyAndRedactsLogs(t *testing.T) {
	e := newGitHubEnv(t)
	ctx := context.Background()
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	var calls []string
	gh := fakeGitHub(t, &key.PublicKey, &calls)
	defer gh.Close()
	client := &github.Client{AppID: 42, Key: key, BaseURL: gh.URL}
	// Round-trip the key through PEM parsing too.
	der := x509.MarshalPKCS1PrivateKey(key)
	if k, err := github.ParseKey(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der})); err != nil || k.N.Cmp(key.N) != 0 {
		t.Fatalf("ParseKey: %v", err)
	}

	inst := int64(time_nano() % 1_000_000_000)
	e.addRoute(inst, "acme/api", 201)
	e.ghDeliver("workflow_run", wfRun(inst, "acme/api", "main", "failure", 77), ghSecret)
	id := e.openIncidents()[0].ID

	h := e.s.Engine.Handlers()
	h[github.TimerEvidence] = github.EvidenceHandler(client)
	tw := &timerq.Worker{ID: "t", Store: e.store, ClaimPool: e.claim, Handlers: h}
	e.drain(tw)

	var body string
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT body_json::text FROM evidence WHERE incident_id = $1::uuid AND investigator = 'github_actions'`, id).Scan(&body)
	})
	for _, want := range []string{"go test", "connection refused", "FAIL: TestThing"} {
		if !strings.Contains(body, want) {
			t.Errorf("evidence lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, "supersecretvalue123") {
		t.Errorf("secret leaked into stored evidence: %s", body)
	}
	if strings.Contains(body, "checkout") {
		t.Errorf("passing step listed as failed: %s", body)
	}
	for _, c := range calls {
		if !strings.HasPrefix(c, "GET ") && !strings.HasSuffix(c, "/access_tokens") {
			t.Errorf("non read-only call to GitHub: %s", c)
		}
	}
}

func TestExtractErrorsPrefersErrorLinesAndFallsBackToTail(t *testing.T) {
	got := github.ExtractErrors("a\nb\nerror: boom\nc\n", 5)
	if len(got) != 1 || got[0] != "error: boom" {
		t.Fatalf("%v", got)
	}
	got = github.ExtractErrors("one\ntwo\nthree\n", 2)
	if len(got) != 2 || got[1] != "three" {
		t.Fatalf("%v", got)
	}
}

func time_nano() int64 { return int64(uniqN()) }
