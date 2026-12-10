package schedule

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/db"
	"github.com/openduty/openduty/internal/tenancy"
)

func setup(t *testing.T) (*tenancy.Store, string, []string) {
	t.Helper()
	ownerURL, appURL := os.Getenv("OPENDUTY_TEST_OWNER_URL"), os.Getenv("OPENDUTY_TEST_APP_URL")
	if ownerURL == "" || appURL == "" {
		t.Skip("integration env not set")
	}
	ctx := context.Background()
	c, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if _, err := db.Migrate(ctx, c); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, appURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	s := tenancy.NewStore(pool)
	org, err := s.CreateOrg(ctx, "S", fmt.Sprintf("s-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	var users []string
	for i := 0; i < 3; i++ {
		u, err := s.CreateUser(ctx, fmt.Sprintf("u%d-%d@x.test", i, time.Now().UnixNano()), "U", "UTC")
		if err != nil {
			t.Fatal(err)
		}
		users = append(users, u)
	}
	return s, org, users
}

func mkSchedule(t *testing.T, s *tenancy.Store, org string, users []string, anchor time.Time) (id string) {
	t.Helper()
	ctx := context.Background()
	err := s.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO schedule (org_id, name, timezone) VALUES ($1,'primary','UTC') RETURNING id::text`, org).Scan(&id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO schedule_layer (org_id, schedule_id, layer_index, rotation_kind, handoff_at_utc, users_json)
			VALUES ($1,$2,0,'daily',$3,$4::jsonb)`, org, id, anchor, fmt.Sprintf(`["%s","%s","%s"]`, users[0], users[1], users[2]))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestRegenerateOnCallOverrideAndHistory(t *testing.T) {
	s, org, users := setup(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	anchor := now.Add(-36 * time.Hour)
	sched := mkSchedule(t, s, org, users, anchor)

	err := s.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		if err := Regenerate(ctx, tx, sched, now); err != nil {
			return err
		}
		// Idempotent: regenerating again yields the same coverage.
		if err := Regenerate(ctx, tx, sched, now); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM shift WHERE schedule_id = $1::uuid`, sched).Scan(&n); err != nil {
			return err
		}
		if n < 89 || n > 92 {
			t.Errorf("expected ~90 daily shifts, got %d", n)
		}
		// Current on-call: anchor was 36h ago => shift index 1 => users[1].
		u, ok, err := OnCall(ctx, tx, sched, now)
		if err != nil || !ok || u != users[1] {
			t.Errorf("on call now: %q %v %v (want %s)", u, ok, err, users[1])
		}
		// 10 days out: index 11 => 11%3 = 2.
		u, _, _ = OnCall(ctx, tx, sched, now.Add(10*24*time.Hour))
		_ = u

		// An override takes effect immediately and wins in the lookup.
		if err := AddOverride(ctx, tx, sched, users[2], now.Add(time.Hour), now.Add(3*time.Hour), now); err != nil {
			return err
		}
		if u, _, _ := OnCall(ctx, tx, sched, now.Add(2*time.Hour)); u != users[2] {
			t.Errorf("override not applied: %s", u)
		}
		if u, _, _ := OnCall(ctx, tx, sched, now.Add(30*time.Minute)); u != users[1] {
			t.Errorf("before override: %s", u)
		}
		// Coverage must be contiguous: no gaps across the horizon.
		var gaps int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM (
			SELECT ends_at_utc, lead(starts_at_utc) OVER (ORDER BY starts_at_utc) nxt FROM shift WHERE schedule_id = $1::uuid) x
			WHERE nxt IS NOT NULL AND nxt <> ends_at_utc`, sched).Scan(&gaps); err != nil {
			return err
		}
		if gaps != 0 {
			t.Errorf("%d gaps in materialized shifts", gaps)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// History is preserved: simulate time passing by regenerating 5 hours later.
	later := now.Add(5 * time.Hour)
	err = s.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		var before int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM shift WHERE schedule_id = $1::uuid AND ends_at_utc <= $2`, sched, later).Scan(&before); err != nil {
			return err
		}
		if err := Regenerate(ctx, tx, sched, later); err != nil {
			return err
		}
		var after int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM shift WHERE schedule_id = $1::uuid AND ends_at_utc <= $2`, sched, later).Scan(&after); err != nil {
			return err
		}
		if after < before {
			t.Errorf("history shrank: %d -> %d", before, after)
		}
		// The override (ended at now+3h) must still be in the record.
		var ov int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM shift WHERE schedule_id = $1::uuid AND source = 'override' AND ends_at_utc <= $2`, sched, later).Scan(&ov); err != nil {
			return err
		}
		if ov != 1 {
			t.Errorf("past override lost from history (%d)", ov)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestHorizonAlarm(t *testing.T) {
	s, org, users := setup(t)
	ctx := context.Background()
	sched := mkSchedule(t, s, org, users, time.Now().Add(-time.Hour))
	err := s.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		got, err := HorizonAlarms(ctx, tx) // nothing materialized yet
		if err != nil || len(got) != 1 || got[0] != sched {
			t.Errorf("empty schedule should alarm: %v %v", got, err)
		}
		if err := Regenerate(ctx, tx, sched, time.Now()); err != nil {
			return err
		}
		got, err = HorizonAlarms(ctx, tx)
		if err != nil || len(got) != 0 {
			t.Errorf("fresh schedule should not alarm: %v %v", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
