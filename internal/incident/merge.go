package incident

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

// Merging: a person decides that one open incident (the child) is covered by another (the primary), so one page
// serves both. What it does, and only this: while the primary is open, the child's further escalation steps wait.
// It never resolves, acknowledges or edits either incident, never recalls a notification already sent or queued, and
// never reaches across organizations. The wait ends, and the child's steps run again, the moment the primary
// resolves or the person undoes the merge, so a merge cannot hide the child once the primary is gone.

// ErrMerge is returned with a reason when a merge is refused.
var ErrMerge = errors.New("incident: cannot merge")

func refuse(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrMerge, fmt.Sprintf(format, a...))
}

// mergeHoldRecheck is how long a held step waits before looking again. Normally a release pulls the step forward
// immediately; this only bounds the delay if a release raced with a step already being processed.
const mergeHoldRecheck = 60 * time.Second

func open(state string) bool { return state == "triggered" || state == "acknowledged" }

// Merge makes child covered by primary. Both must be open; the primary must not itself be merged and the child must
// not have anything merged into it; and the primary must be at least as urgent as the child, so a merge never
// lowers urgency.
func (e *Engine) Merge(ctx context.Context, tx tenancy.TenantTx, childID, primaryID, userID, actor string) error {
	if childID == primaryID {
		return refuse("an incident cannot be merged into itself")
	}
	// Lock in id order so two merges at once cannot deadlock.
	first, second := childID, primaryID
	if second < first {
		first, second = second, first
	}
	a, err := lockIncident(ctx, tx, first)
	if err != nil {
		return err
	}
	b, err := lockIncident(ctx, tx, second)
	if err != nil {
		return err
	}
	child, primary := a, b
	if a.ID == primaryID {
		child, primary = b, a
	}
	if !open(child.State) {
		return refuse("only an open incident can be merged (this one is %s)", child.State)
	}
	if !open(primary.State) {
		return refuse("the incident to merge into is %s, so it would not be paging", primary.State)
	}
	if child.Urgency == "high" && primary.Urgency == "low" {
		return refuse("the other incident is low urgency; merging would lower this one's urgency")
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM incident_merge WHERE child_id = $1::uuid`, primary.ID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return refuse("the incident to merge into is itself merged into another; merge into that one instead")
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM incident_merge WHERE primary_id = $1::uuid`, child.ID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return refuse("other incidents are merged into this one; undo those first")
	}
	var by any
	if userID != "" {
		by = userID
	}
	_, err = tx.Exec(ctx, `INSERT INTO incident_merge (org_id, child_id, primary_id, merged_by) VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid)
	                          ON CONFLICT (org_id, child_id) DO UPDATE SET primary_id = EXCLUDED.primary_id, merged_by = EXCLUDED.merged_by, merged_at = now()`,
		tx.OrgID(), child.ID, primary.ID, by)
	if err != nil {
		return err
	}
	if err := addEvent(ctx, tx, child.ID, "merged_into", actor, map[string]any{"incident_id": primary.ID, "title": primary.Title,
		"note": "further escalation waits while that incident is open"}); err != nil {
		return err
	}
	return addEvent(ctx, tx, primary.ID, "merge_received", actor, map[string]any{"incident_id": child.ID, "title": child.Title})
}

// Unmerge undoes a merge and lets the child's escalation steps run now. It reports whether the incident was merged.
func (e *Engine) Unmerge(ctx context.Context, tx tenancy.TenantTx, childID, actor string) (bool, error) {
	var primaryID string
	err := tx.QueryRow(ctx, `DELETE FROM incident_merge WHERE child_id = $1::uuid RETURNING primary_id::text`, childID).Scan(&primaryID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := addEvent(ctx, tx, childID, "unmerged", actor, map[string]any{"incident_id": primaryID}); err != nil {
		return true, err
	}
	if err := addEvent(ctx, tx, primaryID, "merge_removed", actor, map[string]any{"incident_id": childID}); err != nil {
		return true, err
	}
	return true, e.runNow(ctx, tx, childID)
}

// runNow pulls the incident's waiting escalation steps forward so they run at the next timer sweep.
func (e *Engine) runNow(ctx context.Context, tx tenancy.TenantTx, incidentID string) error {
	_, err := tx.Exec(ctx, `UPDATE timer SET due_at = now() WHERE kind = $1 AND subject_id = $2::uuid AND due_at > now()
	                         AND (claimed_until IS NULL OR claimed_until < now())`, TimerEscalate, incidentID)
	return err
}

// mergeHold reports the open incident that currently covers this one, if any.
func mergeHold(ctx context.Context, tx tenancy.TenantTx, incidentID string) (primaryID string, held bool, err error) {
	err = tx.QueryRow(ctx, `SELECT p.id::text FROM incident_merge m JOIN incident p ON p.org_id = m.org_id AND p.id = m.primary_id
	                         WHERE m.child_id = $1::uuid AND p.state IN ('triggered','acknowledged')`, incidentID).Scan(&primaryID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return primaryID, err == nil, err
}

// releaseMerged is called when an incident resolves. Incidents merged into it page again, and the merge it was
// itself part of (as a child) is dropped, since there is nothing left to cover.
func (e *Engine) releaseMerged(ctx context.Context, tx tenancy.TenantTx, resolvedID string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM incident_merge WHERE child_id = $1::uuid`, resolvedID); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `DELETE FROM incident_merge WHERE primary_id = $1::uuid RETURNING child_id::text`, resolvedID)
	if err != nil {
		return err
	}
	var kids []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			rows.Close()
			return err
		}
		kids = append(kids, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range kids {
		if err := addEvent(ctx, tx, c, "merge_released", "system", map[string]any{"incident_id": resolvedID,
			"note": "the incident it was merged into resolved; escalation resumes"}); err != nil {
			return err
		}
		if err := e.runNow(ctx, tx, c); err != nil {
			return err
		}
	}
	return nil
}

// holdStep is the choke point in the escalation timer: a merged incident's step waits, and is looked at again soon.
func holdStep(ctx context.Context, tx tenancy.TenantTx, r incidentRow) (timerq.Outcome, bool, error) {
	if _, held, err := mergeHold(ctx, tx, r.ID); err != nil || !held {
		return timerq.Done, false, err
	}
	return timerq.RescheduleAfter(mergeHoldRecheck), true, nil
}
