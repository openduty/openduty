package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/heartbeat"
	"github.com/openduty/openduty/internal/investigate"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

func (e *env) timerWorker() *timerq.Worker {
	h := e.s.Engine.Handlers()
	h[heartbeat.TimerKind] = heartbeat.Handler(e.s.Engine)
	h[heartbeat.OverrunTimerKind] = heartbeat.OverrunHandler(e.s.Engine)
	h[investigate.TimerEvidenceExpiry] = investigate.ExpireHandler
	return &timerq.Worker{ID: "t", Store: e.store, ClaimPool: e.claim, Handlers: h}
}

// drain runs the timer worker until nothing is due.
func (e *env) drain(tw *timerq.Worker) {
	e.t.Helper()
	for i := 0; i < 20; i++ {
		n, err := tw.RunOnce(context.Background())
		if err != nil {
			e.t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
}

func (e *env) newHeartbeat() (id, path string) {
	var hb struct {
		ID   string `json:"id"`
		Path string `json:"ping_path"`
	}
	e.call("POST", "/api/v1/heartbeats", e.token, map[string]any{"service_id": e.svc, "name": uniq("job"), "interval_seconds": 60, "grace_seconds": 10}, 201, &hb)
	return hb.ID, hb.Path
}

func (e *env) fastForward(kind string) {
	e.t.Helper()
	ctx := context.Background()
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE timer SET due_at = now() - interval '1s' WHERE kind = $1`, kind)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) openIncidents() []struct{ ID, Title, State string } {
	e.t.Helper()
	var l struct {
		Incidents []struct{ ID, Title, State string }
	}
	e.call("GET", "/api/v1/incidents?state=triggered", e.token, nil, 200, &l)
	return l.Incidents
}

func TestMissedHeartbeatRaisesIncidentOnceAndPingResolvesIt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, path := e.newHeartbeat()
	tw := e.timerWorker()

	e.call("GET", path, "", nil, 200, nil)
	// The timer fires but a ping has pushed the deadline: nothing is raised.
	e.fastForward(heartbeat.TimerKind)
	e.drain(tw)
	if n := len(e.openIncidents()); n != 0 {
		t.Fatalf("incident raised although the job pinged on time: %d", n)
	}

	// Silence past the deadline.
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE heartbeat SET expected_by = now() - interval '1s'`)
		return err
	})
	e.fastForward(heartbeat.TimerKind)
	e.drain(tw)
	inc := e.openIncidents()
	if len(inc) != 1 || !strings.HasPrefix(inc[0].Title, "Heartbeat missed") {
		t.Fatalf("%+v", inc)
	}
	// Firing again while still down does not open a second incident.
	e.fastForward(heartbeat.TimerKind)
	e.drain(tw)
	if n := len(e.openIncidents()); n != 1 {
		t.Fatalf("duplicate incidents: %d", n)
	}
	// A successful ping resolves it.
	e.call("POST", path, "", nil, 200, nil)
	if n := len(e.openIncidents()); n != 0 {
		t.Fatalf("still open after recovery: %d", n)
	}
	// And a later miss pages again (a new incident, same dedup key).
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE heartbeat SET expected_by = now() - interval '1s'`)
		return err
	})
	e.fastForward(heartbeat.TimerKind)
	e.drain(tw)
	if n := len(e.openIncidents()); n != 1 {
		t.Fatalf("second outage not raised: %d", n)
	}
}

func TestPingUnknownTokenAndStartDoesNotMoveDeadline(t *testing.T) {
	e := newEnv(t)
	e.call("GET", "/ping/deadbeef", "", nil, 404, nil)
	e.call("GET", "/ping/deadbeef/fail", "", nil, 404, nil)
	id, path := e.newHeartbeat()
	ctx := context.Background()
	var before, after string
	read := func(dst *string) {
		e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
			return tx.QueryRow(ctx, `SELECT expected_by::text FROM heartbeat WHERE id = $1::uuid`, id).Scan(dst)
		})
	}
	read(&before)
	e.call("GET", path+"/start", "", nil, 200, nil)
	read(&after)
	if before != after {
		t.Fatalf("a start ping moved the deadline: %s -> %s", before, after)
	}
	e.call("HEAD", path, "", nil, 200, nil)
	read(&after)
	if before == after {
		t.Fatal("a success ping did not move the deadline")
	}
}

func TestFailPingRaisesImmediatelyAndStoresRedactedBody(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, path := e.newHeartbeat()
	req, _ := http.NewRequest("POST", e.srv.URL+path+"/fail", strings.NewReader("backup failed: password=hunter2hunter2 at step 3"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", err, resp)
	}
	inc := e.openIncidents()
	if len(inc) != 1 {
		t.Fatalf("%+v", inc)
	}
	var body string
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT body_json::text FROM evidence WHERE incident_id = $1::uuid AND investigator = 'heartbeat_body'`, inc[0].ID).Scan(&body)
	})
	if !strings.Contains(body, "step 3") || strings.Contains(body, "hunter2hunter2") {
		t.Fatalf("evidence body %q must keep context and drop the secret", body)
	}
	// Retention job is armed once Evidence exists.
	var n int
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM timer WHERE kind = $1`, investigate.TimerEvidenceExpiry).Scan(&n)
	})
	if n != 1 {
		t.Fatalf("evidence expiry jobs: %d", n)
	}
}

func TestEvidenceExpiresPerOrgRetention(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.enqueue(trigger(e.svcTok, "ev"), 202)
	inc := e.openIncidents()
	var kept int
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		if _, err := investigate.Capture(ctx, tx, inc[0].ID, "t", map[string]any{"a": 1}); err != nil {
			t.Fatal(err)
		}
		if _, err := investigate.Capture(ctx, tx, inc[0].ID, "t", map[string]any{"b": 2}); err != nil {
			t.Fatal(err)
		}
		_, err := tx.Exec(ctx, `UPDATE evidence SET expires_at = now() - interval '1 day' WHERE body_json ? 'a'`)
		return err
	})
	e.fastForward(investigate.TimerEvidenceExpiry)
	e.drain(e.timerWorker())
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM evidence`).Scan(&kept)
	})
	if kept != 1 {
		t.Fatalf("evidence rows after expiry: %d (want 1)", kept)
	}
}

