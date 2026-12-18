package checks

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/core"
	"github.com/openduty/openduty/internal/db"
	"github.com/openduty/openduty/internal/tenancy"
)

type raised struct {
	Key, Urgency, Summary string
	Resolve               bool
}

type fakeRaiser struct {
	mu  sync.Mutex
	log []raised
}

func (f *fakeRaiser) Trigger(_ context.Context, _ tenancy.TenantTx, a core.Alert) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, raised{Key: a.DedupKey, Urgency: a.Urgency, Summary: a.Summary})
	return "inc", nil
}
func (f *fakeRaiser) Resolve(_ context.Context, _ tenancy.TenantTx, _, key, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, raised{Key: key, Resolve: true})
	return nil
}
func (f *fakeRaiser) reset()       { f.mu.Lock(); f.log = nil; f.mu.Unlock() }
func (f *fakeRaiser) n() int       { f.mu.Lock(); defer f.mu.Unlock(); return len(f.log) }
func (f *fakeRaiser) last() raised { f.mu.Lock(); defer f.mu.Unlock(); return f.log[len(f.log)-1] }

type env struct {
	t     *testing.T
	store *tenancy.Store
	owner *pgx.Conn
	org   string
	svc   string
	rz    *fakeRaiser
}

func setup(t *testing.T) *env {
	t.Helper()
	ou, au := os.Getenv("OPENDUTY_TEST_OWNER_URL"), os.Getenv("OPENDUTY_TEST_APP_URL")
	if ou == "" || au == "" {
		t.Skip("integration env not set")
	}
	ctx := context.Background()
	oc, err := pgx.Connect(ctx, ou)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { oc.Close(ctx) })
	if _, err := db.Migrate(ctx, oc); err != nil {
		t.Fatal(err)
	}
	if _, err := oc.Exec(ctx, `SELECT ensure_check_result_partitions((now() AT TIME ZONE 'UTC')::date - 1, 4)`); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, au)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := tenancy.NewStore(pool)
	slug := fmt.Sprintf("chk-%d", time.Now().UnixNano())
	org, err := st.CreateOrg(ctx, "Chk", slug)
	if err != nil {
		t.Fatal(err)
	}
	user, err := st.Register(ctx, org, slug+"@x.test", "U", "correct-horse-1")
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, store: st, owner: oc, org: org, rz: &fakeRaiser{}}
	if err := st.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		var pol string
		if err := tx.QueryRow(ctx, `INSERT INTO escalation_policy (org_id, name) VALUES ($1::uuid,'p') RETURNING id::text`, org).Scan(&pol); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO escalation_step (org_id, policy_id, step_index, target_kind, target_id) VALUES ($1::uuid,$2::uuid,0,'user',$3::uuid)`, org, pol, user); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO service (org_id, name, slug, escalation_policy_id) VALUES ($1::uuid,'web','web',$2::uuid) RETURNING id::text`, org, pol).Scan(&e.svc)
	}); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) tenant(fn func(tx tenancy.TenantTx)) {
	e.t.Helper()
	if err := e.store.InTenant(context.Background(), e.org, "", func(tx tenancy.TenantTx) error { fn(tx); return nil }); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) enrol(labels string) (agentID string) {
	e.t.Helper()
	ctx := context.Background()
	tok := fmt.Sprintf("odenr_%d", time.Now().UnixNano())
	e.tenant(func(tx tenancy.TenantTx) {
		if _, err := tx.Exec(ctx, `INSERT INTO agent_enrolment (org_id, token_hash, labels, expires_at) VALUES ($1::uuid,$2,$3::jsonb, now() + interval '1 hour')`,
			e.org, []byte(tok), labels); err != nil {
			e.t.Fatal(err)
		}
	})
	id, _, err := e.store.AgentEnrol(ctx, []byte(tok), "agent", []byte("sess-"+tok), "1.0", 1)
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) check(name, selector string, cq, rq int) string {
	e.t.Helper()
	ctx := context.Background()
	var id string
	e.tenant(func(tx tenancy.TenantTx) {
		if err := tx.QueryRow(ctx, `INSERT INTO check_def (org_id, service_id, name, kind, target, interval_seconds, timeout_seconds, agent_selector_json, confirm_quorum, recovery_quorum)
		    VALUES ($1::uuid,$2::uuid,$3,'tcp','example.com:443',60,10,$4::jsonb,$5,$6) RETURNING id::text`, e.org, e.svc, name, selector, cq, rq).Scan(&id); err != nil {
			e.t.Fatal(err)
		}
		if err := Reconcile(ctx, tx); err != nil {
			e.t.Fatal(err)
		}
	})
	return id
}

