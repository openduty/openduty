package timerq

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/db"
	"github.com/openduty/openduty/internal/tenancy"
)

type env struct {
	store      *tenancy.Store
	app, claim *pgxpool.Pool
}

func setup(t *testing.T) env {
	t.Helper()
	ownerURL, appURL, claimURL := os.Getenv("OPENDUTY_TEST_OWNER_URL"), os.Getenv("OPENDUTY_TEST_APP_URL"), os.Getenv("OPENDUTY_TEST_CLAIM_URL")
	if ownerURL == "" || appURL == "" || claimURL == "" {
		t.Skip("OPENDUTY_TEST_{OWNER,APP,CLAIM}_URL not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := db.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	// Start from an empty queue so counts are exact.
	if _, err := conn.Exec(ctx, `DELETE FROM timer`); err != nil {
		t.Fatal(err)
	}
	mk := func(url string, n int32) *pgxpool.Pool {
		cfg, err := pgxpool.ParseConfig(url)
		if err != nil {
			t.Fatal(err)
		}
		cfg.MaxConns = n
		p, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	app := mk(appURL, 8)
	return env{store: tenancy.NewStore(app), app: app, claim: mk(claimURL, 8)}
}

func newOrg(t *testing.T, e env) string {
	t.Helper()
	id, err := e.store.CreateOrg(context.Background(), "T", fmt.Sprintf("t-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func schedule(t *testing.T, e env, org string, sp Spec) string {
	t.Helper()
	var id string
	err := e.store.InTenant(context.Background(), org, "", func(tx tenancy.TenantTx) (err error) {
		id, err = Schedule(context.Background(), tx, sp)
		return
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestEachTimerClaimedExactlyOnceAcrossConcurrentWorkers(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	org := newOrg(t, e)
	const n = 200
	for i := 0; i < n; i++ {
		schedule(t, e, org, Spec{Kind: "k", DueAt: time.Now().Add(-time.Second)})
	}
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for {
				got, err := Claim(ctx, e.claim, fmt.Sprintf("w%d", w), 7, time.Minute)
				if err != nil {
					t.Error(err)
					return
				}
				if len(got) == 0 {
					return
				}
				mu.Lock()
				for _, c := range got {
					seen[c.ID]++
				}
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()
	// SKIP LOCKED can return an empty batch while other workers briefly hold
	// the remaining rows, so a worker may stop early; drain what is left.
	for {
		got, err := Claim(ctx, e.claim, "drain", 50, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) == 0 {
			break
		}
		for _, c := range got {
			seen[c.ID]++
		}
	}
	if len(seen) != n {
		t.Fatalf("claimed %d distinct timers, want %d", len(seen), n)
	}
	for id, c := range seen {
		if c != 1 {
			t.Fatalf("timer %s claimed %d times", id, c)
		}
	}
}

func TestFutureTimersNotClaimed(t *testing.T) {
	e := setup(t)
	org := newOrg(t, e)
	schedule(t, e, org, Spec{Kind: "k", DueAt: time.Now().Add(time.Hour)})
	got, err := Claim(context.Background(), e.claim, "w", 10, time.Minute)
	if err != nil || len(got) != 0 {
		t.Fatalf("claimed future timer: %v %v", got, err)
	}
}

func TestWorkerRunsHandlerUnderTenantContextAndDeletes(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	orgA, orgB := newOrg(t, e), newOrg(t, e)
	for _, o := range []string{orgA, orgB} {
		schedule(t, e, o, Spec{Kind: "probe", DueAt: time.Now().Add(-time.Second)})
	}
	var mu sync.Mutex
	ran := map[string]bool{}
	w := &Worker{ID: "w", Store: e.store, ClaimPool: e.claim, Handlers: map[string]Handler{
		"probe": func(ctx context.Context, h Handle) (Outcome, error) {
			// Context must be the timer's own org: only that org's row is visible.
			var n int
			if err := h.Tx.QueryRow(ctx, `SELECT count(*) FROM timer`).Scan(&n); err != nil {
				return Done, err
			}
			var orgRows int
			if err := h.Tx.QueryRow(ctx, `SELECT count(*) FROM org`).Scan(&orgRows); err != nil {
				return Done, err
			}
			if n != 1 || orgRows != 1 || h.Tx.OrgID() != h.Timer.OrgID {
				t.Errorf("handler for org %s saw timers=%d orgs=%d ctx=%s", h.Timer.OrgID, n, orgRows, h.Tx.OrgID())
			}
			mu.Lock()
			ran[h.Timer.OrgID] = true
			mu.Unlock()
			return Done, nil
		},
	}}
	if n, err := w.RunOnce(ctx); err != nil || n != 2 {
		t.Fatalf("RunOnce: %d %v", n, err)
	}
	if !ran[orgA] || !ran[orgB] {
		t.Fatalf("handlers ran: %v", ran)
	}
	st, err := GetStats(ctx, e.app)
	if err != nil || st.Depth != 0 {
		t.Fatalf("timers not deleted on success: %+v %v", st, err)
	}
}

func TestLeaseExpiryAllowsReclaimAndStaleWorkerCannotCommit(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	org := newOrg(t, e)
	schedule(t, e, org, Spec{Kind: "slow", DueAt: time.Now().Add(-time.Second)})

	var effects atomic.Int32
	w1 := &Worker{ID: "w1", Store: e.store, ClaimPool: e.claim, Lease: 300 * time.Millisecond}
	reclaimed := make(chan struct{})
	w1.Handlers = map[string]Handler{"slow": func(ctx context.Context, h Handle) (Outcome, error) {
		// While w1 is "stuck", its lease lapses and w2 reclaims and completes.
		time.Sleep(500 * time.Millisecond)
		w2 := &Worker{ID: "w2", Store: e.store, ClaimPool: e.claim, Handlers: map[string]Handler{
			"slow": func(context.Context, Handle) (Outcome, error) { effects.Add(100); return Done, nil },
		}}
		if n, err := w2.RunOnce(ctx); err != nil || n != 1 {
			t.Errorf("w2 reclaim: %d %v", n, err)
		}
		close(reclaimed)
		// w1 now tries to finish: its completion must fail with lease lost.
		_, _ = h.Tx.Exec(ctx, `SELECT 1`)
		effects.Add(1)
		return Done, nil
	}}
	if n, err := w1.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("w1: %d %v", n, err)
	}
	<-reclaimed
	// w2's effect (100) stands; w1's handler ran but its completion was
	// rejected via lease token (ErrLeaseLost -> rollback).
	st, _ := GetStats(ctx, e.app)
	if st.Depth != 0 {
		t.Fatalf("timer should be gone exactly once, depth=%d", st.Depth)
	}
	if effects.Load() != 101 {
		t.Fatalf("effects=%d (handler bodies ran: w2=100, w1=1)", effects.Load())
	}
}

func TestLeaseTokenGuardsCompletion(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	org := newOrg(t, e)
	schedule(t, e, org, Spec{Kind: "k", DueAt: time.Now().Add(-time.Second)})
	first, err := Claim(ctx, e.claim, "a", 1, time.Millisecond)
	if err != nil || len(first) != 1 {
		t.Fatal(first, err)
	}
	time.Sleep(20 * time.Millisecond)
	second, err := Claim(ctx, e.claim, "b", 1, time.Minute)
	if err != nil || len(second) != 1 || second[0].LeaseToken == first[0].LeaseToken {
		t.Fatalf("reclaim: %v %v", second, err)
	}
	// Worker "a" (stale token) tries to complete via the worker path.
	wa := &Worker{ID: "a", Store: e.store, ClaimPool: e.claim, Handlers: map[string]Handler{
		"k": func(context.Context, Handle) (Outcome, error) { return Done, nil },
	}}
	wa.defaults()
	wa.process(ctx, first[0])
	st, _ := GetStats(ctx, e.app)
	if st.Depth != 1 {
		t.Fatalf("stale worker deleted a timer it no longer leases (depth=%d)", st.Depth)
	}
}

func TestPoisonTimerStopsAtMaxAttemptsAndIsSurfaced(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	org := newOrg(t, e)
	schedule(t, e, org, Spec{Kind: "boom", DueAt: time.Now().Add(-time.Second), MaxAttempts: 2})
	w := &Worker{ID: "w", Store: e.store, ClaimPool: e.claim, Lease: 20 * time.Millisecond, Handlers: map[string]Handler{
		"boom": func(context.Context, Handle) (Outcome, error) { return Done, fmt.Errorf("kaboom") },
	}}
	runs := 0
	for i := 0; i < 20; i++ {
		n, err := w.RunOnce(ctx)
		if err != nil {
			t.Fatal(err)
		}
		runs += n
		time.Sleep(30 * time.Millisecond)
	}
	// Backoff pushes the lease out, so within this window it can run at most
	// max_attempts times, and never forever.
	if runs > 2 {
		t.Fatalf("poison timer ran %d times, max_attempts=2", runs)
	}
	err := e.store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		var attempts int
		var lastErr string
		if err := tx.QueryRow(ctx, `SELECT attempts, coalesce(last_error,'') FROM timer WHERE kind='boom'`).Scan(&attempts, &lastErr); err != nil {
			return err
		}
		if lastErr != "kaboom" {
			t.Errorf("last_error=%q", lastErr)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPeriodicRescheduleAndDedupe(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	org := newOrg(t, e)
	first := schedule(t, e, org, Spec{Kind: "tick", DedupeKey: "singleton", DueAt: time.Now().Add(-time.Second)})
	dup := schedule(t, e, org, Spec{Kind: "tick", DedupeKey: "singleton", DueAt: time.Now().Add(-time.Second)})
	if first == "" || dup != "" {
		t.Fatalf("dedupe: first=%q dup=%q", first, dup)
	}
	next := time.Now().Add(time.Hour)
	w := &Worker{ID: "w", Store: e.store, ClaimPool: e.claim, Handlers: map[string]Handler{
		"tick": func(context.Context, Handle) (Outcome, error) { return RescheduleAt(next), nil },
	}}
	if n, err := w.RunOnce(ctx); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if n, _ := w.RunOnce(ctx); n != 0 {
		t.Fatal("rescheduled timer ran again before it was due")
	}
	st, _ := GetStats(ctx, e.app)
	if st.Depth != 1 {
		t.Fatalf("periodic timer should persist, depth=%d", st.Depth)
	}
}

func TestRenewKeepsLeaseAlive(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	org := newOrg(t, e)
	schedule(t, e, org, Spec{Kind: "long", DueAt: time.Now().Add(-time.Second)})
	var stolen atomic.Bool
	w := &Worker{ID: "w", Store: e.store, ClaimPool: e.claim, Lease: 200 * time.Millisecond, Handlers: map[string]Handler{
		"long": func(ctx context.Context, h Handle) (Outcome, error) {
			for i := 0; i < 6; i++ {
				time.Sleep(100 * time.Millisecond)
				if err := h.Renew(ctx, 200*time.Millisecond); err != nil {
					return Done, err
				}
				if got, _ := Claim(ctx, e.claim, "thief", 10, time.Minute); len(got) > 0 {
					stolen.Store(true)
				}
			}
			return Done, nil
		},
	}}
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if stolen.Load() {
		t.Fatal("another worker claimed the timer while the lease was being renewed")
	}
	if st, _ := GetStats(ctx, e.app); st.Depth != 0 {
		t.Fatalf("depth=%d", st.Depth)
	}
}

func TestClaimRoleIsConfinedToTheClaimQuery(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	for _, q := range []string{
		`SELECT count(*) FROM membership`,
		`SELECT count(*) FROM app_user`,
		`SELECT payload, last_error FROM timer`, // no column grant on last_error
		`DELETE FROM timer`,
		`UPDATE timer SET kind = 'x'`,
	} {
		if _, err := e.claim.Exec(ctx, q); err == nil {
			t.Errorf("claim role was allowed: %s", q)
		}
	}
}

func TestListenWakesIdleWorker(t *testing.T) {
	e := setup(t)
	listenURL := os.Getenv("OPENDUTY_TEST_APP_URL")
	org := newOrg(t, e)
	done := make(chan struct{})
	w := &Worker{ID: "w", Store: e.store, ClaimPool: e.claim, Poll: time.Hour, ListenURL: listenURL, Handlers: map[string]Handler{
		"wake": func(context.Context, Handle) (Outcome, error) { close(done); return Done, nil },
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)
	time.Sleep(500 * time.Millisecond) // let it run its first (empty) batch and start LISTEN
	schedule(t, e, org, Spec{Kind: "wake", DueAt: time.Now()})
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("LISTEN did not wake the worker (poll interval is 1h)")
	}
}

func TestEscalationRunsWhileEnrichmentBlocked(t *testing.T) {
	e := setup(t)
	org := newOrg(t, e)
	ctx, cancel := context.WithCancel(t.Context())
	entered, ran := make(chan struct{}, 10), make(chan struct{}, 1)
	w := Worker{ID: "test", Store: e.store, ClaimPool: e.claim, Poll: 10 * time.Millisecond, Handlers: map[string]Handler{
		"enrich": func(ctx context.Context, h Handle) (Outcome, error) {
			entered <- struct{}{}
			<-ctx.Done()
			return Done, ctx.Err()
		},
		"escalate": func(ctx context.Context, h Handle) (Outcome, error) { ran <- struct{}{}; return Done, nil },
	}}
	for range 8 {
		schedule(t, e, org, Spec{Kind: "enrich", DueAt: time.Now()})
	}
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("no enrichment")
	}
	schedule(t, e, org, Spec{Kind: "escalate", DueAt: time.Now()})
	select {
	case <-ran:
	case <-time.After(time.Second):
		t.Fatal("escalation waited for enrichment")
	}
}

func TestSlowJobRenewsUntilHandlerReturns(t *testing.T) {
	e := setup(t)
	org := newOrg(t, e)
	schedule(t, e, org, Spec{Kind: "slow", DueAt: time.Now()})
	w := Worker{ID: "a", Store: e.store, ClaimPool: e.claim, Lease: 300 * time.Millisecond, Handlers: map[string]Handler{
		"slow": WithRenewal(func(ctx context.Context, h Handle) (Outcome, error) {
			time.Sleep(650 * time.Millisecond)
			rows, err := Claim(ctx, e.claim, "b", 1, time.Minute)
			if err != nil || len(rows) != 0 {
				t.Errorf("reclaimed live job: %v %v", rows, err)
			}
			return Done, nil
		}, 3*time.Second),
	}}
	if n, err := w.RunOnce(t.Context()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if st, err := GetStats(t.Context(), e.app); err != nil || st.Depth != 0 {
		t.Fatal(st, err)
	}
}
