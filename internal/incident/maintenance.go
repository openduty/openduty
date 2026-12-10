package incident

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/maintenance"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

// TimerMaintRelease fires when a window ends, to promote anything still held.
const TimerMaintRelease = "maintenance_release"

type activeWindow struct {
	ID, Name string
	Until    time.Time
}

// windowFor returns the maintenance window in effect for a service, if any.
// If several overlap, the one ending last wins, so a held incident is released
// only when every overlapping window has ended. Time is the database clock.
func windowFor(ctx context.Context, tx tenancy.TenantTx, serviceID string) (activeWindow, bool, error) {
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return activeWindow{}, false, err
	}
	rows, err := tx.Query(ctx, `SELECT id::text, name, starts_at, ends_at, recurrence, repeat_until, timezone
	    FROM maintenance_window
	   WHERE cancelled_at IS NULL AND (service_id IS NULL OR service_id = $1::uuid) AND starts_at <= now()`, serviceID)
	if err != nil {
		return activeWindow{}, false, err
	}
	defer rows.Close()
	var best activeWindow
	found := false
	for rows.Next() {
		var id, name, rec, zone string
		var w maintenance.Window
		if err := rows.Scan(&id, &name, &w.Start, &w.End, &rec, &w.Until, &zone); err != nil {
			return activeWindow{}, false, err
		}
		w.Recurrence, w.Zone = rec, zone
		if end, ok := w.ActiveAt(now); ok && (!found || end.After(best.Until)) {
			best, found = activeWindow{ID: id, Name: name, Until: end}, true
		}
	}
	return best, found, rows.Err()
}

// hold records an incident that opened during maintenance. It is deduplicated
// like any other (the same alert joins it, a resolve closes it) but nobody is
// paged and no escalation is armed. A timer promotes it when the window ends.
func (e *Engine) hold(ctx context.Context, tx tenancy.TenantTx, serviceID string, fp []byte, a AlertIn, res Result,
	w activeWindow, policyID string, repeat int, urgency, severity, title string) (Result, error) {
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO incident (org_id, service_id, fingerprint, title, source, severity, state, urgency, escalation_policy_id, repeat_remaining)
	                        VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6,'maintenance',$7,$8::uuid,$9)
	                        ON CONFLICT (org_id, fingerprint) WHERE state IN ('triggered','acknowledged','maintenance') DO NOTHING
	                        RETURNING id::text`,
		tx.OrgID(), serviceID, fp, title, a.Source, severity, urgency, policyID, repeat).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		oid, ok, ferr := findOpen(ctx, tx, fp)
		if ferr != nil || !ok {
			return res, fmt.Errorf("incident: dedup race: %v", ferr)
		}
		if err := e.recordAlert(ctx, tx, serviceID, fp, a, oid); err != nil {
			return res, err
		}
		res.IncidentID, res.Status = oid, "deduped"
		return res, addEvent(ctx, tx, oid, "alert_appended", a.Source, map[string]any{"summary": a.Summary})
	}
	if err != nil {
		return res, err
	}
	if err := e.recordAlert(ctx, tx, serviceID, fp, a, id); err != nil {
		return res, err
	}
	if err := addEvent(ctx, tx, id, "held", a.Source, map[string]any{"summary": a.Summary, "dedup_key": a.DedupKey,
		"reason": "maintenance", "window": w.Name, "until": w.Until}); err != nil {
		return res, err
	}
	if _, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: TimerMaintRelease, SubjectID: id,
		DueAt: w.Until, MaxAttempts: 5, DedupeKey: "maint:" + id}); err != nil {
		return res, err
	}
	res.IncidentID, res.Status = id, "held"
	return res, nil
}

// handleMaintRelease promotes a held incident once no window covers its service
// any more. If a window was extended or another one began, it waits again.
func (e *Engine) handleMaintRelease(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
	r, err := lockIncident(ctx, h.Tx, h.Timer.SubjectID)
	if errors.Is(err, ErrNotFound) {
		return timerq.Done, nil
	}
	if err != nil {
		return timerq.Done, err
	}
	if r.State != "maintenance" { // resolved during the window, or already promoted
		return timerq.Done, nil
	}
	if w, ok, err := windowFor(ctx, h.Tx, r.ServiceID); err != nil {
		return timerq.Done, err
	} else if ok {
		return timerq.RescheduleAt(w.Until), nil
	}
	return timerq.Done, e.promote(ctx, h.Tx, r, "window ended")
}

// promote turns a held incident into a normal one: it keeps its original
// trigger time and starts the escalation policy from the top.
func (e *Engine) promote(ctx context.Context, tx tenancy.TenantTx, r incidentRow, why string) error {
	if _, err := tx.Exec(ctx, `UPDATE incident SET state = 'triggered' WHERE id = $1::uuid AND state = 'maintenance'`, r.ID); err != nil {
		return err
	}
	if err := addEvent(ctx, tx, r.ID, "maintenance_ended", "system", map[string]any{"still_open": true, "why": why}); err != nil {
		return err
	}
	if err := e.armFirstStep(ctx, tx, r.ID, r.PolicyID, 0); err != nil {
		return err
	}
	if e.Enrich != nil {
		if _, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: TimerEnrich, SubjectID: r.ID, Delay: time.Second,
			MaxAttempts: 2, DedupeKey: "enrich:" + r.ID}); err != nil {
			return err
		}
	}
	return nil
}

// ReleaseHeld promotes every held incident whose service is no longer covered
// by a window. Call it after a window is cancelled or shortened, so people are
// paged now rather than when the old end time arrives. It returns how many were promoted.
func (e *Engine) ReleaseHeld(ctx context.Context, tx tenancy.TenantTx) (int, error) {
	rows, err := tx.Query(ctx, `SELECT id::text FROM incident WHERE state = 'maintenance'`)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	n := 0
	for _, id := range ids {
		r, err := lockIncident(ctx, tx, id)
		if err != nil || r.State != "maintenance" {
			continue
		}
		if _, covered, err := windowFor(ctx, tx, r.ServiceID); err != nil {
			return n, err
		} else if covered {
			continue
		}
		if err := e.promote(ctx, tx, r, "window cancelled or shortened"); err != nil {
			return n, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM timer WHERE kind = $1 AND subject_id = $2::uuid`, TimerMaintRelease, id); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
