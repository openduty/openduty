package checks

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

func TestSLOThresholdsScaleWithTheWindow(t *testing.T) {
	// 2% of the budget in an hour, 5% in six: the well-known 14.4 and 6 for a 30-day window.
	f, s := Thresholds(30)
	if math.Abs(f-14.4) > 1e-9 || math.Abs(s-6) > 1e-9 {
		t.Fatalf("30 days: %v %v", f, s)
	}
	f, s = Thresholds(7)
	if math.Abs(f-3.36) > 1e-9 || math.Abs(s-1.4) > 1e-9 {
		t.Fatalf("7 days: %v %v", f, s)
	}
	if f28, _ := Thresholds(28); f28 >= 14.4 {
		t.Fatalf("a shorter window must page earlier: %v", f28)
	}
}

func TestSLOBurn(t *testing.T) {
	if b := Burn(Events{1000, 1}, 99.9); math.Abs(b-1) > 1e-9 {
		t.Fatalf("spending exactly the allowance is 1x, got %v", b)
	}
	if b := Burn(Events{1000, 10}, 99.9); math.Abs(b-10) > 1e-9 {
		t.Fatalf("%v", b)
	}
	if Burn(Events{}, 99.9) != 0 || Burn(Events{0, 0}, 99.9) != 0 {
		t.Fatal("no events, no burn")
	}
	if b := Burn(Events{100, 1}, 99); math.Abs(b-1) > 1e-9 {
		t.Fatalf("a 99%% objective allows 1 in 100: %v", b)
	}
}

func TestSLODecide(t *testing.T) {
	// 99.9% over 30 days: fast at 14.4x, slow at 6x.
	d := func(c Counts) string { return Decide(c, 99.9, 30) }
	outage := Events{60, 60}
	if got := d(Counts{H1: outage, M5: Events{5, 5}, H6: Events{360, 60}, M30: Events{30, 30}}); got != "fast" {
		t.Fatalf("a full outage: %s", got)
	}
	// Each pair of windows must agree. A busy hour dilutes a short burst, and a busy six hours
	// dilutes a short burst for the slow alert, even though the short window alone looks terrible.
	if got := d(Counts{H1: Events{100000, 3}, M5: Events{5, 3}, H6: Events{100000, 3}, M30: Events{30, 3}}); got != "ok" {
		t.Fatalf("a burst inside heavy traffic paged: %s", got)
	}
	// One or two failed probes are not an alert, however large a share of a small count.
	if got := d(Counts{H1: Events{60, 2}, M5: Events{5, 2}, H6: Events{360, 2}, M30: Events{30, 2}}); got != "ok" {
		t.Fatalf("two failures paged: %s", got)
	}
	if got := d(Counts{H1: Events{60, 3}, M5: Events{5, 2}, H6: Events{360, 3}, M30: Events{30, 2}}); got != "fast" {
		t.Fatalf("three failures in an hour: %s", got)
	}
	// It must still be happening: the last five minutes clean means it has stopped.
	if got := d(Counts{H1: outage, M5: Events{5, 0}, H6: Events{360, 60}, M30: Events{30, 20}}); got != "slow" {
		t.Fatalf("a burn that just stopped falls to slow, not fast: %s", got)
	}
	// Slow needs its own short window too.
	if got := d(Counts{H1: Events{60, 0}, M5: Events{5, 0}, H6: Events{360, 30}, M30: Events{30, 0}}); got != "ok" {
		t.Fatalf("an old burn with a clean half hour: %s", got)
	}
	if got := d(Counts{H1: Events{60, 0}, M5: Events{5, 0}, H6: Events{360, 30}, M30: Events{30, 5}}); got != "slow" {
		t.Fatalf("%s", got)
	}
	// Exactly at, just under, and over the fast threshold for 7 days at 99%: 3.36x.
	for failed, want := range map[int64]string{335: "ok", 337: "fast"} {
		c := Counts{H1: Events{10000, failed}, M5: Events{10000, failed}}
		if got := Decide(c, 99, 7); got != want {
			t.Errorf("%d failed of 10000: %s, want %s", failed, got, want)
		}
	}
	if got := d(Counts{}); got != "ok" {
		t.Fatalf("no data: %s", got)
	}
	// An objective that allows nothing cannot divide by zero.
	if got := Decide(Counts{H1: outage, M5: outage, H6: outage, M30: outage}, 100, 30); got != "ok" {
		t.Fatalf("%s", got)
	}
}

