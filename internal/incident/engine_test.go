package incident

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/alertrule"
	"github.com/openduty/openduty/internal/db"
	"github.com/openduty/openduty/internal/schedule"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

type env struct {
	t      *testing.T
	store  *tenancy.Store
	claim  *pgxpool.Pool
	eng    *Engine
	org    string
	users  map[string]string // A, B, C
	policy string
	svc    string
	fbSvc  string
	sched  string
}

func uniq(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

func setup(t *testing.T, repeat int) *env {
	t.Helper()
	ownerURL, appURL, claimURL := os.Getenv("OPENDUTY_TEST_OWNER_URL"), os.Getenv("OPENDUTY_TEST_APP_URL"), os.Getenv("OPENDUTY_TEST_CLAIM_URL")
	if ownerURL == "" || appURL == "" || claimURL == "" {
		t.Skip("integration env not set")
	}
	ctx := context.Background()
	oc, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer oc.Close(ctx)
	if _, err := db.Migrate(ctx, oc); err != nil {
		t.Fatal(err)
	}
	mk := func(url string) *pgxpool.Pool {
		p, err := pgxpool.New(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	e := &env{t: t, store: tenancy.NewStore(mk(appURL)), claim: mk(claimURL), eng: &Engine{}, users: map[string]string{}}
	must := func(id string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	e.org = must(e.store.CreateOrg(ctx, "Inc", uniq("inc")))
	for _, n := range []string{"A", "B", "C"} {
		u := must(e.store.CreateUser(ctx, uniq("u"+n)+"@x.test", "User "+n, "UTC"))
		e.users[n] = u
		if err := e.store.BootstrapOrgOwner(ctx, e.org, u); err != nil && n == "A" {
			t.Fatal(err)
		} else if n != "A" {
			e.in(func(tx tenancy.TenantTx) error {
				_, err := tx.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1,$2,'responder')`, u, e.org)
				return err
			})
		}
		err := e.store.InUser(ctx, u, func(tx tenancy.UserTx) error {
			var cm string
			if err := tx.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address) VALUES ($1,'sms','+1555'||$2) RETURNING id::text`, u, n).Scan(&cm); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO notification_rule (user_id, org_id, delay_seconds, contact_method_id, urgency) VALUES ($1,NULL,0,$2,'high')`, u, cm)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	e.in(func(tx tenancy.TenantTx) error {
		now := time.Now()
		// B is always on call.
		if err := tx.QueryRow(ctx, `INSERT INTO schedule (org_id, name) VALUES ($1,'p') RETURNING id::text`, e.org).Scan(&e.sched); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schedule_layer (org_id, schedule_id, layer_index, rotation_kind, shift_length_seconds, handoff_at_utc, users_json)
			VALUES ($1,$2,0,'custom',86400,$3,$4::jsonb)`, e.org, e.sched, now.Add(-time.Hour), fmt.Sprintf(`["%s"]`, e.users["B"])); err != nil {
			return err
		}
		if err := schedule.Regenerate(ctx, tx, e.sched, now); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO escalation_policy (org_id, name, repeat_count) VALUES ($1,'main',$2) RETURNING id::text`, e.org, repeat).Scan(&e.policy); err != nil {
			return err
		}
		steps := []struct {
			idx, delay int
			kind, id   string
		}{{0, 0, "user", e.users["A"]}, {1, 60, "schedule", e.sched}, {2, 120, "user", e.users["C"]}}
		for _, s := range steps {
			if _, err := tx.Exec(ctx, `INSERT INTO escalation_step (org_id, policy_id, step_index, delay_seconds, target_kind, target_id)
				VALUES ($1,$2,$3,$4,$5,$6)`, e.org, e.policy, s.idx, s.delay, s.kind, s.id); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO service (org_id, name, slug, escalation_policy_id) VALUES ($1,'web','web',$2) RETURNING id::text`, e.org, e.policy).Scan(&e.svc); err != nil {
			return err
		}
		var fbPolicy string
		if err := tx.QueryRow(ctx, `INSERT INTO escalation_policy (org_id, name) VALUES ($1,'fallback') RETURNING id::text`, e.org).Scan(&fbPolicy); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO escalation_step (org_id, policy_id, step_index, delay_seconds, target_kind, target_id) VALUES ($1,$2,0,0,'user',$3)`, e.org, fbPolicy, e.users["A"]); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO service (org_id, name, slug, escalation_policy_id) VALUES ($1,'fallback','fallback',$2) RETURNING id::text`, e.org, fbPolicy).Scan(&e.fbSvc); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE org SET fallback_service_id = $2 WHERE id = $1`, e.org, e.fbSvc)
		return err
	})
	return e
}

func (e *env) in(fn func(tx tenancy.TenantTx) error) {
	e.t.Helper()
	if err := e.store.InTenant(context.Background(), e.org, "", fn); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) trigger(a AlertIn) (r Result) {
	e.t.Helper()
	e.in(func(tx tenancy.TenantTx) (err error) {
		r, err = e.eng.Ingest(context.Background(), tx, e.svc, a)
		return
	})
	return
}

// run processes every due timer (and anything they make due) once.
func (e *env) run() {
	e.t.Helper()
	w := &timerq.Worker{ID: "t", Store: e.store, ClaimPool: e.claim, Handlers: e.eng.Handlers()}
	for i := 0; i < 5; i++ {
		n, err := w.RunOnce(context.Background())
		if err != nil {
			e.t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
}

// fastForward makes this org's pending timers due now.
func (e *env) fastForward() {
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(context.Background(), `UPDATE timer SET due_at = now() - interval '1 second', claimed_until = NULL WHERE kind IN ('escalate','ack_expire')`)
		return err
	})
}

func (e *env) notified(incident string) (out []string) {
	e.in(func(tx tenancy.TenantTx) error {
		rows, err := tx.Query(context.Background(), `SELECT step_index, user_id::text, state FROM notification WHERE incident_id = $1::uuid ORDER BY created_at, step_index`, incident)
		if err != nil {
			return err
		}
		defer rows.Close()
		names := map[string]string{}
		for k, v := range e.users {
			names[v] = k
		}
		for rows.Next() {
			var idx int
			var u, st string
			if err := rows.Scan(&idx, &u, &st); err != nil {
				return err
			}
			out = append(out, fmt.Sprintf("%d:%s:%s", idx, names[u], st))
		}
		return rows.Err()
	})
	return
}

func (e *env) events(incident string) (kinds []string) {
	e.in(func(tx tenancy.TenantTx) error {
		rows, err := tx.Query(context.Background(), `SELECT kind FROM incident_event WHERE incident_id = $1::uuid ORDER BY ts, id`, incident)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			rows.Scan(&k)
			kinds = append(kinds, k)
		}
		return rows.Err()
	})
	return
}

func (e *env) state(incident string) (s string) {
	e.in(func(tx tenancy.TenantTx) error {
		return tx.QueryRow(context.Background(), `SELECT state FROM incident WHERE id = $1::uuid`, incident).Scan(&s)
	})
	return
}

func eq(t *testing.T, got, want []string) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestFingerprintIsDelimiterSafe(t *testing.T) {
	if string(Fingerprint("a", "bc", "d")) == string(Fingerprint("ab", "c", "d")) {
		t.Fatal("collision between (a,bc) and (ab,c)")
	}
	if string(Fingerprint("s", "src", "k")) != string(Fingerprint("s", "src", "k")) {
		t.Fatal("not deterministic")
	}
	if string(Fingerprint("s1", "src", "k")) == string(Fingerprint("s2", "src", "k")) {
		t.Fatal("service not part of fingerprint")
	}
}

func TestTriggerDedupAndGeneratedKey(t *testing.T) {
	e := setup(t, 0)
	r := e.trigger(AlertIn{Action: "trigger", Source: "api", Summary: "db down"}) // no dedup key
	if r.Status != "triggered" || r.DedupKey == "" || r.IncidentID == "" {
		t.Fatalf("first trigger: %+v", r)
	}
	r2 := e.trigger(AlertIn{Action: "trigger", Source: "api", DedupKey: r.DedupKey, Summary: "db still down"})
	if r2.Status != "deduped" || r2.IncidentID != r.IncidentID {
		t.Fatalf("second trigger: %+v", r2)
	}
	e.in(func(tx tenancy.TenantTx) error {
		var inc, alerts, timers int
		tx.QueryRow(context.Background(), `SELECT count(*) FROM incident`).Scan(&inc)
		tx.QueryRow(context.Background(), `SELECT count(*) FROM alert WHERE incident_id = $1::uuid`, r.IncidentID).Scan(&alerts)
		tx.QueryRow(context.Background(), `SELECT count(*) FROM timer WHERE subject_id = $1::uuid`, r.IncidentID).Scan(&timers)
		if inc != 1 || alerts != 2 || timers != 1 {
			t.Errorf("incidents=%d alerts=%d timers=%d (want 1,2,1: a dup must not re-page)", inc, alerts, timers)
		}
		return nil
	})
	// ack/resolve require an explicit key.
	e.in(func(tx tenancy.TenantTx) error {
		if _, err := e.eng.Ingest(context.Background(), tx, e.svc, AlertIn{Action: "resolve", Source: "api"}); err == nil {
			t.Error("resolve without dedup_key accepted")
		}
		return nil
	})
}

func TestGroupWindowBoundary(t *testing.T) {
	rule := &alertrule.Rule{ID: "rule", GroupBy: []string{"$.cluster"}, GroupWindowSeconds: 300}
	view := alertrule.Alert{}
	boundary := time.Unix(600, 0).UTC()
	before, _ := groupFingerprint("svc", rule, view, boundary.Add(-time.Nanosecond))
	at, start := groupFingerprint("svc", rule, view, boundary)
	after, _ := groupFingerprint("svc", rule, view, boundary.Add(299*time.Second))
	if !start.Equal(boundary) || bytes.Equal(before, at) || !bytes.Equal(at, after) {
		t.Fatal("expected half-open windows")
	}
	rule.GroupWindowSeconds = 0
	legacy, _ := groupFingerprint("svc", rule, view, boundary)
	if !bytes.Equal(legacy, Fingerprint("svc", "group:rule", rule.GroupKey(view))) {
		t.Fatal("legacy fingerprint changed")
	}
}

func TestConcurrentTriggersMakeOneIncident(t *testing.T) {
	testConcurrentTriggers(t, setup(t, 0), false)
}

func TestConcurrentWindowedTriggers(t *testing.T) {
	e := setup(t, 0)
	ctx := context.Background()
	var prior Result
	e.in(func(tx tenancy.TenantTx) error {
		rule := alertrule.Rule{GroupBy: []string{"$.cluster"}, GroupWindowSeconds: 604800}
		err := tx.QueryRow(ctx, `INSERT INTO alert_rule(org_id,service_id,name,action,group_by_json,group_window_seconds)
			VALUES ($1,$2,'cluster','apply','["$.cluster"]',$3) RETURNING id::text`, e.org, e.svc, rule.GroupWindowSeconds).Scan(&rule.ID)
		if err != nil {
			return err
		}
		fp, _ := groupFingerprint(e.svc, &rule, alertrule.Alert{}, time.Unix(946684800, 0))
		prior, err = e.eng.ingest(ctx, tx, e.svc, AlertIn{Action: "trigger", DedupKey: "0", Summary: "old"}, true, fp)
		return err
	})
	if r := e.trigger(AlertIn{Action: "resolve", DedupKey: "0"}); r.Status != "ignored" || r.IncidentID != "" {
		t.Fatalf("clear reached expired window: %+v", r)
	}
	current := testConcurrentTriggers(t, e, true)
	if current == prior.IncidentID || e.state(prior.IncidentID) != "triggered" {
		t.Fatal("expected separate open windows")
	}
	e.in(func(tx tenancy.TenantTx) error { return e.eng.Resolve(ctx, tx, current, "", "test", "") })
	if r := e.trigger(AlertIn{Action: "trigger", DedupKey: "0", Summary: "again"}); r.Status != "triggered" || r.IncidentID == current {
		t.Fatalf("after manual resolution: %+v", r)
	}
}

func testConcurrentTriggers(t *testing.T, e *env, windowed bool) string {
	var wg sync.WaitGroup
	ids := make([]string, 8)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := e.store.InTenant(context.Background(), e.org, "", func(tx tenancy.TenantTx) error {
				a := AlertIn{Action: "trigger", Source: "api", DedupKey: "same", Summary: "x"}
				if windowed {
					a.DedupKey = fmt.Sprint(i)
					if i%2 == 0 {
						a.Payload = json.RawMessage(`{"timestamp":"2000-01-01T00:00:00Z"}`)
					}
				}
				r, err := e.eng.Ingest(context.Background(), tx, e.svc, a)
				ids[i] = r.IncidentID
				return err
			})
			if err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("concurrent triggers produced different incidents: %v", ids)
		}
	}
	return ids[0]
}

func TestResolveHonoursAutoResolve(t *testing.T) {
	e := setup(t, 0)
	r := e.trigger(AlertIn{Action: "trigger", DedupKey: "k1", Summary: "x"})
	if r2 := e.trigger(AlertIn{Action: "resolve", DedupKey: "k1"}); r2.Status != "resolved" || e.state(r.IncidentID) != "resolved" {
		t.Fatalf("auto resolve: %+v state=%s", r2, e.state(r.IncidentID))
	}
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(context.Background(), `UPDATE service SET auto_resolve = false WHERE id = $1`, e.svc)
		return err
	})
	r3 := e.trigger(AlertIn{Action: "trigger", DedupKey: "k2", Summary: "y"})
	if r4 := e.trigger(AlertIn{Action: "resolve", DedupKey: "k2"}); r4.Status != "ignored" || e.state(r3.IncidentID) != "triggered" {
		t.Fatalf("auto_resolve off should not resolve: %+v state=%s", r4, e.state(r3.IncidentID))
	}
	if r5 := e.trigger(AlertIn{Action: "resolve", DedupKey: "never-opened"}); r5.Status != "ignored" {
		t.Fatalf("resolve of unknown key: %+v", r5)
	}
}

func TestEscalationWalksStepsThenRaisesFallback(t *testing.T) {
	e := setup(t, 0)
	r := e.trigger(AlertIn{Action: "trigger", DedupKey: "esc", Summary: "api 500s"})
	e.run() // step 0 is due immediately: user A
	eq(t, e.notified(r.IncidentID), []string{"0:A:pending"})
	e.fastForward()
	e.run() // step 1: the schedule's on-call, B
	eq(t, e.notified(r.IncidentID), []string{"0:A:pending", "1:B:pending"})
	e.fastForward()
	e.run() // step 2: C
	eq(t, e.notified(r.IncidentID), []string{"0:A:pending", "1:B:pending", "2:C:pending"})
	// Nobody acknowledged: after the last response window, raise on the fallback service.
	e.fastForward()
	e.run()
	var fbIncidents int
	e.in(func(tx tenancy.TenantTx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM incident WHERE service_id = $1::uuid`, e.fbSvc).Scan(&fbIncidents)
	})
	if fbIncidents != 1 {
		t.Fatalf("fallback incidents: %d", fbIncidents)
	}
	if k := e.events(r.IncidentID); k[len(k)-1] != "escalation_exhausted" {
		t.Fatalf("timeline: %v", k)
	}
	// Re-running does not page twice (timers are gone, keys are unique).
	e.fastForward()
	e.run()
	eq(t, e.notified(r.IncidentID), []string{"0:A:pending", "1:B:pending", "2:C:pending"})
}