func (e *env) ingest(agent string, skewMS int64, b Batch) IngestStats {
	e.t.Helper()
	var st IngestStats
	e.tenant(func(tx tenancy.TenantTx) {
		var err error
		st, err = IngestBatch(context.Background(), tx, AgentInfo{ID: agent, SkewMS: skewMS}, b)
		if err != nil {
			e.t.Fatal(err)
		}
	})
	return st
}

func (e *env) evaluate(check string) string {
	e.t.Helper()
	var s string
	e.tenant(func(tx tenancy.TenantTx) {
		var err error
		s, err = Evaluate(context.Background(), tx, e.rz, check)
		if err != nil {
			e.t.Fatal(err)
		}
	})
	return s
}

func res(check string, ts time.Time, ok bool) Result {
	return Result{CheckID: check, TS: ts, OK: ok, LatencyMS: 12}
}

// ---- assignment ----

func TestAssignmentFromLabelSelectorsAndRevocation(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	eu, us := e.enrol(`{"region":"eu"}`), e.enrol(`{"region":"us"}`)
	euOnly := e.check("eu-only", `{"region":"eu"}`, 1, 1)
	all := e.check("everywhere", `{}`, 1, 1)
	got := map[string][]string{}
	e.tenant(func(tx tenancy.TenantTx) {
		for _, a := range []string{eu, us} {
			specs, ver, err := AssignmentsFor(ctx, tx, a)
			if err != nil || ver == "" {
				t.Fatal(err)
			}
			for _, s := range specs {
				got[a] = append(got[a], s.ID)
			}
		}
	})
	if len(got[eu]) != 2 || len(got[us]) != 1 || got[us][0] != all {
		t.Fatalf("eu=%v us=%v (euOnly=%s all=%s)", got[eu], got[us], euOnly, all)
	}
	// Revoking removes assignments immediately and resolution stops.
	e.tenant(func(tx tenancy.TenantTx) {
		tx.Exec(ctx, `UPDATE agent SET state='revoked' WHERE id = $1::uuid`, eu)
		Reconcile(ctx, tx)
		specs, _, _ := AssignmentsFor(ctx, tx, eu)
		if len(specs) != 0 {
			t.Fatalf("revoked agent still assigned: %v", specs)
		}
	})
	if ok, _ := e.store.AgentActive(ctx, eu); ok {
		t.Fatal("revoked agent still active")
	}
	// Version fingerprint changes when a check changes.
	var v1, v2 string
	e.tenant(func(tx tenancy.TenantTx) {
		_, v1, _ = AssignmentsFor(ctx, tx, us)
		tx.Exec(ctx, `UPDATE check_def SET version = version + 1 WHERE id = $1::uuid`, all)
		_, v2, _ = AssignmentsFor(ctx, tx, us)
	})
	if v1 == v2 {
		t.Fatal("assignment version did not change")
	}
}

