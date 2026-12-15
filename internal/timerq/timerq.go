// Package timerq is the durable timer queue. Timers are rows: "do X at time
// T" survives any number of restarts. Replicas compete on one claim query
// with FOR UPDATE SKIP LOCKED; claimed rows are handled
// under that org's tenant context.
package timerq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/workqueue"
)

// ErrLeaseLost means the timer's lease was reclaimed by another worker; any
// effects of the handler's transaction are rolled back.
var ErrLeaseLost = errors.New("timerq: lease lost")

// Timer is a claimed timer.
type Timer struct {
	ID, OrgID, Kind string
	SubjectID       string // empty if none
	Payload         json.RawMessage
	LeaseToken      string
	Attempts        int
}

// Spec describes a timer to schedule.
type Spec struct {
	Kind      string
	SubjectID string
	Payload   any
	// DueAt is an absolute time. Prefer Delay for "N from now": it is computed
	// from the database clock, which is the clock timers are claimed against,
	// so app/DB clock skew cannot make a due timer look not-yet-due.
	DueAt       time.Time
	Delay       time.Duration
	MaxAttempts int    // 0 = default (5)
	DedupeKey   string // optional; a second Schedule with the same key is a no-op
}

// Schedule inserts a timer inside the caller's tenant transaction, so it
// commits atomically with whatever caused it. Returns "" if DedupeKey existed.
func Schedule(ctx context.Context, tx tenancy.TenantTx, sp Spec) (string, error) {
	payload := []byte("{}")
	if sp.Payload != nil {
		b, err := json.Marshal(sp.Payload)
		if err != nil {
			return "", err
		}
		payload = b
	}
	var due any
	if !sp.DueAt.IsZero() {
		due = sp.DueAt
	}
	var subject, dedupe any
	if sp.SubjectID != "" {
		subject = sp.SubjectID
	}
	if sp.DedupeKey != "" {
		dedupe = sp.DedupeKey
	}
	max := sp.MaxAttempts
	if max == 0 {
		max = 5
	}
	var id string
	err := tx.QueryRow(ctx, `
		INSERT INTO timer (org_id, kind, subject_id, payload, dedupe_key, due_at, max_attempts)
		VALUES ($1::uuid, $2, $3::uuid, $4::jsonb, $5, coalesce($6::timestamptz, now() + make_interval(secs => $8::float8)), $7)
		ON CONFLICT (org_id, dedupe_key) DO NOTHING
		RETURNING id::text`, tx.OrgID(), sp.Kind, subject, payload, dedupe, due, max, sp.Delay.Seconds()).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	// Delivered to listeners on commit; the poll loop is the real guarantee.
	if _, err := tx.Exec(ctx, `SELECT pg_notify('timer_due', '')`); err != nil {
		return "", err
	}
	return id, nil
}

// Claim atomically leases up to limit due timers for lease duration. It runs
// as the dedicated claim role and touches nothing else.
func Claim(ctx context.Context, claimPool *pgxpool.Pool, workerID string, limit int, lease time.Duration) ([]Timer, error) {
	return claim(ctx, claimPool, workerID, limit, lease, workqueue.Any)
}