func TestAckCancelsPendingAndStopsEscalation(t *testing.T) {
	e := setup(t, 0)
	r := e.trigger(AlertIn{Action: "trigger", DedupKey: "ack", Summary: "x"})
	e.run()
	e.in(func(tx tenancy.TenantTx) error {
		return e.eng.Ack(context.Background(), tx, r.IncidentID, e.users["A"], "user:A")
	})
	eq(t, e.notified(r.IncidentID), []string{"0:A:cancelled"})
	e.fastForward()
	e.run() // the escalate timer fires but the incident is acknowledged: no new pages
	eq(t, e.notified(r.IncidentID), []string{"0:A:cancelled"})
	if e.state(r.IncidentID) != "acknowledged" {
		t.Fatalf("state %s", e.state(r.IncidentID))
	}
}

func TestAckTTLRetriggersAndSnoozeDefersIt(t *testing.T) {
	e := setup(t, 0)
	r := e.trigger(AlertIn{Action: "trigger", DedupKey: "ttl", Summary: "x"})
	e.run()
	e.in(func(tx tenancy.TenantTx) error {
		return e.eng.Ack(context.Background(), tx, r.IncidentID, e.users["A"], "user:A")
	})
	// Snooze for 2h: the original 30m TTL timer must not re-trigger it.
	e.in(func(tx tenancy.TenantTx) error {
		return e.eng.Snooze(context.Background(), tx, r.IncidentID, e.users["A"], "user:A", 2*time.Hour)
	})
	// Fire only the original 30-minute timer early; it must be a no-op.
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(context.Background(), `UPDATE timer SET due_at = now() - interval '1s'
			WHERE id = (SELECT id FROM timer WHERE kind = 'ack_expire' ORDER BY due_at LIMIT 1)`)
		return err
	})
	e.run()
	if e.state(r.IncidentID) != "acknowledged" {
		t.Fatalf("snoozed incident re-triggered early: %s", e.state(r.IncidentID))
	}
	// Now let the ack genuinely expire.
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(context.Background(), `UPDATE incident SET ack_expires_at = now() - interval '1s' WHERE id = $1::uuid`, r.IncidentID)
		return err
	})
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(context.Background(), `UPDATE timer SET due_at = now() - interval '1s' WHERE kind = 'ack_expire'`)
		return err
	})
	e.run()
	if e.state(r.IncidentID) != "triggered" {
		t.Fatalf("ack TTL did not re-trigger: %s", e.state(r.IncidentID))
	}
	e.run() // the re-escalation (new round) pages step 0 again
	var pending int
	e.in(func(tx tenancy.TenantTx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM notification WHERE incident_id=$1::uuid AND state='pending' AND step_index=0`, r.IncidentID).Scan(&pending)
	})
	if pending != 1 {
		t.Fatalf("re-page after ack expiry: %d pending step-0 notifications", pending)
	}
}

func TestResolveCancelsNotificationsAndTimers(t *testing.T) {
	e := setup(t, 0)
	r := e.trigger(AlertIn{Action: "trigger", DedupKey: "res", Summary: "x"})
	e.run()
	e.in(func(tx tenancy.TenantTx) error {
		return e.eng.Resolve(context.Background(), tx, r.IncidentID, e.users["A"], "user:A", "restarted the pod")
	})
	eq(t, e.notified(r.IncidentID), []string{"0:A:cancelled"})
	e.in(func(tx tenancy.TenantTx) error {
		var n int
		tx.QueryRow(context.Background(), `SELECT count(*) FROM timer WHERE subject_id = $1::uuid`, r.IncidentID).Scan(&n)
		if n != 0 {
			t.Errorf("%d timers left after resolve", n)
		}
		var note string
		tx.QueryRow(context.Background(), `SELECT resolution_note FROM incident WHERE id = $1::uuid`, r.IncidentID).Scan(&note)
		if note != "restarted the pod" {
			t.Errorf("note %q", note)
		}
		return nil
	})
	// Acking a resolved incident is rejected.
	e.in(func(tx tenancy.TenantTx) error {
		if err := e.eng.Ack(context.Background(), tx, r.IncidentID, "", "x"); err == nil {
			t.Error("ack of resolved incident accepted")
		}
		return nil
	})
}

func TestLivePolicyEditNeverStrandsIncident(t *testing.T) {
	e := setup(t, 0)
	r := e.trigger(AlertIn{Action: "trigger", DedupKey: "edit", Summary: "x"})
	e.run() // step 0 done; step 1 timer scheduled
	// Operator deletes step 1 while the incident is in flight.
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(context.Background(), `DELETE FROM escalation_step WHERE policy_id = $1::uuid AND step_index = 1`, e.policy)
		return err
	})
	e.fastForward()
	e.run() // the timer pointed at step 1; it must land on the next existing step (2 -> C)
	eq(t, e.notified(r.IncidentID), []string{"0:A:pending", "2:C:pending"})
}

func TestPolicyRepeatRestartsWithFreshKeys(t *testing.T) {
	e := setup(t, 1)
	r := e.trigger(AlertIn{Action: "trigger", DedupKey: "rep", Summary: "x"})
	for i := 0; i < 3; i++ { // steps 0,1,2
		e.run()
		e.fastForward()
	}
	e.run() // repeat timer fires: round 1 starts at step 0
	e.fastForward()
	e.run()
	got := e.notified(r.IncidentID)
	var step0 int
	for _, g := range got {
		if g == "0:A:pending" {
			step0++
		}
	}
	if step0 != 2 {
		t.Fatalf("policy repeat should page step 0 again with a new key: %v", got)
	}
}

func TestFlappingFingerprintIsSuppressedWithSingleFlapIncident(t *testing.T) {
	e := setup(t, 0)
	e.eng.FlapMax = 3
	var last Result
	for i := 0; i < 5; i++ {
		last = e.trigger(AlertIn{Action: "trigger", DedupKey: "flappy", Summary: "blip"})
		e.trigger(AlertIn{Action: "resolve", DedupKey: "flappy"})
	}
	if last.Status != "suppressed" {
		t.Fatalf("5th open should be suppressed, got %s", last.Status)
	}
	e.in(func(tx tenancy.TenantTx) error {
		var flaps, normal int
		tx.QueryRow(context.Background(), `SELECT count(*) FROM incident WHERE source = 'openduty-flap'`).Scan(&flaps)
		tx.QueryRow(context.Background(), `SELECT count(*) FROM incident WHERE source = 'api' AND state IN ('triggered','acknowledged')`).Scan(&normal)
		if flaps != 1 {
			t.Errorf("flap incidents: %d (want exactly one)", flaps)
		}
		if normal != 0 {
			t.Errorf("%d normal incidents left open", normal)
		}
		return nil
	})
}