func TestEnrolmentIsSingleUseExpiringAndOrgComesFromIt(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	tok := fmt.Sprintf("odenr_single_%d", time.Now().UnixNano())
	e.tenant(func(tx tenancy.TenantTx) {
		tx.Exec(ctx, `INSERT INTO agent_enrolment (org_id, token_hash, labels, expires_at) VALUES ($1::uuid,$2,'{"k":"v"}', now() + interval '1 hour')`, e.org, []byte(tok))
		tx.Exec(ctx, `INSERT INTO agent_enrolment (org_id, token_hash, labels, expires_at) VALUES ($1::uuid,$2,'{}', now() - interval '1 minute')`, e.org, []byte(tok+"-old"))
	})
	id, org, err := e.store.AgentEnrol(ctx, []byte(tok), "a", []byte("s1"+tok), "1", 1)
	if err != nil || org != e.org {
		t.Fatalf("%v org=%s", err, org)
	}
	if _, _, err := e.store.AgentEnrol(ctx, []byte(tok), "a", []byte("s2"+tok), "1", 1); err != tenancy.ErrBadEnrolment {
		t.Fatalf("token reused: %v", err)
	}
	if _, _, err := e.store.AgentEnrol(ctx, []byte(tok+"-old"), "a", []byte("s3"+tok), "1", 1); err != tenancy.ErrBadEnrolment {
		t.Fatalf("expired token accepted: %v", err)
	}
	if _, _, err := e.store.AgentEnrol(ctx, []byte("nope"), "a", []byte("s4"+tok), "1", 1); err != tenancy.ErrBadEnrolment {
		t.Fatalf("unknown token accepted: %v", err)
	}
	// Session resolves to the right agent/org; rotation keeps the old token valid briefly.
	a, o, ok, _ := e.store.AgentResolve(ctx, []byte("s1"+tok))
	if !ok || a != id || o != e.org {
		t.Fatalf("resolve %v %v %v", a, o, ok)
	}
	e.store.AgentRotate(ctx, id, []byte("rotated"+tok))
	if _, _, ok, _ := e.store.AgentResolve(ctx, []byte("rotated"+tok)); !ok {
		t.Fatal("new token not valid")
	}
	if _, _, ok, _ := e.store.AgentResolve(ctx, []byte("s1"+tok)); !ok {
		t.Fatal("previous token should stay valid for the grace period")
	}
	e.owner.Exec(ctx, `UPDATE agent SET prev_valid_until = now() - interval '1 second' WHERE id = $1::uuid`, id)
	if _, _, ok, _ := e.store.AgentResolve(ctx, []byte("s1"+tok)); ok {
		t.Fatal("previous token valid after grace period")
	}
	// Labels were set by the enrolment.
	var labels string
	e.tenant(func(tx tenancy.TenantTx) {
		tx.QueryRow(ctx, `SELECT labels::text FROM agent WHERE id = $1::uuid`, id).Scan(&labels)
	})
	if !strings.Contains(labels, `"k": "v"`) {
		t.Fatalf("labels %s", labels)
	}
	// Revocation is immediate.
	e.tenant(func(tx tenancy.TenantTx) { tx.Exec(ctx, `UPDATE agent SET state='revoked' WHERE id = $1::uuid`, id) })
	if _, _, ok, _ := e.store.AgentResolve(ctx, []byte("rotated"+tok)); ok {
		t.Fatal("revoked agent still resolves")
	}
}

// ---- the replay boundary ----