func TestEnrichmentAddsHistoryToTimelineAndNeverBlocksPaging(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.s.Engine.Enrich = investigate.NewEnricher([]investigate.Investigator{investigate.History{}, investigate.Related{}})

	// A prior incident on the same dedup key, resolved with a note.
	e.enqueue(trigger(e.svcTok, "recur"), 202)
	first := e.openIncidents()[0].ID
	e.call("POST", "/api/v1/incidents/"+first+"/resolve", e.token, map[string]any{"note": "restarted pgbouncer"}, 200, nil)
	e.enqueue(trigger(e.svcTok, "recur"), 202)
	second := e.openIncidents()[0].ID

	// The escalation timer (paging) and the enrich timer are independent.
	var kinds []string
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		rows, _ := tx.Query(ctx, `SELECT kind FROM timer WHERE subject_id = $1::uuid`, second)
		defer rows.Close()
		for rows.Next() {
			var k string
			rows.Scan(&k)
			kinds = append(kinds, k)
		}
		return nil
	})
	if len(kinds) < 2 {
		t.Fatalf("timers for incident: %v", kinds)
	}
	e.fastForward("enrich")
	e.drain(e.timerWorker())
	b := e.call("GET", "/api/v1/incidents/"+second, e.token, nil, 200, nil)
	if !strings.Contains(string(b), "restarted pgbouncer") {
		t.Fatalf("timeline lacks the prior fix: %s", b)
	}
}

