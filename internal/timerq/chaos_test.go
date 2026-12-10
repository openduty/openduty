package timerq

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/tenancy"
)

// Chaos tests run real worker processes (this test binary re-executed) and
// SIGKILL them mid-handler. The "page" here is a row in chaos.sent written in
// the handler's transaction, which commits atomically with timer completion.
//
// Asserts: after a hard kill the page is delivered exactly once, by another
// process, no later than lease expiry plus a small scheduling margin.

const chaosLease = 1500 * time.Millisecond

func TestChaosHelper(t *testing.T) {
	mode := os.Getenv("OPENDUTY_CHAOS_MODE")
	if mode == "" {
		t.Skip("helper process only")
	}
	ctx := context.Background()
	appPool, err := pgxpool.New(ctx, os.Getenv("OPENDUTY_TEST_APP_URL"))
	if err != nil {
		t.Fatal(err)
	}
	claimPool, err := pgxpool.New(ctx, os.Getenv("OPENDUTY_TEST_CLAIM_URL"))
	if err != nil {
		t.Fatal(err)
	}
	w := &Worker{
		ID: "helper-" + mode + fmt.Sprint(os.Getpid()), Store: tenancy.NewStore(appPool), ClaimPool: claimPool,
		Lease: chaosLease, Poll: 100 * time.Millisecond,
		Handlers: map[string]Handler{"page": func(ctx context.Context, h Handle) (Outcome, error) {
			if _, err := h.Tx.Exec(ctx, `INSERT INTO chaos.sent (timer_id, org_id, sent_by) VALUES ($1::uuid, $2::uuid, $3)`,
				h.Timer.ID, h.Timer.OrgID, os.Getenv("OPENDUTY_CHAOS_MODE")); err != nil {
				return Done, err
			}
			if mode == "hang" {
				fmt.Println("CLAIMED") // parent kills us now, before the tx can commit
				select {}
			}
			return Done, nil
		}},
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_ = w.Run(ctx)
}

func startHelper(t *testing.T, mode string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestChaosHelper$", "-test.v")
	cmd.Env = append(os.Environ(), "OPENDUTY_CHAOS_MODE="+mode)
	return cmd
}

func TestChaosKillWorkerMidHandlerPageStillSentExactlyOnce(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	owner, err := pgx.Connect(ctx, os.Getenv("OPENDUTY_TEST_OWNER_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	for _, q := range []string{
		`CREATE SCHEMA IF NOT EXISTS chaos`,
		`CREATE TABLE IF NOT EXISTS chaos.sent (timer_id uuid, org_id uuid, sent_by text, at timestamptz DEFAULT now())`,
		`TRUNCATE chaos.sent`,
		`GRANT USAGE ON SCHEMA chaos TO openduty_app`,
		`GRANT SELECT, INSERT ON chaos.sent TO openduty_app`,
	} {
		if _, err := owner.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	org := newOrg(t, e)
	timerID := schedule(t, e, org, Spec{Kind: "page", DueAt: time.Now()})

	// W1 claims the timer and dies mid-handler.
	w1 := startHelper(t, "hang")
	stdout, err := w1.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := w1.Start(); err != nil {
		t.Fatal(err)
	}
	claimed := make(chan struct{})
	go func() {
		buf := make([]byte, 4096)
		var acc string
		for {
			n, err := stdout.Read(buf)
			acc += string(buf[:n])
			if contains(acc, "CLAIMED") {
				close(claimed)
				return
			}
			if err != nil {
				return
			}
		}
	}()
	select {
	case <-claimed:
	case <-time.After(10 * time.Second):
		_ = w1.Process.Kill()
		t.Fatal("worker 1 never claimed the timer")
	}
	killedAt := time.Now()
	if err := w1.Process.Kill(); err != nil { // SIGKILL: no cleanup of any kind
		t.Fatal(err)
	}
	_ = w1.Wait()

	// The page must not have been committed by the dead worker.
	var n int
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM chaos.sent`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("dead worker's uncommitted effect leaked: n=%d err=%v", n, err)
	}

	// W2 starts after the kill and must take over once the lease lapses.
	w2 := startHelper(t, "survivor")
	if err := w2.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w2.Process.Kill(); _ = w2.Wait() }()

	deadline := time.Now().Add(chaosLease + 3*time.Second)
	var sentAt time.Time
	var by string
	for time.Now().Before(deadline) {
		err := owner.QueryRow(ctx, `SELECT at, sent_by FROM chaos.sent WHERE timer_id = $1::uuid`, timerID).Scan(&sentAt, &by)
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if by == "" {
		t.Fatalf("page was never sent after the worker was killed (waited %v)", chaosLease+3*time.Second)
	}
	if by != "survivor" {
		t.Fatalf("sent by %q", by)
	}
	if lag := sentAt.Sub(killedAt); lag > chaosLease+2*time.Second {
		t.Fatalf("page sent %v after the kill; lease is %v", lag, chaosLease)
	}
	// Exactly once, and the timer is gone.
	time.Sleep(2 * chaosLease) // give a (buggy) second delivery a chance to appear
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM chaos.sent WHERE timer_id = $1::uuid`, timerID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("page sent %d times, want exactly 1 (err=%v)", n, err)
	}
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM timer WHERE id = $1::uuid`, timerID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("timer still present after delivery: %d", n)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