func TestSLOStatusNumbers(t *testing.T) {
	s := Status(Counts{Window: Events{10000, 5}}, 99.9, 30, "ok")
	if s.SLI == nil || math.Abs(*s.SLI-99.95) > 1e-9 || s.BudgetRemaining == nil || math.Abs(*s.BudgetRemaining-50) > 1e-9 || s.Met == nil || !*s.Met {
		t.Fatalf("%+v", s)
	}
	s = Status(Counts{Window: Events{10000, 20}}, 99.9, 30, "fast")
	if *s.BudgetRemaining >= 0 || *s.Met || s.Alert != "fast" || math.Abs(*s.BudgetRemaining+100) > 1e-9 {
		t.Fatalf("overspent: %+v", s)
	}
	if s = Status(Counts{}, 99.9, 30, "ok"); s.SLI != nil || s.BudgetRemaining != nil || s.Met != nil {
		t.Fatalf("no data must not read as 100%%: %+v", s)
	}
	if s = Status(Counts{Window: Events{1000, 1}}, 99.9, 30, "ok"); !*s.Met || *s.BudgetRemaining != 0 && math.Abs(*s.BudgetRemaining) > 1e-9 {
		t.Fatalf("exactly on target meets it with nothing to spare: %+v", s)
	}
	if s.FastThreshold != 14.4 || s.SlowThreshold != 6 {
		t.Fatalf("%+v", s)
	}
}

// ---- stored results ----

type sloEnv struct {
	*env
	check, agent string
	now          time.Time
}

func newSLOEnv(t *testing.T) *sloEnv {
	e := setup(t)
	s := &sloEnv{env: e, now: time.Now()}
	s.agent = e.enrol(`{}`)
	s.check = e.check("slo-check", `{}`, 1, 1)
	return s
}

// raw stores n results age ago (and a second apart), failed or not.
func (s *sloEnv) raw(check, agent string, age time.Duration, n int, ok bool) {
	s.t.Helper()
	s.tenant(func(tx tenancy.TenantTx) {
		for i := 0; i < n; i++ {
			if _, err := tx.Exec(context.Background(), `INSERT INTO check_result (org_id, check_id, agent_id, ts, received_at, ok, latency_ms) VALUES ($1::uuid,$2::uuid,$3::uuid,$4,now(),$5,10)`,
				s.org, check, agent, s.now.Add(-age-time.Duration(i)*time.Second), ok); err != nil {
				s.t.Fatal(err)
			}
		}
	})
}

func (s *sloEnv) rollup(table, check, agent string, bucket time.Time, total, failed int) {
	s.t.Helper()
	s.tenant(func(tx tenancy.TenantTx) {
		if _, err := tx.Exec(context.Background(), fmt.Sprintf(`INSERT INTO %s (org_id, check_id, agent_id, bucket, total, failed, latency_sum_ms, latency_max_ms) VALUES ($1::uuid,$2::uuid,$3::uuid,$4,$5,$6,0,0)`, table),
			s.org, check, agent, bucket, total, failed); err != nil {
			s.t.Fatal(err)
		}
	})
}

func (s *sloEnv) counts(check string, days int) Counts {
	s.t.Helper()
	var c Counts
	s.tenant(func(tx tenancy.TenantTx) {
		var err error
		if c, err = SLOCounts(context.Background(), tx, check, days, s.now); err != nil {
			s.t.Fatal(err)
		}
	})
	return c
}

