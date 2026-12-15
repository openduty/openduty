// Package heartbeat implements dead-man switches: a job pings a URL on a
// schedule, and silence raises an incident. One timer per heartbeat sits at
// the expected-by deadline; a ping only moves that deadline forward in the
// row, so the hot path is a single statement.
package heartbeat

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/investigate"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

const TimerKind = "heartbeat_expire"

// OverrunTimerKind fires when a run that started has gone on longer than the
// heartbeat's max_duration without finishing.
const OverrunTimerKind = "heartbeat_overrun"

// MaxBody is how much of a ping's request body is kept as evidence.
const MaxBody = 10 * 1024

func HashToken(tok string) []byte { h := sha256.Sum256([]byte(tok)); return h[:] }

func dedupKey(id string) string { return "heartbeat:" + id }

// overrunKey is the incident key for "this job is running too long". It is
// separate from dedupKey so a slow job and a missed or failed one are distinct
// incidents.
func overrunKey(id string) string { return "heartbeat-run:" + id }

// Option customises Create.
type Option func(*options)

type options struct{ maxDuration time.Duration }

// WithMaxDuration sets the longest a run may take between its start and finish
// pings before an incident is raised. Zero means no limit.
func WithMaxDuration(d time.Duration) Option { return func(o *options) { o.maxDuration = d } }

// MaxDurationLimit is the longest max_duration accepted (seven days).
const MaxDurationLimit = 7 * 24 * time.Hour

// Create makes a heartbeat and arms its expiry timer. The ping token is
// returned once; only its hash is stored.
func Create(ctx context.Context, tx tenancy.TenantTx, serviceID, name string, interval, grace time.Duration, opts ...Option) (id, token string, err error) {
	var o options
	for _, f := range opts {
		f(&o)
	}
	if interval < 10*time.Second {
		return "", "", errors.New("heartbeat: interval must be at least 10s")
	}
	if o.maxDuration < 0 || o.maxDuration > MaxDurationLimit || (o.maxDuration > 0 && o.maxDuration < time.Second) {
		return "", "", errors.New("heartbeat: max duration must be between 1s and 7 days")
	}
	var maxSecs any
	if o.maxDuration > 0 {
		maxSecs = int(o.maxDuration.Seconds())
	}
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	token = hex.EncodeToString(b)
	err = tx.QueryRow(ctx, `INSERT INTO heartbeat (org_id, service_id, name, ping_token_hash, interval_seconds, grace_seconds, expected_by, max_duration_seconds)
	      VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6, now() + make_interval(secs => $5::int + $6::int), $7::int) RETURNING id::text`,
		tx.OrgID(), serviceID, name, HashToken(token), int(interval.Seconds()), int(grace.Seconds()), maxSecs).Scan(&id)
	if err != nil {
		return "", "", fmt.Errorf("heartbeat: create: %w", err)
	}
	_, err = timerq.Schedule(ctx, tx, timerq.Spec{Kind: TimerKind, SubjectID: id, DedupeKey: "hb:" + id,
		Delay: interval + grace})
	return id, token, err
}

// PingResult is what Ping learned.
type PingResult struct {
	Found bool
	OrgID string
}

// Ping records a ping. It resolves the open incident if the heartbeat was
// down, and raises one immediately on an explicit fail ping. body (if any) is
// kept as redacted evidence on a failure. An unknown token is not an error.
func Ping(ctx context.Context, store *tenancy.Store, eng *incident.Engine, token, kind, body string) (PingResult, error) {
	rec, ok, err := store.RecordPing(ctx, HashToken(token), kind)
	if err != nil {
		return PingResult{}, err
	}
	if !ok {
		return PingResult{}, nil
	}
	org, hb, svc, wasDown := rec.OrgID, rec.HeartbeatID, rec.ServiceID, rec.WasDown
	res := PingResult{Found: true, OrgID: org}
	// A run that began is now watched for overrunning. Only heartbeats with a
	// limit pay for the extra transaction.
	if kind == "start" && rec.MaxDuration > 0 {
		return res, store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
			_, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: OverrunTimerKind, SubjectID: hb, DedupeKey: "hbrun:" + hb, Delay: rec.MaxDuration})
			return err
		})
	}
	// A finished run (either way) ends any "running too long" incident.
	resolveOverrun := func(tx tenancy.TenantTx) error {
		if !rec.WasOverrun {
			return nil
		}
		_, err := eng.Ingest(ctx, tx, svc, incident.AlertIn{Action: "resolve", Source: "heartbeat", DedupKey: overrunKey(hb)})
		return err
	}
	if kind == "fail" {
		return res, store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
			if err := resolveOverrun(tx); err != nil {
				return err
			}
			r, err := eng.Ingest(ctx, tx, svc, incident.AlertIn{Action: "trigger", Source: "heartbeat", DedupKey: dedupKey(hb),
				Severity: "critical", Summary: "Heartbeat reported failure: " + name(ctx, tx, hb)})
			if err != nil || body == "" || r.IncidentID == "" {
				return err
			}
			_, err = investigate.CaptureText(ctx, tx, r.IncidentID, "heartbeat_body", body, MaxBody)
			return err
		})
	}
	if kind == "success" && (wasDown || rec.WasOverrun) {
		return res, store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
			if err := resolveOverrun(tx); err != nil {
				return err
			}
			if !wasDown {
				return nil
			}
			_, err := eng.Ingest(ctx, tx, svc, incident.AlertIn{Action: "resolve", Source: "heartbeat", DedupKey: dedupKey(hb)})
			return err
		})
	}
	return res, nil
}