func claim(ctx context.Context, claimPool *pgxpool.Pool, workerID string, limit int, lease time.Duration, lane workqueue.Lane) ([]Timer, error) {
	const paging = "kind IN ('escalate','ack_expire','maintenance_release','upstream_release')"
	filter, priority := "", "("+paging+") DESC, "
	switch lane {
	case workqueue.Paging:
		filter, priority = " AND "+paging, ""
	case workqueue.Background:
		filter, priority = " AND NOT ("+paging+")", ""
	}

	rows, err := claimPool.Query(ctx, `
		UPDATE timer
		   SET claimed_by = $1, claimed_until = now() + make_interval(secs => $2),
		       lease_token = gen_random_uuid(), attempts = attempts + 1
		 WHERE id IN (
		   SELECT id FROM timer
		    WHERE due_at <= now() AND (claimed_until IS NULL OR claimed_until < now())
		      AND attempts < max_attempts
		    `+filter+` ORDER BY `+priority+`due_at, id LIMIT $3
		    FOR UPDATE SKIP LOCKED)
		RETURNING id::text, org_id::text, kind, coalesce(subject_id::text, ''), payload, lease_token::text, attempts`,
		workerID, lease.Seconds(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Timer
	for rows.Next() {
		var t Timer
		var payload []byte
		if err := rows.Scan(&t.ID, &t.OrgID, &t.Kind, &t.SubjectID, &payload, &t.LeaseToken, &t.Attempts); err != nil {
			return nil, err
		}
		t.Payload = payload
		out = append(out, t)
	}
	return out, rows.Err()
}

// Outcome is what a handler wants done with its timer.
type Outcome struct {
	rescheduleAt time.Time
	after        time.Duration
}

// Done deletes the timer.
var Done = Outcome{}

// RescheduleAt re-arms the timer (periodic jobs) instead of deleting it.
func RescheduleAt(t time.Time) Outcome { return Outcome{rescheduleAt: t} }

// RescheduleAfter re-arms the timer d from now, measured on the database clock.
func RescheduleAfter(d time.Duration) Outcome { return Outcome{after: d} }

// Handle is passed to handlers.
type Handle struct {
	Tx    tenancy.TenantTx // tenant-scoped; commits only if the handler succeeds and the lease is still held
	Timer Timer
	w     *Worker
}

// Renew extends the lease for long-running work. It uses its own transaction
// so the extension is visible immediately.
func (h Handle) Renew(ctx context.Context, d time.Duration) error {
	return h.w.Store.InTenant(ctx, h.Timer.OrgID, "", func(tx tenancy.TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE timer SET claimed_until = now() + make_interval(secs => $3)
			WHERE id = $1::uuid AND lease_token = $2::uuid`, h.Timer.ID, h.Timer.LeaseToken, d.Seconds())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrLeaseLost
		}
		return nil
	})
}

type Handler func(ctx context.Context, h Handle) (Outcome, error)

// Worker polls and processes timers.
type Worker struct {
	ID          string
	Store       *tenancy.Store
	ClaimPool   *pgxpool.Pool
	Handlers    map[string]Handler
	Concurrency int           // maximum jobs in flight, default 6
	Batch       int           // optional lower cap on concurrency
	Lease       time.Duration // default 30s
	Poll        time.Duration // default 1s
	ListenURL   string        // optional direct (non-pooled) URL for LISTEN wake-ups
	Log         *slog.Logger
}

func (w *Worker) defaults() {
	if w.Concurrency <= 0 {
		w.Concurrency = 6
	}
	if w.Batch <= 0 {
		w.Batch = w.Concurrency
	}
	if w.Lease == 0 {
		w.Lease = 30 * time.Second
	}
	if w.Poll == 0 {
		w.Poll = time.Second
	}
	if w.Log == nil {
		w.Log = slog.Default()
	}
}

// Run blocks until ctx is done.
func (w *Worker) Run(ctx context.Context) error {
	w.defaults()
	wake := make(chan struct{}, 1)
	if w.ListenURL != "" {
		go w.listen(ctx, wake)
	}
	return w.pool().Run(ctx, wake)
}

func (w *Worker) pool() workqueue.Pool[Timer] {
	return workqueue.Pool[Timer]{Slots: min(w.Batch, w.Concurrency), Poll: w.Poll, Log: w.Log,
		Claim: func(ctx context.Context, limit int, lane workqueue.Lane) ([]Timer, error) {
			return claim(ctx, w.ClaimPool, w.ID, limit, w.Lease, lane)
		}, Process: w.process}
}

// RunOnce processes at most one wave of immediately runnable work.
func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	w.defaults()
	return w.pool().Once(ctx)
}

func (w *Worker) process(ctx context.Context, t Timer) {
	err := w.Store.InTenant(ctx, t.OrgID, "", func(tx tenancy.TenantTx) error {
		h, ok := w.Handlers[t.Kind]
		if !ok {
			return fmt.Errorf("no handler for timer kind %q", t.Kind)
		}
		out, err := h(ctx, Handle{Tx: tx, Timer: t, w: w})
		if err != nil {
			return err
		}
		var tag interface{ RowsAffected() int64 }
		if out.rescheduleAt.IsZero() && out.after == 0 {
			tag, err = tx.Exec(ctx, `DELETE FROM timer WHERE id = $1::uuid AND lease_token = $2::uuid`, t.ID, t.LeaseToken)
		} else {
			var due any
			if !out.rescheduleAt.IsZero() {
				due = out.rescheduleAt
			}
			tag, err = tx.Exec(ctx, `UPDATE timer SET due_at = coalesce($3::timestamptz, now() + make_interval(secs => $4::float8)),
				claimed_by = NULL, claimed_until = NULL, lease_token = NULL, attempts = 0, last_error = NULL
				WHERE id = $1::uuid AND lease_token = $2::uuid`, t.ID, t.LeaseToken, due, out.after.Seconds())
		}
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrLeaseLost // rolls back the handler's effects
		}
		return nil
	})
	if err == nil {
		return
	}
	w.Log.Error("timer failed", "id", t.ID, "kind", t.Kind, "attempt", t.Attempts, "err", err)
	if errors.Is(err, ErrLeaseLost) {
		return
	}
	// Record the error and back off retries by pushing the lease out; the
	// row stays claimable once the backoff passes, until max_attempts.
	_ = w.Store.InTenant(ctx, t.OrgID, "", func(tx tenancy.TenantTx) error {
		_, e := tx.Exec(ctx, `UPDATE timer SET last_error = $3,
			claimed_until = now() + make_interval(secs => least(300, power(2, $4::int)))
			WHERE id = $1::uuid AND lease_token = $2::uuid`, t.ID, t.LeaseToken, err.Error(), t.Attempts)
		return e
	})
}

// listen wakes the poll loop early. It needs a session connection, so it
// must not be pointed at a transaction-pooling PgBouncer.
func (w *Worker) listen(ctx context.Context, wake chan<- struct{}) {
	for ctx.Err() == nil {
		conn, err := pgx.Connect(ctx, w.ListenURL)
		if err == nil {
			_, err = conn.Exec(ctx, `LISTEN timer_due`)
		}
		for err == nil {
			_, err = conn.WaitForNotification(ctx)
			if err == nil {
				select {
				case wake <- struct{}{}:
				default:
				}
			}
		}
		if conn != nil {
			conn.Close(context.Background())
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// Stats are the queue-health gauges.
type Stats struct {
	Depth, DueUnclaimed, Stuck int64
	OldestDueAgeSeconds        float64
}

func GetStats(ctx context.Context, appPool *pgxpool.Pool) (s Stats, err error) {
	err = appPool.QueryRow(ctx, `SELECT depth, due_unclaimed, oldest_due_age_seconds, stuck FROM timer_stats()`).
		Scan(&s.Depth, &s.DueUnclaimed, &s.OldestDueAgeSeconds, &s.Stuck)
	return
}
