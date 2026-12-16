package api

import (
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openduty/openduty/internal/github"
)

func TestWorkflowSchedule(t *testing.T) {
	e := newGitHubEnv(t)
	target := github.Target{Org: e.org, Installation: 42, Repo: "acme/infra", Workflow: "backup.yml", Ref: "main"}
	e.s.WorkflowTargets = github.Targets{target}
	e.s.GitHub.Targets = e.s.WorkflowTargets
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/app/installations/42/access_tokens":
			if !strings.Contains(string(b), `"actions":"write"`) || !strings.Contains(string(b), `"repositories":["infra"]`) {
				t.Error(string(b))
			}
			w.WriteHeader(201)
			fmt.Fprint(w, `{"token":"installation"}`)
		case "/repos/acme/infra/actions/workflows/backup.yml/dispatches":
			if r.Header.Get("Authorization") != "Bearer installation" || !strings.Contains(string(b), `"environment":"production"`) {
				t.Error("wrong request")
			}
			n := requests.Add(1)
			if n == 1 || n >= 8 {
				w.WriteHeader(503)
				return
			}
			fmt.Fprintf(w, `{"workflow_run_id":%d}`, n)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	sched := github.Scheduler{Engine: e.s.Engine, Targets: e.s.WorkflowTargets, Client: &github.Client{AppID: 1, Key: key, BaseURL: server.URL}}
	worker := e.timerWorker()
	worker.Handlers[github.Tick] = sched.Tick
	worker.Handlers[github.Execute] = sched.Execute
	const root = "/api/v1/workflow-schedules"
	e.call("GET", root+"/preview?cron=0+2+*+*+*&timezone=Europe%2FRome", e.token, nil, 200, nil)
	e.call("GET", root+"/preview?cron=0+2+*+*+*&timezone=invalid", e.token, nil, 400, nil)
	in := map[string]any{"name": "Backup", "service_id": e.svc, "installation_id": 42, "repository": "acme/infra", "workflow": "backup.yml", "ref": "other", "inputs": map[string]string{"environment": "production"}, "cron": "0 2 * * *", "timezone": "Europe/Rome"}
	e.call("POST", root, e.token, in, 400, nil)
	in["ref"] = "main"
	var created struct {
		ID   string
		Path string `json:"ping_path"`
	}
	e.call("POST", root, e.token, in, 201, &created)
	action := func(op string, want int) { e.call("POST", root+"/"+created.ID+"/"+op, e.token, nil, want, nil) }
	action("run", 409)
	action("resume", 200)
	action("run", 202)
	action("run", 409)
	e.drain(worker)
	due := func() {
		e.sql("UPDATE timer SET due_at=now() WHERE kind='workflow_execute' AND org_id=$1", e.org)
		e.drain(worker)
	}
	due()
	if requests.Load() != 2 {
		t.Fatal(requests.Load())
	}
	ping := func(path string, status int) { e.call("POST", created.Path+path, "", nil, status, nil) }
	ping("_999", 404)
	ping("_2/start", 200)
	ping("_2/start", 200)
	e.sql("UPDATE workflow_execution SET deadline=now() WHERE schedule_id=$1", created.ID)
	due()
	check := func(state string, n int) {
		t.Helper()
		if e.count("SELECT count(*) FROM workflow_execution WHERE schedule_id=$1 AND state=$2", created.ID, state) == 0 || e.count("SELECT count(*) FROM incident WHERE org_id=$1 AND state='triggered'", e.org) != n {
			t.Fatal(state)
		}
	}
	check("overrun", 1)
	ping("_2", 200)
	check("success", 0)
	ping("_2/fail", 200)
	check("success", 0)
	tick := func(age int) {
		e.sql("UPDATE workflow_schedule SET next_at=now()-make_interval(secs=>$2) WHERE id=$1", created.ID, age)
		e.sql("UPDATE timer SET due_at=now() WHERE kind='workflow_tick' AND subject_id=$1", created.ID)
		e.drain(worker)
	}
	tick(0)
	ping("_3/fail", 200)
	check("failure", 1)
	tick(0)
	ping("_4", 200)
	check("success", 0)
	history := string(e.call("GET", root, e.token, nil, 200, nil))
	if !strings.Contains(strings.ReplaceAll(history, " ", ""), `"github_id":"4"`) || strings.Contains(history, "production") || strings.Contains(history, created.Path) {
		t.Fatal(history)
	}
	tick(0)
	if code, result := e.ghDeliver("workflow_run", wfRun(42, "acme/infra", "main", "cancelled", 5), ghSecret); code != 202 || result != "scheduled" {
		t.Fatalf("webhook: %d %q", code, result)
	}
	check("cancelled", 1)
	tick(0)
	e.sql("UPDATE workflow_execution SET deadline=now() WHERE schedule_id=$1 AND state='waiting'", created.ID)
	due()
	check("no_start", 1)
	ping("_6", 200)
	check("success", 0)
	tick(0)
	e.call("POST", created.Path+"_7/fail", "", []byte("cancelled https://github.com/acme/infra/actions/runs/7/attempts/1"), 200, nil)
	check("cancelled", 1)
	e.sql("UPDATE workflow_execution SET due_at=due_at-interval '1 day' WHERE schedule_id=$1", created.ID)
	tick(600)
	check("missed", 1)
	if requests.Load() != 7 {
		t.Fatal("missed run dispatched")
	}
	tick(0)
	for i := 0; i < 3; i++ {
		due()
	}
	check("unavailable", 1)
	if requests.Load() != 11 {
		t.Fatalf("expected 1 initial attempt and 3 retries, total calls %d", requests.Load())
	}
	enqueue := func() {
		e.sql("UPDATE workflow_schedule SET next_at=now() WHERE id=$1", created.ID)
		e.sql("UPDATE timer SET due_at=now() WHERE kind='workflow_tick' AND subject_id=$1", created.ID)
		if _, err := worker.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	enqueue()
	e.sql("UPDATE timer SET attempts=1 WHERE kind='workflow_execute' AND org_id=$1", e.org)
	due()
	check("dispatch_uncertain", 1)
	enqueue()
	action("pause", 200)
	action("run", 409)
	action("resume", 200)
	due()
	check("skipped", 1)
	if requests.Load() != 11 {
		t.Fatal("redispatched a reclaimed or paused run")
	}
}