func name(ctx context.Context, tx tenancy.TenantTx, id string) string {
	var n string
	_ = tx.QueryRow(ctx, `SELECT name FROM heartbeat WHERE id = $1::uuid`, id).Scan(&n)
	return n
}

// Handler returns the timer handler that fires at a heartbeat's deadline.
// If a ping moved the deadline, it re-arms for the new one; otherwise it
// marks the heartbeat down and raises an incident once.
func Handler(eng *incident.Engine) timerq.Handler {
	return func(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
		var svc, nm string
		var state string
		var overdue, paused bool
		var wait float64
		err := h.Tx.QueryRow(ctx, `SELECT service_id::text, name, state, expected_by <= now(),
		        greatest(extract(epoch FROM expected_by - now()), 0)::float8, paused_by_archive FROM heartbeat WHERE id = $1::uuid FOR UPDATE`,
			h.Timer.SubjectID).Scan(&svc, &nm, &state, &overdue, &wait, &paused)
		if errors.Is(err, pgx.ErrNoRows) {
			return timerq.Done, nil // deleted
		}
		if err != nil {
			return timerq.Done, err
		}
		if paused { // the service is archived: nothing is expected, nothing alerts
			return timerq.RescheduleAfter(time.Minute), nil
		}
		if !overdue {
			return timerq.RescheduleAfter(time.Duration(wait*float64(time.Second)) + 200*time.Millisecond), nil
		}
		if busy, err := pingOverloaded(ctx, h); err != nil {
			return timerq.Done, err
		} else if busy {
			return timerq.RescheduleAfter(10 * time.Second), nil
		}
		if state != "down" {
			if _, err := h.Tx.Exec(ctx, `UPDATE heartbeat SET state = 'down' WHERE id = $1::uuid`, h.Timer.SubjectID); err != nil {
				return timerq.Done, err
			}
			detail, _ := json.Marshal(map[string]any{"heartbeat": nm})
			if _, err := eng.Ingest(ctx, h.Tx, svc, incident.AlertIn{Action: "trigger", Source: "heartbeat", DedupKey: dedupKey(h.Timer.SubjectID),
				Severity: "critical", Summary: "Heartbeat missed: " + nm, Payload: detail}); err != nil {
				return timerq.Done, err
			}
		}
		// Stay armed: after recovery the next miss must fire again. Check once per
		// interval-ish; the row's expected_by moves on each ping.
		return timerq.RescheduleAfter(time.Minute), nil
	}
}

// OverrunHandler fires at start + max_duration for a run. A stale timer (the
// run it was set for already finished, or a newer run began) never alerts on
// its own: it re-reads the row and either finishes or re-arms for the real
// deadline of the run that is going now.
func OverrunHandler(eng *incident.Engine) timerq.Handler {
	return func(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
		var svc, nm string
		var status *string
		var max *int
		var due bool
		var wait float64
		err := h.Tx.QueryRow(ctx, `SELECT service_id::text, name, last_status, max_duration_seconds,
		        coalesce(last_start_at + make_interval(secs => max_duration_seconds) <= now(), false),
		        greatest(coalesce(extract(epoch FROM last_start_at + make_interval(secs => max_duration_seconds) - now()), 0), 0)::float8
		      FROM heartbeat WHERE id = $1::uuid FOR UPDATE`, h.Timer.SubjectID).Scan(&svc, &nm, &status, &max, &due, &wait)
		if errors.Is(err, pgx.ErrNoRows) {
			return timerq.Done, nil // deleted
		}
		if err != nil {
			return timerq.Done, err
		}
		if max == nil || status == nil || *status != "start" {
			return timerq.Done, nil // limit removed, or the run finished in time
		}
		if !due {
			return timerq.RescheduleAfter(time.Duration(wait*float64(time.Second)) + 200*time.Millisecond), nil
		}
		if busy, err := pingOverloaded(ctx, h); err != nil {
			return timerq.Done, err
		} else if busy {
			return timerq.RescheduleAfter(10 * time.Second), nil
		}
		// No "already raised" shortcut: the incident key de-duplicates while an
		// incident is open, and if someone resolved it by hand while the job stayed
		// hung, the next overrun must be able to open a new one.
		if _, err := h.Tx.Exec(ctx, `UPDATE heartbeat SET overrun = true WHERE id = $1::uuid`, h.Timer.SubjectID); err != nil {
			return timerq.Done, err
		}
		detail, _ := json.Marshal(map[string]any{"heartbeat": nm, "max_duration_seconds": *max})
		_, err = eng.Ingest(ctx, h.Tx, svc, incident.AlertIn{Action: "trigger", Source: "heartbeat", DedupKey: overrunKey(h.Timer.SubjectID),
			Severity: "critical", Summary: fmt.Sprintf("Job still running after %s: %s", time.Duration(*max)*time.Second, nm), Payload: detail})
		return timerq.Done, err
	}
}

// Recheck after locking the heartbeat. A concurrent ping may have advanced
// the deadline while this timer waited, or signalled a slow write.
func pingOverloaded(ctx context.Context, h timerq.Handle) (bool, error) {
	var busy bool
	err := h.Tx.QueryRow(ctx, "SELECT ping_overloaded()").Scan(&busy)
	return busy, err
}