func TestSLOCountsReadEveryTierOnceAndOnlyWithinTheWindow(t *testing.T) {
	s := newSLOEnv(t)
	other := s.check_("other-check")
	agent2 := s.enrol(`{}`)

	// Raw results at several ages, from two agents; failures are a subset.
	s.raw(s.check, s.agent, 30*time.Second, 4, true) // inside every span
	s.raw(s.check, agent2, 31*time.Second, 1, false) //   one failed
	s.raw(s.check, s.agent, 20*time.Minute, 5, true) // inside 30m, not 5m
	s.raw(s.check, s.agent, 20*time.Minute+10*time.Second, 2, false)
	s.raw(s.check, s.agent, 4*time.Hour, 6, true)    // inside 6h, not 1h
	s.raw(s.check, s.agent, 10*time.Hour, 3, false)  // only the window
	s.raw(other, s.agent, 30*time.Second, 50, false) // a different check: never counted

	// Rollups: a one-minute bucket two days ago, an hourly bucket 20 days ago, and ones outside.
	s.rollup("check_rollup_1m", s.check, s.agent, s.now.Add(-48*time.Hour).Truncate(time.Minute), 60, 6)
	s.rollup("check_rollup_1h", s.check, s.agent, s.now.Add(-20*24*time.Hour).Truncate(time.Hour), 3600, 36)
	s.rollup("check_rollup_1h", s.check, s.agent, s.now.Add(-40*24*time.Hour).Truncate(time.Hour), 3600, 99) // beyond 30 days
	s.rollup("check_rollup_1m", other, s.agent, s.now.Add(-48*time.Hour).Truncate(time.Minute), 60, 60)

	c := s.counts(s.check, 30)
	if c.M5 != (Events{5, 1}) {
		t.Errorf("5m: %+v", c.M5)
	}
	if c.M30 != (Events{12, 3}) {
		t.Errorf("30m: %+v", c.M30)
	}
	if c.H1 != (Events{12, 3}) {
		t.Errorf("1h: %+v", c.H1)
	}
	if c.H6 != (Events{18, 3}) {
		t.Errorf("6h: %+v", c.H6)
	}
	// 30 days: all raw (21 events, 6 failed) + 1m rollup (60, 6) + 1h rollup (3600, 36).
	if c.Window != (Events{21 + 60 + 3600, 6 + 6 + 36}) {
		t.Errorf("30d: %+v", c.Window)
	}
	// 7 days leaves out the 20-day-old hour.
	if c7 := s.counts(s.check, 7); c7.Window != (Events{21 + 60, 6 + 6}) {
		t.Errorf("7d: %+v", c7.Window)
	}
	// 1 day leaves out the 2-day-old minute too (the shortest window offered is 7, so read it by hand).
	var c1 Counts
	s.tenant(func(tx tenancy.TenantTx) {
		var err error
		c1, err = SLOCounts(context.Background(), tx, s.check, 1, s.now)
		if err != nil {
			t.Fatal(err)
		}
	})
	if c1.Window != (Events{21, 6}) {
		t.Errorf("1d: %+v", c1.Window)
	}
}

// A rollup bucket that is only partly inside the window is left out rather than counted whole.
func TestSLOCountsLeaveOutPartlyCoveredBuckets(t *testing.T) {
	s := newSLOEnv(t)
	edge := s.now.Add(-7 * 24 * time.Hour)
	s.rollup("check_rollup_1h", s.check, s.agent, edge.Truncate(time.Hour).Add(-time.Hour), 3600, 1) // wholly before
	s.rollup("check_rollup_1h", s.check, s.agent, edge.Truncate(time.Hour), 3600, 2)                 // straddles the start
	s.rollup("check_rollup_1h", s.check, s.agent, edge.Truncate(time.Hour).Add(time.Hour), 3600, 4)  // wholly inside
	s.rollup("check_rollup_1m", s.check, s.agent, s.now.Truncate(time.Minute), 60, 8)                // the minute that is not over yet
	s.rollup("check_rollup_1h", s.check, s.agent, s.now.Truncate(time.Hour), 7200, 16)               // the hour that is not over yet
	s.raw(s.check, s.agent, -time.Minute, 5, false)                                                  // stamped in the future
	if c := s.counts(s.check, 7); c.Window != (Events{3600, 4}) {
		t.Fatalf("%+v", c.Window)
	}
}

func (s *sloEnv) check_(name string) string { return s.check2(name) }
func (s *sloEnv) check2(name string) string { return s.env.check(name, `{}`, 1, 1) }

func (s *sloEnv) slo(name string, target float64, days int) string {
	s.t.Helper()
	var id string
	s.tenant(func(tx tenancy.TenantTx) {
		if err := tx.QueryRow(context.Background(), `INSERT INTO slo (org_id, check_id, name, target, window_days) VALUES ($1::uuid,$2::uuid,$3,$4,$5) RETURNING id::text`,
			s.org, s.check, name, target, days).Scan(&id); err != nil {
			s.t.Fatal(err)
		}
	})
	return id
}

func (s *sloEnv) eval(id string, at time.Time) string {
	s.t.Helper()
	var level string
	s.tenant(func(tx tenancy.TenantTx) {
		var err error
		if level, err = EvaluateSLO(context.Background(), tx, s.rz, id, at); err != nil {
			s.t.Fatal(err)
		}
	})
	return level
}

