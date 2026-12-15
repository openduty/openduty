package incident

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/tenancy"
)

// Route replaces pending escalation work under the same lock as timer handlers.
// Removing even leased timers fences stale handlers at the lease-token check.
func (e *Engine) Route(ctx context.Context, tx tenancy.TenantTx, id, actor, request, kind, target string) error {
	r, err := lockIncident(ctx, tx, id)
	if err != nil {
		return err
	}
	var round int
	var duplicate, conflict bool
	// Automatic rounds are nonnegative. Reserve space for up to 50 repeats
	// after each manual action without reusing a prior notification key.
	err = tx.QueryRow(ctx, `SELECT -100*(count(*)+1),
 count(*) FILTER(WHERE actor=$2 AND detail_json->>'request_id'=$3)>0,
 count(*) FILTER(WHERE actor=$2 AND detail_json->>'request_id'=$3 AND
 (detail_json->>'kind',detail_json->>'target_id') IS DISTINCT FROM ($4::text,$5::text))>0
 FROM incident_event WHERE incident_id=$1 AND kind='manual_route'`, id, actor, request, kind, target).Scan(&round, &duplicate, &conflict)
	if err != nil {
		return err
	}
	if conflict {
		return fmt.Errorf("%w: request ID already used", ErrInvalidState)
	}
	if duplicate {
		return nil
	}
	if r.State != "triggered" && r.State != "acknowledged" {
		return ErrInvalidState
	}
	if _, held, err := mergeHold(ctx, tx, id); err != nil {
		return err
	} else if held {
		return fmt.Errorf("%w: incident is merged", ErrInvalidState)
	}
	from := r.CurrentStep + 1
	switch kind {
	case "policy":
		from = 0
		r.PolicyID = target
		err = tx.QueryRow(ctx, "SELECT repeat_count FROM escalation_policy WHERE id=$1 FOR SHARE", target).Scan(&r.RepeatRemaining)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
	case "user":
		from = 0
		role, err := tx.RoleOf(ctx, target)
		if err != nil {
			return err
		}
		if !tenancy.Can(role, tenancy.ActionRespond) {
			return ErrNotFound
		}
		plan, err := tx.EffectivePlan(ctx, target)
		if err != nil {
			return err
		}
		if len(plan) == 0 {
			return fmt.Errorf("%w: responder has no notification plan", ErrInvalidState)
		}
	case "next":
	default:
		return ErrInvalidState
	}
	st, err := stepAtOrAfter(ctx, tx, r.PolicyID, from)
	if err != nil {
		return err
	}
	if st == nil {
		return fmt.Errorf("%w: no further escalation step", ErrInvalidState)
	}
	if _, err = tx.Exec(ctx, "DELETE FROM timer WHERE subject_id=$1 AND kind IN ('escalate','ack_expire')", id); err != nil {
		return err
	}
	n, err := e.cancelPending(ctx, tx, id)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE incident SET state='triggered',acked_by=NULL,acked_at=NULL,ack_expires_at=NULL,
 escalation_policy_id=$2,repeat_remaining=$3,current_step=$4 WHERE id=$1`, id, r.PolicyID, r.RepeatRemaining, from-1); err != nil {
		return err
	}
	if err = addEvent(ctx, tx, id, "manual_route", actor, map[string]any{"kind": kind, "target_id": target, "request_id": request, "cancelled_notifications": n}); err != nil {
		return err
	}
	var delay time.Duration
	if kind == "user" {
		if err = e.runStep(ctx, tx, r, &step{Index: -1, Kind: "user", Target: target}, round); err != nil {
			return err
		}
		delay = 5 * time.Minute
	}
	return e.scheduleStep(ctx, tx, id, st.Index, round, delay)
}

// BulkItem never renews an existing acknowledgement on a retry.
func (e *Engine) BulkItem(ctx context.Context, tx tenancy.TenantTx, id, uid, actor, action string) (string, error) {
	r, err := lockIncident(ctx, tx, id)
	if errors.Is(err, ErrNotFound) {
		return "not_found", nil
	}
	if err != nil {
		return "", err
	}
	if r.State != "triggered" && !(r.State == "acknowledged" && action == "resolve") {
		return "unchanged", nil
	}
	if action == "ack" {
		return "acknowledged", e.Ack(ctx, tx, id, uid, actor)
	}
	return "resolved", e.Resolve(ctx, tx, id, uid, actor, "")
}