func TestSkewedClockWithStaleFailureBufferNeverPagesLive(t *testing.T) {
	e := setup(t)
	a := e.enrol(`{}`)
	c := e.check("c", `{}`, 1, 1)
	now := time.Now()

	// The agent's clock is one hour AHEAD of the server. It reconnects and flushes a buffer of
	// failures from 30 minutes ago (server time) WITHOUT marking them replayed.
	agentNow := now.Add(time.Hour)
	skewMS := now.UnixMilli() - agentNow.UnixMilli() // what Hello measures: server - agent
	var stale []Result
	for i := 0; i < 5; i++ {
		stale = append(stale, res(c, agentNow.Add(-30*time.Minute+time.Duration(i)*time.Minute), false))
	}
	st := e.ingest(a, skewMS, Batch{Seq: 1, Replayed: false, Results: stale})
	if st.Live != 0 || st.Historical != 5 || len(st.Evaluate) != 0 {
		t.Fatalf("stale buffer treated as live: %+v", st)
	}
	// Nothing reached agent state, so nothing can page.
	var n int
	e.tenant(func(tx tenancy.TenantTx) {
		tx.QueryRow(context.Background(), `SELECT count(*) FROM check_agent_state WHERE check_id = $1::uuid`, c).Scan(&n)
	})
	if n != 0 {
		t.Fatal("historical results moved live agent state")
	}
	// ...but they are stored, flagged and stamped with the server's receive time.
	var replayed, total int
	var recvOK bool
	e.tenant(func(tx tenancy.TenantTx) {
		tx.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE replayed), count(*), bool_and(received_at > now() - interval '1 minute') FROM check_result WHERE check_id = $1::uuid`, c).Scan(&replayed, &total, &recvOK)
	})
	if replayed != 5 || total != 5 || !recvOK {
		t.Fatalf("stored: replayed=%d total=%d received_at ok=%v", replayed, total, recvOK)
	}
	// A genuinely fresh failure from the same skewed agent IS live.
	st = e.ingest(a, skewMS, Batch{Seq: 2, Results: []Result{res(c, agentNow, false)}})
	if st.Live != 1 || len(st.Evaluate) != 1 {
		t.Fatalf("fresh failure not live: %+v", st)
	}
}

func TestReplayFlagTimestampClampingAndForeignChecks(t *testing.T) {
	e := setup(t)
	a, b := e.enrol(`{"r":"a"}`), e.enrol(`{"r":"b"}`)
	mine := e.check("mine", `{"r":"a"}`, 1, 1)
	now := time.Now()
	// Marked replayed: historical even though fresh.
	if st := e.ingest(a, 0, Batch{Seq: 1, Replayed: true, Results: []Result{res(mine, now, false)}}); st.Historical != 1 || st.Live != 0 {
		t.Fatalf("%+v", st)
	}
	// Future timestamps are clamped to receive time (and still live, since they are "now").
	var ts time.Time
	st := e.ingest(a, 0, Batch{Seq: 2, Results: []Result{res(mine, now.Add(48*time.Hour), true)}})
	if st.Live != 1 {
		t.Fatalf("%+v", st)
	}
	e.tenant(func(tx tenancy.TenantTx) {
		tx.QueryRow(context.Background(), `SELECT max(ts) FROM check_result WHERE check_id = $1::uuid`, mine).Scan(&ts)
	})
	if ts.After(time.Now().Add(10 * time.Second)) {
		t.Fatalf("future timestamp stored: %v", ts)
	}
	// Ancient timestamps are clamped and historical.
	if st := e.ingest(a, 0, Batch{Seq: 3, Results: []Result{res(mine, now.Add(-400*24*time.Hour), false)}}); st.Historical != 1 {
		t.Fatalf("%+v", st)
	}
	// Results for a check not assigned to the sender are rejected (agent b is not selected).
	if st := e.ingest(b, 0, Batch{Seq: 1, Results: []Result{res(mine, now, false)}}); st.Rejected != 1 || st.Live != 0 {
		t.Fatalf("foreign check accepted: %+v", st)
	}
	// An unacked batch re-sent is recognised and not double counted.
	if st := e.ingest(a, 0, Batch{Seq: 3, Results: []Result{res(mine, now, false)}}); !st.Duplicate {
		t.Fatalf("duplicate not detected: %+v", st)
	}
}

func TestOnlyFailuresAndTransitionsTriggerEvaluation(t *testing.T) {
	e := setup(t)
	a := e.enrol(`{}`)
	c := e.check("c", `{}`, 1, 1)
	now := time.Now()
	st := e.ingest(a, 0, Batch{Seq: 1, Results: []Result{res(c, now, true)}})
	if len(st.Evaluate) != 1 { // first sighting is a transition
		t.Fatalf("first result: %+v", st)
	}
	st = e.ingest(a, 0, Batch{Seq: 2, Results: []Result{res(c, now.Add(time.Second), true)}})
	if len(st.Evaluate) != 0 {
		t.Fatalf("steady success caused evaluation: %+v", st)
	}
	st = e.ingest(a, 0, Batch{Seq: 3, Results: []Result{res(c, now.Add(2*time.Second), false)}})
	if len(st.Evaluate) != 1 {
		t.Fatalf("failure not evaluated: %+v", st)
	}
}

// ---- quorum ----

func (e *env) failNow(agent, check string, ok bool, seq int64) {
	e.t.Helper()
	e.ingest(agent, 0, Batch{Seq: seq, Results: []Result{res(check, time.Now(), ok)}})
}

func TestQuorumPartialDownRecoveryTransitions(t *testing.T) {
	e := setup(t)
	a1, a2 := e.enrol(`{}`), e.enrol(`{}`)
	c := e.check("quorum", `{}`, 2, 1)
	e.failNow(a1, c, true, 1)
	e.failNow(a2, c, true, 1)
	if s := e.evaluate(c); s != "up" {
		t.Fatalf("both passing: %s", s)
	}
	e.rz.reset()

	// One of two fails: lower-urgency regional incident, not a page-worthy outage.
	e.failNow(a1, c, false, 2)
	if s := e.evaluate(c); s != "partial" || e.rz.n() != 1 || e.rz.last().Urgency != "low" || !strings.HasSuffix(e.rz.last().Key, ":partial") {
		t.Fatalf("partial: state=%s log=%+v", s, e.rz.log)
	}
	// Both fail: down, high urgency, and the partial one is resolved (superseded).
	e.rz.reset()
	e.failNow(a2, c, false, 2)
	if s := e.evaluate(c); s != "down" {
		t.Fatalf("down: %s", s)
	}
	if len(e.rz.log) != 2 || e.rz.log[0].Urgency != "high" || !e.rz.log[1].Resolve || !strings.HasSuffix(e.rz.log[1].Key, ":partial") {
		t.Fatalf("down log: %+v", e.rz.log)
	}
	// Evaluating again while still down does nothing new.
	e.rz.reset()
	if e.evaluate(c); e.rz.n() != 0 {
		t.Fatalf("re-raised: %+v", e.rz.log)
	}
	// One agent recovers: below quorum, so the outage resolves and degrades to partial.
	e.failNow(a1, c, true, 3)
	e.rz.reset()
	if s := e.evaluate(c); s != "partial" || e.rz.n() != 2 || !e.rz.log[0].Resolve || strings.HasSuffix(e.rz.log[0].Key, ":partial") {
		t.Fatalf("down->partial: %s %+v", s, e.rz.log)
	}
	// Everyone recovers: partial resolves, state up.
	e.failNow(a2, c, true, 3)
	e.rz.reset()
	if s := e.evaluate(c); s != "up" || e.rz.n() != 1 || !e.rz.last().Resolve {
		t.Fatalf("recovery: %s %+v", s, e.rz.log)
	}
}

func TestSingleAgentDownAndUp(t *testing.T) {
	e := setup(t)
	a := e.enrol(`{}`)
	c := e.check("solo", `{}`, 1, 1)
	e.failNow(a, c, false, 1)
	if s := e.evaluate(c); s != "down" || e.rz.last().Urgency != "high" {
		t.Fatalf("%s %+v", s, e.rz.log)
	}
	e.failNow(a, c, true, 2)
	if s := e.evaluate(c); s != "up" || !e.rz.last().Resolve {
		t.Fatalf("%s %+v", s, e.rz.log)
	}
}

func TestQuietAgentsCountAsNeitherFailingNorPassing(t *testing.T) {
	e := setup(t)
	a1, a2 := e.enrol(`{}`), e.enrol(`{}`)
	c := e.check("quiet", `{}`, 2, 1)
	e.failNow(a1, c, false, 1)
	e.failNow(a2, c, false, 1)
	if s := e.evaluate(c); s != "down" {
		t.Fatal(s)
	}
	// a2 goes silent for longer than the confirm window: it no longer counts as failing,
	// so one remaining failure is below quorum -> not "down" any more evidence-wise;
	// and a silent agent's old pass would not count towards recovery either.
	e.tenant(func(tx tenancy.TenantTx) {
		tx.Exec(context.Background(), `UPDATE check_agent_state SET last_result_at = now() - interval '1 hour' WHERE agent_id = $1::uuid`, a2)
	})
	e.rz.reset()
	// Absence of evidence is not recovery: one failing agent and one silent one leaves the outage as is.
	if s := e.evaluate(c); s != "down" || e.rz.n() != 0 {
		t.Fatalf("with one quiet agent: %s %+v", s, e.rz.log)
	}
	// The remaining agent passing is enough to recover; the silent one is not held against it.
	e.failNow(a1, c, true, 2)
	if s := e.evaluate(c); s != "up" || !e.rz.last().Resolve {
		t.Fatalf("recovery with a quiet agent: %s %+v", s, e.rz.log)
	}
}

// ---- maintenance ----

func TestMaintenanceRollsUpDropsAndIsIdempotent(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	a := e.enrol(`{}`)
	c := e.check("m", `{}`, 1, 1)
	yesterday := time.Now().UTC().Truncate(24 * time.Hour).Add(-6 * time.Hour)
	e.tenant(func(tx tenancy.TenantTx) {
		for i := 0; i < 6; i++ {
			ok := i%3 != 0
			if _, err := tx.Exec(ctx, `INSERT INTO check_result (org_id, check_id, agent_id, ts, received_at, ok, latency_ms) VALUES ($1::uuid,$2::uuid,$3::uuid,$4,now(),$5,$6)`,
				e.org, c, a, yesterday.Add(time.Duration(i)*10*time.Second), ok, 100+i); err != nil {
				t.Fatal(err)
			}
		}
	})
	// "Now" is three days on, so yesterday's partition is old enough to roll up and drop.
	future := time.Now().Add(72 * time.Hour)
	for i := 0; i < 2; i++ { // second run proves idempotence
		if _, err := e.owner.Exec(ctx, `SELECT check_maintenance($1)`, future); err != nil {
			t.Fatal(err)
		}
	}
	defer e.owner.Exec(ctx, `SELECT ensure_check_result_partitions((now() AT TIME ZONE 'UTC')::date - 1, 4)`)
	var total, failed int
	var maxLat int
	e.tenant(func(tx tenancy.TenantTx) {
		tx.QueryRow(ctx, `SELECT coalesce(sum(total),0), coalesce(sum(failed),0), coalesce(max(latency_max_ms),0) FROM check_rollup_1m WHERE check_id = $1::uuid`, c).Scan(&total, &failed, &maxLat)
	})
	if total != 6 || failed != 2 || maxLat != 105 {
		t.Fatalf("rollup total=%d failed=%d max=%d", total, failed, maxLat)
	}
	var left int
	e.owner.QueryRow(ctx, `SELECT count(*) FROM check_result WHERE check_id = $1::uuid`, c).Scan(&left)
	if left != 0 {
		t.Fatalf("raw rows remain after rollup: %d", left)
	}
	// agent_id is kept on the rollup.
	var agentKept int
	e.owner.QueryRow(ctx, `SELECT count(*) FROM check_rollup_1m WHERE check_id = $1::uuid AND agent_id = $2::uuid`, c, a).Scan(&agentKept)
	if agentKept == 0 {
		t.Fatal("rollup lost agent_id")
	}
}

func TestValidateConfigNewAssertions(t *testing.T) {
	good := []map[string]any{
		{"body_regex": `v\d+`},
		{"json_path": "$.a", "json_min": 1.0, "json_max": 9.0},
		{"max_response_ms": 1500.0},
		{"expect_headers": map[string]any{"Content-Type": "json"}},
	}
	for _, c := range good {
		if err := ValidateConfig("http", c); err != nil {
			t.Errorf("%v: %v", c, err)
		}
	}
	bad := map[string]map[string]any{
		"invalid regex":     {"body_regex": `(`},
		"min needs path":    {"json_min": 1.0},
		"min not a number":  {"json_path": "$.a", "json_min": "x"},
		"zero ms":           {"max_response_ms": 0.0},
		"too many ms":       {"max_response_ms": 600000.0},
		"fractional ms":     {"max_response_ms": 1.5},
		"empty header map":  {"expect_headers": map[string]any{}},
		"header wants text": {"expect_headers": map[string]any{"X-A": 3.0}},
		"header empty text": {"expect_headers": map[string]any{"X-A": ""}},
	}
	for name, c := range bad {
		if err := ValidateConfig("http", c); err == nil {
			t.Errorf("%s should be rejected", name)
		}
	}
	if err := ValidateConfig("tcp", map[string]any{"max_response_ms": 100.0}); err == nil {
		t.Error("tcp checks have no response-time assertion; an unknown option must be rejected")
	}
}

func TestValidateConfigNewKinds(t *testing.T) {
	good := map[string]map[string]any{
		"icmp":     {"count": 5.0, "max_loss_percent": 0.0, "max_rtt_ms": 200.0},
		"smtp":     {"starttls": true, "server_name": "mail.example.com"},
		"grpc":     {"service": "billing.v1.Billing", "tls": true},
		"postgres": {"require_tls": true},
		"redis":    {"tls": true},
		"domain":   {"warn_days": 45.0, "rdap_base": "https://rdap.example/domain/"},
	}
	for kind, cfg := range good {
		if err := ValidateConfig(kind, cfg); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
	bad := []struct {
		name string
		kind string
		cfg  map[string]any
	}{
		{"count zero", "icmp", map[string]any{"count": 0.0}},
		{"count eleven", "icmp", map[string]any{"count": 11.0}},
		{"loss over 100", "icmp", map[string]any{"max_loss_percent": 101.0}},
		{"loss fractional", "icmp", map[string]any{"max_loss_percent": 12.5}},
		{"tls and starttls", "smtp", map[string]any{"tls": true, "starttls": true}},
		{"tls as text", "redis", map[string]any{"tls": "yes"}},
		{"warn days zero", "domain", map[string]any{"warn_days": 0.0}},
		{"warn days too long", "domain", map[string]any{"warn_days": 400.0}},
		{"rdap not a URL", "domain", map[string]any{"rdap_base": "file:///etc/passwd"}},
		{"icmp has no keyword", "icmp", map[string]any{"keyword": "x"}},
		{"postgres has no tls key", "postgres", map[string]any{"tls": true}},
	}
	for _, c := range bad {
		if err := ValidateConfig(c.kind, c.cfg); err == nil {
			t.Errorf("%s should be rejected", c.name)
		}
	}
	if MinInterval("domain") != 3600 || MinInterval("http") != 10 {
		t.Error("interval floors")
	}
}

func TestMinProtocolSQLAgreesWithMinProtocol(t *testing.T) {
	// The SQL used by Reconcile is generated from MinProtocol; spell out what it must say so a
	// change to one that is not reflected in the other cannot slip through.
	for _, k := range Kinds {
		want := MinProtocol(k)
		if k == "http" || k == "tcp" || k == "tls" || k == "dns" || k == "external" {
			if want != 0 {
				t.Errorf("%s predates versioning and must be runnable by any accepted agent, got %d", k, want)
			}
			if strings.Contains(minProtocolSQL, "'"+k+"'") {
				t.Errorf("%s should fall through to the default in the SQL", k)
			}
			continue
		}
		wantMinor := 2 // the kinds added with protocol 2
		switch k {
		case "cosmos_validator":
			wantMinor = 11
		case "status_feed":
			wantMinor = 10
		case "langfuse", "helicone", "llm":
			wantMinor = 9
		case "celestia_validator", "celestia_node":
			wantMinor = 8
		case "libp2p":
			wantMinor = 3
		case "journey":
			wantMinor = 4
		case "docker", "udp", "mqtt":
			wantMinor = 7
		}
		if want != wantMinor || !strings.Contains(minProtocolSQL, fmt.Sprintf("WHEN '%s' THEN %d", k, wantMinor)) {
			t.Errorf("%s: MinProtocol=%d, sql=%s", k, want, minProtocolSQL)
		}
	}
	// A host check's target can need a newer agent than the kind does, and the SQL must say the same as Go.
	for target, want := range map[string]int{"cpu": 2, "memory": 2, "disk:/": 2, "load": 4, "load5": 4, "load15": 4, "swap": 5, "inodes:/var": 5} {
		if got := MinProtocolFor("host", target); got != want {
			t.Errorf("MinProtocolFor(host, %q) = %d, want %d", target, got, want)
		}
	}
	if MinProtocolFor("http", "swap") != 0 || MinProtocolFor("libp2p", "x") != 3 {
		t.Error("only host checks depend on the target")
	}
	for _, frag := range []string{"c.target LIKE 'load%' THEN 4", "c.target = 'swap' THEN 5", "c.target LIKE 'inodes:%' THEN 5", "GREATEST("} {
		if !strings.Contains(minProtocolSQL, frag) {
			t.Errorf("sql is missing %q: %s", frag, minProtocolSQL)
		}
	}
	if !strings.HasSuffix(minProtocolSQL, "ELSE 0 END)") {
		t.Errorf("fallback: %s", minProtocolSQL)
	}
}

func TestValidateConfigBodySizeRateAndFirstByte(t *testing.T) {
	bad := []map[string]any{
		{"min_body_bytes": 0.0}, {"min_body_bytes": -1.0}, {"min_body_bytes": 1.5}, {"min_body_bytes": float64(MaxMinBodyBytes + 1)}, {"min_body_bytes": "1000"},
		{"min_kbps": 100.0}, // no size to measure over
		{"min_kbps": 100.0, "min_body_bytes": float64(MinRateBytes - 1)},
		{"min_kbps": 0.0, "min_body_bytes": float64(MinRateBytes)}, {"min_kbps": 1.5, "min_body_bytes": float64(MinRateBytes)}, {"min_kbps": 10_000_001.0, "min_body_bytes": float64(MinRateBytes)},
		{"max_ttfb_ms": 0.0}, {"max_ttfb_ms": 60001.0}, {"max_ttfb_ms": 1.5}, {"max_ttfb_ms": "100"},
	}
	for _, c := range bad {
		if err := ValidateConfig("http", c); err == nil {
			t.Errorf("accepted %v", c)
		}
	}
	good := []map[string]any{
		{"min_body_bytes": 1.0}, {"min_body_bytes": float64(MaxMinBodyBytes)},
		{"min_kbps": 1.0, "min_body_bytes": float64(MinRateBytes)}, {"min_kbps": 10_000_000.0, "min_body_bytes": float64(MinRateBytes)},
		{"max_ttfb_ms": 1.0}, {"max_ttfb_ms": 60000.0},
	}
	for _, c := range good {
		if err := ValidateConfig("http", c); err != nil {
			t.Errorf("rejected %v: %v", c, err)
		}
	}
	// Other kinds do not take them.
	for _, k := range []string{"tcp", "tls", "dns"} {
		if err := ValidateConfig(k, map[string]any{"max_ttfb_ms": 100.0}); err == nil {
			t.Errorf("%s accepted max_ttfb_ms", k)
		}
	}
}

func TestValidateConfigTLSPin(t *testing.T) {
	if err := ValidateConfig("tls", map[string]any{"pin_txt": "pin.example.com", "resolvers": []any{"1.1.1.1"}, "warn_days": 14.0}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []map[string]any{{"pin_txt": 5.0}, {"pin_txt": strings.Repeat("a", 254)}, {"pin_txt": "x", "resolvers": "1.1.1.1"}} {
		if err := ValidateConfig("tls", c); err == nil {
			t.Errorf("accepted %v", c)
		}
	}
	if err := ValidateConfig("http", map[string]any{"pin_txt": "x"}); err == nil {
		t.Error("http accepted pin_txt")
	}
}

func TestValidateConfigLibP2P(t *testing.T) {
	if err := ValidateConfig("libp2p", map[string]any{"min_up": 2.0, "min_peers": 3.0, "resolvers": []any{"1.1.1.1"}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []map[string]any{{"min_up": 0.0}, {"min_up": 51.0}, {"min_up": 1.5}, {"min_peers": 0.0}, {"min_peers": 51.0}, {"min_peers": "3"}, {"keyword": "x"}} {
		if err := ValidateConfig("libp2p", c); err == nil {
			t.Errorf("accepted %v", c)
		}
	}
	if MinProtocol("libp2p") <= MinProtocol("host") {
		t.Error("an agent that predates libp2p checks would be handed one")
	}
	found := false
	for _, k := range Kinds {
		found = found || k == "libp2p"
	}
	if !found {
		t.Error("libp2p is not listed as a kind")
	}
}

func TestValidatorObservationError(t *testing.T) {
	if !observationError("celestia_validator", "{}", "Celestia reference: RPC HTTP 502") ||
		!observationError("cosmos_validator", `{"observation_error":true}`, "") ||
		observationError("celestia_validator", "{}", "Celestia validator missed 5 consecutive commits") ||
		observationError("http", `{"observation_error":true}`, "") {
		t.Fatal("incorrect observation classification")
	}
}

func TestValidatorLocations(t *testing.T) {
	e := setup(t)
	london, nyc, tokyo := e.enrol(`{}`), e.enrol(`{}`), e.enrol(`{}`)
	c := e.check("validator", `{}`, 1, 1)
	e.tenant(func(tx tenancy.TenantTx) {
		if _, err := tx.Exec(context.Background(), "UPDATE check_def SET kind='celestia_validator' WHERE id=$1", c); err != nil {
			t.Fatal(err)
		}
	})
	e.failNow(london, c, true, 1)
	e.failNow(nyc, c, true, 1)
	r := res(c, time.Now(), false)
	r.Error = "Celestia reference: RPC HTTP 502"
	st := e.ingest(tokyo, 0, Batch{Seq: 1, Results: []Result{r}})
	if len(st.Evaluate) != 0 || e.evaluate(c) != "up" || e.rz.n() != 0 {
		t.Fatal("reference error counted as a failure")
	}
}
