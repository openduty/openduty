// Package investigate collects structured evidence about an incident and
// persists it (redacted) with its own retention. Investigators never call an
// LLM: collection is deterministic, and inference (if enabled) only explains
// what was collected.
package investigate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/redact"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

// Timer kinds.
const TimerEvidenceExpiry = "evidence_expire"

// Incident is the read-only view investigators receive.
type Incident struct {
	ID, ServiceID, Title, Source, State string
	Fingerprint                         []byte
}

// ErrNothing is returned by Collect when there is nothing worth recording.
var ErrNothing = errors.New("investigate: nothing to record")

// Evidence is what an investigator produced.
type Evidence struct {
	Body    any    // JSON-serialisable; redacted before persistence
	Summary string // one line, shown on the timeline and in follow-up notifications
}

// Investigator gathers evidence. Collect may query the tenant's data through
// tx but must not mutate it and must not call an LLM.
type Investigator interface {
	Name() string
	Applies(inc Incident) bool
	Collect(ctx context.Context, tx tenancy.TenantTx, inc Incident) (Evidence, error)
}

// Capture persists evidence after redaction, with the org's retention policy.
func Capture(ctx context.Context, tx tenancy.TenantTx, incidentID, investigator string, body any) (string, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return "", fmt.Errorf("evidence body: %w", err)
	}
	clean := redact.JSON(raw) // before persistence, always
	var id string
	err = tx.QueryRow(ctx, `INSERT INTO evidence (org_id, incident_id, investigator, expires_at, body_json, redacted)
	      SELECT $1::uuid, $2::uuid, $3, now() + make_interval(days => o.evidence_retention_days), $4::jsonb, true
	        FROM org o WHERE o.id = $1::uuid RETURNING id::text`, tx.OrgID(), incidentID, investigator, clean).Scan(&id)
	if err != nil {
		return "", err
	}
	return id, EnsureExpiryJob(ctx, tx) // idempotent: one job per org
}

// CaptureText stores a bounded, redacted text body (for example the first
// 10 KB of a heartbeat's request body).
func CaptureText(ctx context.Context, tx tenancy.TenantTx, incidentID, investigator, text string, maxBytes int) (string, error) {
	return Capture(ctx, tx, incidentID, investigator, map[string]any{"text": redact.Truncate(text, maxBytes)})
}

// NewEnricher returns the timer handler that runs applicable investigators for
// an incident. It is asynchronous, additive and best-effort: a failing
// investigator is noted on the timeline and never blocks or fails paging.
func NewEnricher(invs []Investigator) timerq.Handler {
	return func(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
		var inc Incident
		err := h.Tx.QueryRow(ctx, `SELECT id::text, service_id::text, title, source, state, fingerprint FROM incident WHERE id = $1::uuid`,
			h.Timer.SubjectID).Scan(&inc.ID, &inc.ServiceID, &inc.Title, &inc.Source, &inc.State, &inc.Fingerprint)
		if err != nil {
			return timerq.Done, nil // incident gone: nothing to enrich
		}
		var only struct {
			External bool `json:"external_only"`
		}
		_ = json.Unmarshal(h.Timer.Payload, &only) // set by an agent escalation step: only the outside investigator runs
		var summaries []string
		for _, inv := range invs {
			if !inv.Applies(inc) || (only.External && !strings.HasPrefix(inv.Name(), "external")) {
				continue
			}
			// Each investigator runs in a savepoint so one failure cannot
			// poison the transaction for the others.
			ev, err := collectIsolated(ctx, h.Tx, inv, inc)
			if errors.Is(err, ErrNothing) {
				continue
			}
			if err != nil {
				_ = timeline(ctx, h.Tx, inc.ID, "enrichment_failed", map[string]any{"investigator": inv.Name(), "error": redact.String(err.Error())})
				continue
			}
			if _, err := Capture(ctx, h.Tx, inc.ID, inv.Name(), ev.Body); err != nil {
				return timerq.Done, err
			}
			if ev.Summary != "" {
				summaries = append(summaries, redact.String(ev.Summary))
			}
		}
		if len(summaries) > 0 {
			return timerq.Done, timeline(ctx, h.Tx, inc.ID, "enrichment", map[string]any{"summary": join(summaries)})
		}
		return timerq.Done, nil
	}
}

func join(s []string) string {
	out := ""
	for i, x := range s {
		if i > 0 {
			out += " | "
		}
		out += x
	}
	return out
}

func collectIsolated(ctx context.Context, tx tenancy.TenantTx, inv Investigator, inc Incident) (ev Evidence, err error) {
	if _, e := tx.Exec(ctx, `SAVEPOINT inv`); e != nil {
		return ev, e
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("investigator panicked: %v", r)
		}
		if err != nil && !errors.Is(err, ErrNothing) {
			_, _ = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT inv`)
		}
		_, _ = tx.Exec(ctx, `RELEASE SAVEPOINT inv`)
	}()
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return inv.Collect(cctx, tx, inc)
}

func timeline(ctx context.Context, tx tenancy.TenantTx, incidentID, kind string, detail any) error {
	b, _ := json.Marshal(detail)
	_, err := tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, detail_json)
	                         VALUES ($1::uuid, $2::uuid, $3, 'enrichment', $4::jsonb)`, tx.OrgID(), incidentID, kind, b)
	return err
}

// ExpireHandler deletes evidence past its expires_at for the org and re-arms.
func ExpireHandler(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
	if _, err := h.Tx.Exec(ctx, `DELETE FROM evidence WHERE expires_at <= now()`); err != nil {
		return timerq.Done, err
	}
	return timerq.RescheduleAfter(time.Hour), nil
}

// EnsureExpiryJob arms the per-org evidence expiry job (idempotent).
func EnsureExpiryJob(ctx context.Context, tx tenancy.TenantTx) error {
	_, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: TimerEvidenceExpiry, DedupeKey: TimerEvidenceExpiry, Delay: time.Hour})
	return err
}