func TestExternalInvestigatorSignedRedactedAndNonBlocking(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	var gotBody []byte
	var gotSig, gotTS string
	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		gotSig, gotTS = r.Header.Get("X-OpenDuty-Signature"), r.Header.Get("X-OpenDuty-Timestamp")
		w.Write([]byte(`{"summary":"likely the pgbouncer pool; token=abcdef123456 in logs","details":{"ticket":"X-1"}}`))
	}))
	defer ext.Close()
	e.s.Engine.Enrich = investigate.NewEnricher([]investigate.Investigator{investigate.External{URL: ext.URL, Secret: "shh", Label: "sre"}})

	e.enqueue(map[string]any{"routing_key": e.svcTok, "event_action": "trigger", "dedup_key": "ext1",
		"payload": map[string]any{"summary": "db down password=hunter2hunter2", "source": "s", "severity": "critical"}}, 202)
	id := e.openIncidents()[0].ID
	e.fastForward("enrich")
	e.drain(e.timerWorker())

	m := hmac.New(sha256.New, []byte("shh"))
	m.Write([]byte(gotTS + "." + string(gotBody)))
	if gotSig != "sha256="+hex.EncodeToString(m.Sum(nil)) {
		t.Fatalf("signature mismatch: %q", gotSig)
	}
	if strings.Contains(string(gotBody), "hunter2hunter2") {
		t.Fatalf("secret sent to the external investigator: %s", gotBody)
	}
	var body string
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT body_json::text FROM evidence WHERE incident_id = $1::uuid AND investigator = 'external:sre'`, id).Scan(&body)
	})
	if !strings.Contains(body, "pgbouncer") || strings.Contains(body, "abcdef123456") {
		t.Fatalf("stored evidence %q", body)
	}
	if st := e.incidentState(id); st != "triggered" {
		t.Fatalf("external investigator changed incident state: %s", st)
	}
}

func TestExternalInvestigatorFailureNeverBlocksPaging(t *testing.T) {
	e := newEnv(t)
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer bad.Close()
	e.s.Engine.Enrich = investigate.NewEnricher([]investigate.Investigator{investigate.External{URL: bad.URL, Secret: "x"}})
	e.enqueue(trigger(e.svcTok, "ext-fail"), 202)
	id := e.openIncidents()[0].ID
	e.fastForward("enrich")
	tw := e.timerWorker()
	e.drain(tw)
	b := e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, nil)
	s := string(b)
	if !strings.Contains(s, "enrichment_failed") || !strings.Contains(s, `"escalated"`) {
		t.Fatalf("want a recorded failure and an unaffected page: %s", s)
	}
}

func TestLLMExplanationIsLabelledShowsPromptRedactsAndNeverBlocksPaging(t *testing.T) {
	e := newEnv(t)
	var gotAuth, gotBody string
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotAuth, gotBody = r.Header.Get("Authorization"), string(b)
		w.Write([]byte(`{"choices":[{"message":{"content":"Two earlier incidents on this service.\nLook at the last deploy."}}]}`))
	}))
	defer llm.Close()
	e.s.Engine.Enrich = investigate.NewEnricher([]investigate.Investigator{investigate.History{}, investigate.LLM{Endpoint: llm.URL + "/v1", Model: "test-model", APIKey: "k-123"}})

	// Prior history so the deterministic investigator has something to say, and a secret in the title.
	for i := 0; i < 2; i++ {
		e.enqueue(trigger(e.svcTok, "llm-same-key"), 202)
		for _, inc := range e.openIncidents() {
			e.call("POST", "/api/v1/incidents/"+inc.ID+"/resolve", e.token, map[string]any{}, 200, nil)
		}
	}
	body := trigger(e.svcTok, "llm-same-key")
	body["payload"] = map[string]any{"summary": "db down token=hunter2secret", "source": "t", "severity": "critical"}
	e.enqueue(body, 202)

	tw := e.timerWorker()
	e.fastForward("enrich")
	e.drain(tw)

	var d struct {
		Evidence []struct {
			Investigator string
			Body         map[string]any
		}
	}
	id := e.openIncidents()[0].ID
	e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, &d)
	var llmEv map[string]any
	for _, ev := range d.Evidence {
		if ev.Investigator == "llm_explain" {
			llmEv = ev.Body
		}
	}
	if llmEv == nil {
		t.Fatalf("no llm evidence: %+v", d.Evidence)
	}
	if llmEv["generated"] != true || !strings.Contains(llmEv["response"].(string), "Look at the last deploy") {
		t.Fatalf("evidence: %+v", llmEv)
	}
	prompt := llmEv["prompt"].(map[string]any)
	if !strings.Contains(prompt["system"].(string), "do not make decisions") && !strings.Contains(prompt["system"].(string), "You do not make decisions") {
		t.Fatalf("prompt not stored: %+v", prompt)
	}
	if gotAuth != "Bearer k-123" || strings.Contains(gotBody, "hunter2secret") || strings.Contains(prompt["user"].(string), "hunter2secret") {
		t.Fatalf("secret reached the model or key missing: auth=%q", gotAuth)
	}
	// The web UI labels it as generated and shows the prompt beside the response.
	br := newBrowser(t, e)
	br.do("POST", "/login", url.Values{"email": {e.email}, "password": {"correct-horse-1"}}, br.base)
	code, page, _ := br.do("GET", "/incidents/"+id, nil, "")
	if code != 200 || !strings.Contains(page, "AI generated") || !strings.Contains(page, "You help an on-call engineer") || !strings.Contains(page, "Look at the last deploy") {
		t.Fatalf("detail page: %d", code)
	}
}

func TestLLMEndpointDownNeverBlocksOrFailsTheIncident(t *testing.T) {
	e := newEnv(t)
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	dead.Close() // nothing listens any more
	e.s.Engine.Enrich = investigate.NewEnricher([]investigate.Investigator{investigate.History{}, investigate.Related{}, investigate.LLM{Endpoint: dead.URL, Model: "m"}})
	e.enqueue(trigger(e.svcTok, uniq("a")), 202)
	e.enqueue(trigger(e.svcTok, uniq("b")), 202) // gives Related something to report
	tw := e.timerWorker()
	e.fastForward("enrich")
	e.drain(tw)
	for _, inc := range e.openIncidents() {
		if inc.State != "triggered" {
			t.Fatalf("incident disturbed: %+v", inc)
		}
	}
	id := e.openIncidents()[0].ID
	var d struct {
		Evidence []struct{ Investigator string }
		Timeline []struct{ Kind string }
	}
	e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, &d)
	failed := false
	for _, ev := range d.Timeline {
		if ev.Kind == "enrichment_failed" {
			failed = true
		}
	}
	for _, ev := range d.Evidence {
		if ev.Investigator == "llm_explain" {
			t.Fatal("llm evidence recorded despite the endpoint being down")
		}
	}
	if !failed {
		t.Fatalf("failure not recorded on the timeline: %+v", d.Timeline)
	}
}

// ---- run-time limits (#61) ----

func (e *env) newLimitedHeartbeat(maxSecs int) (id, path string) {
	e.t.Helper()
	var hb struct {
		ID   string `json:"id"`
		Path string `json:"ping_path"`
	}
	e.call("POST", "/api/v1/heartbeats", e.token, map[string]any{"service_id": e.svc, "name": uniq("job"), "interval_seconds": 3600, "grace_seconds": 600, "max_duration_seconds": maxSecs}, 201, &hb)
	return hb.ID, hb.Path
}

func (e *env) timersOfKind(kind string) int {
	e.t.Helper()
	ctx := context.Background()
	var n int
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM timer WHERE kind = $1`, kind).Scan(&n)
	}); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// backdateStart pretends the current run began `ago` seconds ago.
