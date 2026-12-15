package incident

import (
	"context"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/schedule"
	"github.com/openduty/openduty/internal/tenancy"
)

// An override in force when a schedule step runs decides who is paged, not the rotation underneath it.
func TestScheduleStepPagesTheOverrideNotTheRotation(t *testing.T) {
	e := setup(t, 0)
	ctx := context.Background()
	e.in(func(tx tenancy.TenantTx) error {
		now := time.Now()
		if _, err := tx.Exec(ctx, `INSERT INTO override (org_id, schedule_id, user_id, starts_at_utc, ends_at_utc) VALUES ($1,$2,$3,$4,$5)`,
			e.org, e.sched, e.users["C"], now.Add(-time.Hour), now.Add(time.Hour)); err != nil {
			return err
		}
		return schedule.Regenerate(ctx, tx, e.sched, now)
	})
	r := e.trigger(AlertIn{Action: "trigger", DedupKey: "ovr", Summary: "override pages"})
	e.run()
	e.fastForward()
	e.run() // step 1 is the schedule
	got := e.notified(r.IncidentID)
	for _, n := range got {
		if n == "1:B:pending" {
			t.Fatalf("the rotation's person was paged although an override covers now: %v", got)
		}
	}
	eq(t, got, []string{"0:A:pending", "1:C:pending"})
}

// A schedule nobody covers is skipped without stalling: the next step still runs.
func TestEmptyScheduleDoesNotStallEscalation(t *testing.T) {
	e := setup(t, 0)
	ctx := context.Background()
	e.in(func(tx tenancy.TenantTx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM schedule_layer WHERE schedule_id = $1::uuid`, e.sched); err != nil {
			return err
		}
		return schedule.Regenerate(ctx, tx, e.sched, time.Now())
	})
	r := e.trigger(AlertIn{Action: "trigger", DedupKey: "empty", Summary: "nobody on call"})
	e.run()
	e.fastForward()
	e.run() // step 1: the empty schedule
	e.fastForward()
	e.run() // step 2: C
	got := e.notified(r.IncidentID)
	eq(t, got, []string{"0:A:pending", "2:C:pending"})
}

// A person's own rule can delay the message; the delay counts from the page, and nothing goes out early.
func TestNotificationRuleDelayIsHonoured(t *testing.T) {
	e := setup(t, 0)
	ctx := context.Background()
	if err := e.store.InUser(ctx, e.users["A"], func(tx tenancy.UserTx) error {
		_, err := tx.Exec(ctx, `UPDATE notification_rule SET delay_seconds = 300 WHERE user_id = $1`, e.users["A"])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := e.trigger(AlertIn{Action: "trigger", DedupKey: "delay", Summary: "delayed rule"})
	e.run()
	var wait float64
	e.in(func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT extract(epoch FROM send_after - now()) FROM notification WHERE incident_id = $1::uuid AND user_id = $2::uuid`, r.IncidentID, e.users["A"]).Scan(&wait)
	})
	if wait < 240 || wait > 305 {
		t.Fatalf("A's message is due in %.0fs, want about 300", wait)
	}
}