func TestSLOBurnAlertsRaiseOnceChangeLevelAndResolve(t *testing.T) {
	s := newSLOEnv(t)
	id := s.slo("web availability", 99.9, 30)

	// Healthy traffic: nothing.
	s.raw(s.check, s.agent, 2*time.Minute, 30, true)
	if lvl := s.eval(id, s.now); lvl != "ok" || s.rz.n() != 0 {
		t.Fatalf("%s %d", lvl, s.rz.n())
	}

	// An outage: five failed probes in the last few minutes.
	s.raw(s.check, s.agent, 10*time.Second, 5, false)
	if lvl := s.eval(id, s.now); lvl != "fast" {
		t.Fatalf("%s", lvl)
	}
	if s.rz.n() != 1 || s.rz.last().Key != "slo:"+id+":fast" || s.rz.last().Urgency != "high" || s.rz.last().Resolve {
		t.Fatalf("%+v", s.rz.log)
	}
	// Evaluating again changes nothing: an open alert is not raised a second time.
	s.eval(id, s.now.Add(time.Minute))
	if s.rz.n() != 1 {
		t.Fatalf("raised again: %+v", s.rz.log)
	}

	// Ten minutes on with the outage over: the last five minutes are clean, so it drops to a slow burn.
	s.rz.reset()
	if lvl := s.eval(id, s.now.Add(10*time.Minute)); lvl != "slow" {
		t.Fatalf("%s", lvl)
	}
	if s.rz.n() != 2 || s.rz.log[0].Key != "slo:"+id+":slow" || s.rz.log[0].Urgency != "low" || !s.rz.log[1].Resolve || s.rz.log[1].Key != "slo:"+id+":fast" {
		t.Fatalf("%+v", s.rz.log)
	}
	// Two hours on, the half hour is clean too: resolved.
	s.rz.reset()
	if lvl := s.eval(id, s.now.Add(2*time.Hour)); lvl != "ok" {
		t.Fatalf("%s", lvl)
	}
	if s.rz.n() != 1 || !s.rz.last().Resolve || s.rz.last().Key != "slo:"+id+":slow" {
		t.Fatalf("%+v", s.rz.log)
	}
	// And it can fire again later.
	s.rz.reset()
	s.raw(s.check, s.agent, 1*time.Second, 6, false)
	later := s.now
	if lvl := s.eval(id, later); lvl != "fast" || s.rz.n() == 0 {
		t.Fatalf("%s %+v", lvl, s.rz.log)
	}
}

func TestSLOSlowBurnIsReplacedByAFastOne(t *testing.T) {
	s := newSLOEnv(t)
	id := s.slo("slow then fast", 99.9, 30)
	// A steady trickle of failures over the past few hours: a slow burn, not an outage.
	for i := 0; i < 8; i++ {
		s.raw(s.check, s.agent, time.Duration(20+i*40)*time.Minute, 1, false)
		s.raw(s.check, s.agent, time.Duration(20+i*40)*time.Minute+5*time.Second, 40, true)
	}
	s.raw(s.check, s.agent, 10*time.Minute, 1, false)
	if lvl := s.eval(id, s.now); lvl != "slow" {
		t.Fatalf("%s %+v", lvl, s.rz.log)
	}
	s.rz.reset()
	s.raw(s.check, s.agent, time.Second, 20, false) // now it is down
	if lvl := s.eval(id, s.now); lvl != "fast" {
		t.Fatalf("%s", lvl)
	}
	if s.rz.n() != 2 || s.rz.log[0].Key != "slo:"+id+":fast" || !s.rz.log[1].Resolve || s.rz.log[1].Key != "slo:"+id+":slow" {
		t.Fatalf("a fast burn must replace the slow alert: %+v", s.rz.log)
	}
}

