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

// MaxBody is how much of a ping's request body is kept as evidence.
const MaxBody = 10 * 1024

func HashToken(tok string) []byte { h := sha256.Sum256([]byte(tok)); return h[:] }

func dedupKey(id string) string { return "heartbeat:" + id }

// Create makes a heartbeat and arms its expiry timer. The ping token is
// returned once; only its hash is stored.
func Create(ctx context.Context, tx tenancy.TenantTx, serviceID, name string, interval, grace time.Duration) (id, token string, err error) {
	if interval < 10*time.Second {
		return "", "", errors.New("heartbeat: interval must be at least 10s")
	}
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	token = hex.EncodeToString(b)
	err = tx.QueryRow(ctx, `INSERT INTO heartbeat (org_id, service_id, name, ping_token_hash, interval_seconds, grace_seconds, expected_by)
	      VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6, now() + make_interval(secs => $5::int + $6::int)) RETURNING id::text`,
		tx.OrgID(), serviceID, name, HashToken(token), int(interval.Seconds()), int(grace.Seconds())).Scan(&id)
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
	if kind == "fail" {
		return res, store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
			r, err := eng.Ingest(ctx, tx, svc, incident.AlertIn{Action: "trigger", Source: "heartbeat", DedupKey: dedupKey(hb),
				Severity: "critical", Summary: "Heartbeat reported failure: " + name(ctx, tx, hb)})
			if err != nil || body == "" || r.IncidentID == "" {
				return err
			}
			_, err = investigate.CaptureText(ctx, tx, r.IncidentID, "heartbeat_body", body, MaxBody)
			return err
		})
	}
	if wasDown && kind == "success" {
		return res, store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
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
		var overdue bool
		var wait float64
		err := h.Tx.QueryRow(ctx, `SELECT service_id::text, name, state, expected_by <= now(),
		        greatest(extract(epoch FROM expected_by - now()), 0)::float8 FROM heartbeat WHERE id = $1::uuid`,
			h.Timer.SubjectID).Scan(&svc, &nm, &state, &overdue, &wait)
		if errors.Is(err, pgx.ErrNoRows) {
			return timerq.Done, nil // deleted
		}
		if err != nil {
			return timerq.Done, err
		}
		if !overdue {
			return timerq.RescheduleAfter(time.Duration(wait*float64(time.Second)) + 200*time.Millisecond), nil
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
