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

	"github.com/openduty/openduty/internal/heartbeat"
	"github.com/openduty/openduty/internal/investigate"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

func (e *env) timerWorker() *timerq.Worker {
	h := e.s.Engine.Handlers()
	h[heartbeat.TimerKind] = heartbeat.Handler(e.s.Engine)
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