func (e *env) backdateStart(id string, ago int) {
	e.t.Helper()
	ctx := context.Background()
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE heartbeat SET last_start_at = now() - make_interval(secs => $2::int) WHERE id = $1::uuid`, id, ago)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) heartbeat(id string) map[string]any {
	e.t.Helper()
	var l struct {
		Heartbeats []map[string]any `json:"heartbeats"`
	}
	e.call("GET", "/api/v1/heartbeats", e.token, nil, 200, &l)
	for _, h := range l.Heartbeats {
		if h["id"] == id {
			return h
		}
	}
	e.t.Fatalf("heartbeat %s not listed", id)
	return nil
}

func (e *env) incidentsWithTitle(substr string) (open, resolved int) {
	e.t.Helper()
	for _, state := range []string{"triggered", "resolved"} {
		var l struct {
			Incidents []struct{ Title string }
		}
		e.call("GET", "/api/v1/incidents?state="+state, e.token, nil, 200, &l)
		for _, i := range l.Incidents {
			if strings.Contains(i.Title, substr) {
				if state == "triggered" {
					open++
				} else {
					resolved++
				}
			}
		}
	}
	return
}

func TestRunThatOverrunsRaisesOneIncidentAndFinishingResolvesIt(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	id, path := e.newLimitedHeartbeat(30)
	name := e.heartbeat(id)["name"].(string)

	e.call("GET", path+"/start", "", nil, 200, nil)
	if e.timersOfKind(heartbeat.OverrunTimerKind) != 1 {
		t.Fatal("a start ping on a limited heartbeat must arm the overrun timer")
	}
	if h := e.heartbeat(id); h["running"] != true || h["max_duration_seconds"].(float64) != 30 {
		t.Fatalf("%+v", h)
	}
	// Not yet overrun: the timer firing early re-arms and says nothing.
	e.fastForward(heartbeat.OverrunTimerKind)
	e.drain(tw)
	if open, _ := e.incidentsWithTitle(name); open != 0 {
		t.Fatalf("a run inside its limit must not alert, got %d", open)
	}
	// Now it has run past the limit.
	e.backdateStart(id, 45)
	e.fastForward(heartbeat.OverrunTimerKind)
	e.drain(tw)
	if open, _ := e.incidentsWithTitle("Job still running after 30s: " + name); open != 1 {
		t.Fatalf("want exactly one overrun incident, got %d", open)
	}
	if h := e.heartbeat(id); h["overrun"] != true {
		t.Fatalf("overrun flag not set: %+v", h)
	}
	if e.timersOfKind(heartbeat.OverrunTimerKind) != 0 {
		t.Fatal("the overrun timer must be spent once it has alerted")
	}
	// A second pass must not page again.
	e.drain(tw)
	if open, _ := e.incidentsWithTitle(name); open != 1 {
		t.Fatalf("duplicate overrun incident: %d", open)
	}
	// The job finally finishes: the incident resolves and the flags clear.
	e.call("GET", path, "", nil, 200, nil)
	if open, resolved := e.incidentsWithTitle("Job still running after 30s: " + name); open != 0 || resolved != 1 {
		t.Fatalf("finishing should resolve the overrun incident: open=%d resolved=%d", open, resolved)
	}
	if h := e.heartbeat(id); h["overrun"] != false || h["running"] != false {
		t.Fatalf("%+v", h)
	}
}

func TestRunThatFinishesInTimeNeverAlerts(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	id, path := e.newLimitedHeartbeat(30)
	name := e.heartbeat(id)["name"].(string)
	e.call("GET", path+"/start", "", nil, 200, nil)
	e.call("GET", path, "", nil, 200, nil)
	// The timer from that run is still pending. When it fires, the job is done.
	e.fastForward(heartbeat.OverrunTimerKind)
	e.drain(tw)
	if open, resolved := e.incidentsWithTitle(name); open+resolved != 0 {
		t.Fatalf("a finished run must not alert: open=%d resolved=%d", open, resolved)
	}
	if e.timersOfKind(heartbeat.OverrunTimerKind) != 0 {
		t.Fatal("a stale timer should clean itself up")
	}
}

func TestStaleOverrunTimerWatchesTheRunThatIsGoingNow(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	id, path := e.newLimitedHeartbeat(30)
	name := e.heartbeat(id)["name"].(string)
	// Run 1 finishes, leaving its timer pending. Run 2 starts: its own Schedule is
	// a no-op because the key exists, so the old timer must cover it.
	e.call("GET", path+"/start", "", nil, 200, nil)
	e.call("GET", path, "", nil, 200, nil)
	e.call("GET", path+"/start", "", nil, 200, nil)
	e.fastForward(heartbeat.OverrunTimerKind)
	e.drain(tw)
	if open, _ := e.incidentsWithTitle(name); open != 0 {
		t.Fatal("run 2 only just started; the old timer must not alert early")
	}
	if e.timersOfKind(heartbeat.OverrunTimerKind) != 1 {
		t.Fatal("the old timer must re-arm for run 2's real deadline")
	}
	e.backdateStart(id, 40)
	e.fastForward(heartbeat.OverrunTimerKind)
	e.drain(tw)
	if open, _ := e.incidentsWithTitle("Job still running after 30s: " + name); open != 1 {
		t.Fatalf("run 2 overran and must be reported: %d", open)
	}
}

func TestFailPingEndsAnOverrunAndRaisesTheFailure(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	id, path := e.newLimitedHeartbeat(30)
	name := e.heartbeat(id)["name"].(string)
	e.call("GET", path+"/start", "", nil, 200, nil)
	e.backdateStart(id, 60)
	e.fastForward(heartbeat.OverrunTimerKind)
	e.drain(tw)
	e.call("GET", path+"/fail", "", nil, 200, nil)
	if _, resolved := e.incidentsWithTitle("Job still running"); resolved != 1 {
		t.Fatal("a failed finish still ends the 'running too long' incident")
	}
	if open, _ := e.incidentsWithTitle("Heartbeat reported failure: " + name); open != 1 {
		t.Fatal("and the failure itself must be raised")
	}
}

func TestHeartbeatWithoutALimitArmsNothingOnStart(t *testing.T) {
	e := newEnv(t)
	_, path := e.newHeartbeat()
	e.call("GET", path+"/start", "", nil, 200, nil)
	if n := e.timersOfKind(heartbeat.OverrunTimerKind); n != 0 {
		t.Fatalf("no limit, no overrun timer: %d", n)
	}
}

func TestHeartbeatLimitValidationUpdateAndDelete(t *testing.T) {
	e := newEnv(t)
	mk := func(max int) map[string]any {
		return map[string]any{"service_id": e.svc, "name": uniq("job"), "interval_seconds": 60, "max_duration_seconds": max}
	}
	e.call("POST", "/api/v1/heartbeats", e.token, mk(-1), 400, nil)
	e.call("POST", "/api/v1/heartbeats", e.token, mk(604801), 400, nil)
	e.call("POST", "/api/v1/heartbeats", e.token, mk(604800), 201, nil)

	id, _ := e.newHeartbeat()
	if h := e.heartbeat(id); h["max_duration_seconds"] != nil {
		t.Fatalf("no limit by default: %+v", h)
	}
	e.call("PATCH", "/api/v1/heartbeats/"+id, e.token, map[string]any{"max_duration_seconds": 120}, 200, nil)
	if h := e.heartbeat(id); h["max_duration_seconds"].(float64) != 120 || h["interval_seconds"].(float64) != 60 {
		t.Fatalf("set the limit without touching the rest: %+v", h)
	}
	e.call("PATCH", "/api/v1/heartbeats/"+id, e.token, map[string]any{"grace_seconds": 5}, 200, nil)
	if h := e.heartbeat(id); h["max_duration_seconds"].(float64) != 120 || h["grace_seconds"].(float64) != 5 {
		t.Fatalf("an unrelated edit must keep the limit: %+v", h)
	}
	e.call("PATCH", "/api/v1/heartbeats/"+id, e.token, map[string]any{"max_duration_seconds": 0}, 200, nil)
	if h := e.heartbeat(id); h["max_duration_seconds"] != nil {
		t.Fatalf("0 clears the limit: %+v", h)
	}
	e.call("PATCH", "/api/v1/heartbeats/"+id, e.token, map[string]any{"max_duration_seconds": -5}, 400, nil)
	e.call("PATCH", "/api/v1/heartbeats/"+id, e.token, map[string]any{"interval_seconds": 5}, 400, nil)
	e.call("PATCH", "/api/v1/heartbeats/00000000-0000-0000-0000-000000000000", e.token, map[string]any{"grace_seconds": 5}, 404, nil)

	e.call("DELETE", "/api/v1/heartbeats/"+id, e.token, nil, 200, nil)
	e.call("DELETE", "/api/v1/heartbeats/"+id, e.token, nil, 404, nil)
}

func TestRemovingTheLimitSilencesARunningWatch(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	id, path := e.newLimitedHeartbeat(30)
	name := e.heartbeat(id)["name"].(string)
	e.call("GET", path+"/start", "", nil, 200, nil)
	e.call("PATCH", "/api/v1/heartbeats/"+id, e.token, map[string]any{"max_duration_seconds": 0}, 200, nil)
	e.backdateStart(id, 600)
	e.fastForward(heartbeat.OverrunTimerKind)
	e.drain(tw)
	if open, _ := e.incidentsWithTitle(name); open != 0 {
		t.Fatal("with the limit removed, a pending timer must not alert")
	}
}

func TestOverrunDeduplicatesWhileOpenButReopensAfterAHumanResolvesIt(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	id, path := e.newLimitedHeartbeat(30)
	name := e.heartbeat(id)["name"].(string)
	title := "Job still running after 30s: " + name
	overrun := func() {
		e.call("GET", path+"/start", "", nil, 200, nil)
		e.backdateStart(id, 60)
		e.fastForward(heartbeat.OverrunTimerKind)
		e.drain(tw)
	}
	overrun()
	// The job restarts without ever finishing and overruns again while the first incident is still open.
	overrun()
	if open, _ := e.incidentsWithTitle(title); open != 1 {
		t.Fatalf("a repeat overrun must fold into the open incident, got %d open", open)
	}
	// A person resolves it by hand, but the job is still hung and restarts again.
	var l struct {
		Incidents []struct{ ID, Title string }
	}
	e.call("GET", "/api/v1/incidents?state=triggered", e.token, nil, 200, &l)
	for _, i := range l.Incidents {
		if i.Title == title {
			e.call("POST", "/api/v1/incidents/"+i.ID+"/resolve", e.token, nil, 200, nil)
		}
	}
	overrun()
	if open, resolved := e.incidentsWithTitle(title); open != 1 || resolved != 1 {
		t.Fatalf("a new overrun after a manual resolve must page again: open=%d resolved=%d", open, resolved)
	}
}

func TestHeartbeatExpiryWaitsForWriteRecovery(t *testing.T) {
	e := newEnv(t)
	_, path := e.newHeartbeat()
	e.store.SetPingThreshold(time.Nanosecond)
	e.call("GET", path, "", nil, 200, nil)
	reset := func() {
		e.ownerExec(func(c *pgx.Conn) {
			_, err := c.Exec(t.Context(), "UPDATE ping_pressure SET defer_until='-infinity'")
			if err != nil {
				t.Error(err)
			}
		})
	}
	defer reset()
	if err := e.store.InTenant(t.Context(), e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(t.Context(), "UPDATE heartbeat SET expected_by=now()-interval '1 second'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.fastForward(heartbeat.TimerKind)
	e.drain(e.timerWorker())
	if len(e.openIncidents()) != 0 {
		t.Fatal("premature page")
	}
	reset()
	e.fastForward(heartbeat.TimerKind)
	e.drain(e.timerWorker())
	if len(e.openIncidents()) != 1 {
		t.Fatal("miss never detected")
	}
}
