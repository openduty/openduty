package watchdog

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
	"github.com/openduty/openduty/internal/db"
	"github.com/openduty/openduty/internal/notify"
	"github.com/openduty/openduty/internal/selfmon"
	"github.com/openduty/openduty/internal/tenancy"
)

type rec struct {
	mu   sync.Mutex
	sent []notify.Delivery
}

func (r *rec) Kind() string { return "sms" }
func (r *rec) Send(_ context.Context, d notify.Delivery) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, d)
	return "ok", nil
}
func (r *rec) count() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.sent) }

type fix struct {
	owner *pgx.Conn
	pool  *pgxpool.Pool
	wd    *Watchdog
	rec   *rec
	org   string
	now   time.Time
}

func setup(t *testing.T) *fix {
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
	for _, q := range []string{`DELETE FROM timer`, `DELETE FROM notification`} {
		if _, err := oc.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	pool, err := pgxpool.New(ctx, au)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := tenancy.NewStore(pool)
	slug := fmt.Sprintf("wd-%d", time.Now().UnixNano())
	org, err := st.CreateOrg(ctx, "WD", slug)
	if err != nil {
		t.Fatal(err)
	}
	user, err := st.Register(ctx, org, slug+"@x.test", "Oncall", "correct-horse-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.InUser(ctx, user, func(tx tenancy.UserTx) error {
		var cm string
		if err := tx.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address) VALUES ($1,'sms','+15557777') RETURNING id::text`, user).Scan(&cm); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO notification_rule (user_id, org_id, delay_seconds, contact_method_id) VALUES ($1,NULL,0,$2)`, user, cm)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Fallback service whose first step is the user.
	if err := st.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		var pol, svc string
		if err := tx.QueryRow(ctx, `INSERT INTO escalation_policy (org_id, name, repeat_count) VALUES ($1::uuid,'fb',0) RETURNING id::text`, org).Scan(&pol); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO escalation_step (org_id, policy_id, step_index, delay_seconds, target_kind, target_id) VALUES ($1::uuid,$2::uuid,0,0,'user',$3::uuid)`, org, pol, user); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO service (org_id, name, slug, escalation_policy_id) VALUES ($1::uuid,'fb','fb',$2::uuid) RETURNING id::text`, org, pol).Scan(&svc); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE org SET fallback_service_id = $2::uuid WHERE id = $1::uuid`, org, svc)
		return err
	}); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	r := &rec{}
	f := &fix{owner: oc, pool: pool, rec: r, org: org, now: time.Now()}
	f.wd = &Watchdog{Pool: pool, Store: st, OrgID: org, Notifiers: map[string]notify.Notifier{"sms": r},
		Thresholds: selfmon.Thresholds{StallAfter: 30 * time.Second}, Renotify: 15 * time.Minute, Now: func() time.Time { return f.now }}
	return f
}

// stall plants a due timer that nobody claims.
func (f *fix) stall(t *testing.T, age time.Duration) {
	t.Helper()
	_, err := f.owner.Exec(context.Background(), `INSERT INTO timer (org_id, kind, due_at, dedupe_key) VALUES ($1::uuid,'noop', now() - make_interval(secs => $2), 'stall')`,
		f.org, age.Seconds())
	if err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotResolvesFallbackOnCallAddress(t *testing.T) {
	f := setup(t)
	if err := f.wd.RefreshSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := f.wd.Snapshot()
	if len(s.Targets) != 1 || s.Targets[0].Address != "+15557777" || s.Targets[0].Kind != "sms" {
		t.Fatalf("%+v", s)
	}
}

func TestHealthyPipelineStaysSilent(t *testing.T) {
	f := setup(t)
	if p := f.wd.Check(context.Background()); len(p) != 0 {
		t.Fatalf("problems: %v", p)
	}
	if f.rec.count() != 0 {
		t.Fatal("alarmed on a healthy pipeline")
	}
}

func TestStalledQueueAlarmsDirectlyOnceThenRenotifiesAndRecovers(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.wd.Check(ctx) // healthy: takes the snapshot
	f.stall(t, 5*time.Minute)

	if p := f.wd.Check(ctx); len(p) == 0 || !strings.Contains(p[0], "stalled") {
		t.Fatalf("problems: %v", p)
	}
	if f.rec.count() != 1 {
		t.Fatalf("alarms: %d", f.rec.count())
	}
	d := f.rec.sent[0]
	if d.Address != "+15557777" || !strings.Contains(d.Message.Title, "cannot page") {
		t.Fatalf("%+v", d)
	}
	// Still stalled a minute later: no repeat storm.
	f.now = f.now.Add(time.Minute)
	f.wd.Check(ctx)
	if f.rec.count() != 1 {
		t.Fatalf("repeated within the renotify window: %d", f.rec.count())
	}
	// After the renotify window it reminds.
	f.now = f.now.Add(15 * time.Minute)
	f.wd.Check(ctx)
	if f.rec.count() != 2 {
		t.Fatalf("no reminder: %d", f.rec.count())
	}
	// Recovery is announced once.
	if _, err := f.owner.Exec(ctx, `DELETE FROM timer WHERE dedupe_key = 'stall'`); err != nil {
		t.Fatal(err)
	}
	f.wd.Check(ctx)
	if f.rec.count() != 3 || !strings.Contains(f.rec.sent[2].Message.Title, "recovered") {
		t.Fatalf("recovery: %d %+v", f.rec.count(), f.rec.sent)
	}
	f.wd.Check(ctx)
	if f.rec.count() != 3 {
		t.Fatal("recovery announced twice")
	}
}

func TestDatabaseDownStillAlarmsFromSnapshot(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.wd.Check(ctx)
	f.pool.Close() // the database becomes unreachable from the watchdog's view
	p := f.wd.Check(ctx)
	if len(p) == 0 || !strings.Contains(p[0], "database unreachable") {
		t.Fatalf("problems: %v", p)
	}
	if f.rec.count() != 1 || f.rec.sent[0].Address != "+15557777" {
		t.Fatalf("snapshot not used while DB down: %+v", f.rec.sent)
	}
}

func TestMetricsExposition(t *testing.T) {
	f := setup(t)
	g, err := selfmon.Collect(context.Background(), f.pool)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	selfmon.WriteMetrics(&b, g)
	for _, want := range []string{"openduty_timer_queue_depth ", "openduty_notification_oldest_due_age_seconds ", "# TYPE openduty_timer_stuck gauge", "openduty_schedule_min_horizon_seconds "} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in\n%s", want, b.String())
		}
	}
}

func TestThresholdsFlagShortHorizonAndStuckTimers(t *testing.T) {
	th := selfmon.Thresholds{StallAfter: time.Minute}
	g := selfmon.Gauges{MinHorizonSecs: 3 * 86400}
	g.Timers.Stuck = 2
	p := th.Problems(g)
	if len(p) != 2 {
		t.Fatalf("%v", p)
	}
	if got := th.Problems(selfmon.Gauges{MinHorizonSecs: -1}); len(got) != 0 {
		t.Fatalf("no schedules is not a problem: %v", got)
	}
}

func TestFallbackSkipsAutomationAndIndexGaps(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	if _, err := f.owner.Exec(ctx, "UPDATE escalation_step SET step_index=4 WHERE org_id=$1", f.org); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(ctx, "INSERT INTO escalation_step(org_id,policy_id,step_index,delay_seconds,target_kind,target_id) SELECT org_id,policy_id,0,0,'agent',gen_random_uuid() FROM escalation_step WHERE org_id=$1", f.org); err != nil {
		t.Fatal(err)
	}
	if err := f.wd.RefreshSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.wd.Snapshot().Targets) != 1 {
		t.Fatal("missing human fallback")
	}
}

func TestSealedSnapshotSurvivesRestart(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	path := t.TempDir() + "/snapshot"
	key := []byte(strings.Repeat("x", 32))
	f.wd.SnapshotPath = path
	f.wd.SnapshotKey = key
	if err := f.wd.RefreshSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(b), "+15557777") {
		t.Fatal("missing or plaintext snapshot", err)
	}
	f.pool.Close()
	fresh := &Watchdog{OrgID: f.org, Pool: f.pool, SnapshotPath: path, SnapshotKey: key, Notifiers: f.wd.Notifiers, Now: f.wd.Now}
	if err := fresh.Restore(); err != nil {
		t.Fatal(err)
	}
	fresh.Check(ctx)
	if f.rec.count() != 1 {
		t.Fatal("did not alarm on cold restart")
	}
	fresh.OrgID = "other"
	if fresh.Restore() == nil {
		t.Fatal("wrong organization")
	}
	fresh.OrgID = f.org
	fresh.SnapshotKey = []byte(strings.Repeat("z", 32))
	if fresh.Restore() == nil {
		t.Fatal("wrong key")
	}
	fresh.SnapshotKey = key
	f.now = f.now.Add(2 * time.Hour)
	if fresh.Restore() == nil {
		t.Fatal("expired snapshot")
	}
	fresh.Check(ctx)
	if f.rec.count() != 1 {
		t.Fatal("stale send")
	}
	f.now = f.now.Add(-2 * time.Hour)
	if err := os.WriteFile(path, b[:10], 0600); err != nil {
		t.Fatal(err)
	}
	if fresh.Restore() == nil {
		t.Fatal("accepted corrupt snapshot")
	}
}

func TestFallbackUsesAdditionalTargetWhenScheduleIsUncovered(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	if _, err := f.owner.Exec(ctx, `UPDATE escalation_step SET additional_targets=jsonb_build_array(jsonb_build_object('target_kind',target_kind,'target_id',target_id)),target_kind='schedule',target_id=gen_random_uuid() WHERE org_id=$1`, f.org); err != nil {
		t.Fatal(err)
	}
	if err := f.wd.RefreshSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.wd.Snapshot().Targets) != 1 {
		t.Fatal("missed second target")
	}
}

func TestFallbackIgnoresChannelAndKeepsHuman(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	if _, err := f.owner.Exec(ctx, `UPDATE escalation_step SET additional_targets=jsonb_build_array(jsonb_build_object('target_kind',target_kind,'target_id',target_id)),target_kind='channel',target_id=gen_random_uuid() WHERE org_id=$1`, f.org); err != nil {
		t.Fatal(err)
	}
	if err := f.wd.RefreshSnapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.wd.Snapshot().Targets) != 1 {
		t.Fatal("missing human fallback")
	}
}