func TestSLOSwitchedOffOrDeletedResolvesItsAlert(t *testing.T) {
	s := newSLOEnv(t)
	id := s.slo("to disable", 99.9, 30)
	s.raw(s.check, s.agent, 5*time.Second, 10, false)
	if lvl := s.eval(id, s.now); lvl != "fast" {
		t.Fatalf("%s", lvl)
	}
	s.rz.reset()
	s.tenant(func(tx tenancy.TenantTx) {
		if _, err := tx.Exec(context.Background(), `UPDATE slo SET enabled = false WHERE id = $1::uuid`, id); err != nil {
			t.Fatal(err)
		}
	})
	if lvl := s.eval(id, s.now); lvl != "ok" || s.rz.n() != 1 || !s.rz.last().Resolve {
		t.Fatalf("%s %+v", lvl, s.rz.log)
	}
	// ResolveSLO, the one the API calls before a delete, closes a live alert once and only once.
	s.tenant(func(tx tenancy.TenantTx) {
		if _, err := tx.Exec(context.Background(), `UPDATE slo SET enabled = true WHERE id = $1::uuid`, id); err != nil {
			t.Fatal(err)
		}
	})
	s.eval(id, s.now)
	s.rz.reset()
	s.tenant(func(tx tenancy.TenantTx) {
		if err := ResolveSLO(context.Background(), tx, s.rz, id); err != nil {
			t.Fatal(err)
		}
		if err := ResolveSLO(context.Background(), tx, s.rz, id); err != nil {
			t.Fatal(err)
		}
	})
	if s.rz.n() != 1 || !s.rz.last().Resolve {
		t.Fatalf("%+v", s.rz.log)
	}
	// An objective that does not exist is a quiet no-op.
	if lvl := s.eval("00000000-0000-0000-0000-000000000000", s.now); lvl != "" {
		t.Fatalf("%q", lvl)
	}
}

func TestSLOTimerKeepsItselfArmedUntilTheObjectiveGoes(t *testing.T) {
	s := newSLOEnv(t)
	id := s.slo("timer", 99.9, 30)
	ctx := context.Background()
	s.tenant(func(tx tenancy.TenantTx) {
		for i := 0; i < 2; i++ { // arming twice leaves one timer
			if err := ScheduleSLO(ctx, tx, id); err != nil {
				t.Fatal(err)
			}
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM timer WHERE kind = $1 AND subject_id = $2::uuid`, TimerSLO, id).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%d timers (%v)", n, err)
		}
	})
	h := SLOHandler(s.rz)
	run := func() timerq.Outcome {
		var out timerq.Outcome
		s.tenant(func(tx tenancy.TenantTx) {
			var err error
			if out, err = h(ctx, timerq.Handle{Tx: tx, Timer: timerq.Timer{Kind: TimerSLO, SubjectID: id}}); err != nil {
				t.Fatal(err)
			}
		})
		return out
	}
	if out := run(); out != timerq.RescheduleAfter(time.Minute) {
		t.Fatalf("an enabled objective is looked at again in a minute: %+v", out)
	}
	s.tenant(func(tx tenancy.TenantTx) {
		if _, err := tx.Exec(ctx, `UPDATE slo SET enabled = false WHERE id = $1::uuid`, id); err != nil {
			t.Fatal(err)
		}
	})
	if out := run(); out != timerq.Done {
		t.Fatalf("a switched-off objective stops its timer: %+v", out)
	}
	s.tenant(func(tx tenancy.TenantTx) {
		if _, err := tx.Exec(ctx, `DELETE FROM slo WHERE id = $1::uuid`, id); err != nil {
			t.Fatal(err)
		}
	})
	if out := run(); out != timerq.Done {
		t.Fatalf("a deleted objective stops its timer: %+v", out)
	}
}

func TestSLORowsAreCheckedAtTheDatabase(t *testing.T) {
	s := newSLOEnv(t)
	bad := func(target float64, days int) {
		s.t.Helper()
		err := s.store.InTenant(context.Background(), s.org, "", func(tx tenancy.TenantTx) error {
			_, err := tx.Exec(context.Background(), `INSERT INTO slo (org_id, check_id, name, target, window_days) VALUES ($1::uuid,$2::uuid,$3,$4,$5)`, s.org, s.check, fmt.Sprint("x", target, days), target, days)
			return err
		})
		if err == nil {
			t.Errorf("accepted target %v over %d days", target, days)
		}
	}
	bad(100, 30)
	bad(89.9, 30)
	bad(99.9, 10)
	bad(99.9, 0)
	// Deleting the check takes its objectives with it.
	id := s.slo("goes with check", 99.9, 30)
	s.tenant(func(tx tenancy.TenantTx) {
		if _, err := tx.Exec(context.Background(), `DELETE FROM check_def WHERE id = $1::uuid`, s.check); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := tx.QueryRow(context.Background(), `SELECT count(*) FROM slo WHERE id = $1::uuid`, id).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%d (%v)", n, err)
		}
	})
}
