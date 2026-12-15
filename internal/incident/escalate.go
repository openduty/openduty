package incident

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/schedule"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

type step struct {
	Index, Delay          int
	Kind, Target, Routing string
	Additional            []schedule.Target
}

// stepAtOrAfter returns the first step with step_index >= from. Using an
// ordered "next index" instead of current+1 means live edits to a policy can
// never strand an in-flight incident.
func stepAtOrAfter(ctx context.Context, tx tenancy.TenantTx, policyID string, from int) (*step, error) {
	var s step
	err := tx.QueryRow(ctx, `SELECT step_index, delay_seconds, target_kind, target_id::text, additional_targets,routing FROM escalation_step
	                          WHERE policy_id = $1::uuid AND step_index >= $2 ORDER BY step_index LIMIT 1`,
		policyID, from).Scan(&s.Index, &s.Delay, &s.Kind, &s.Target, &s.Additional, &s.Routing)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &s, err
}

func (e *Engine) handleEscalate(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
	var p stepPayload
	if err := json.Unmarshal(h.Timer.Payload, &p); err != nil {
		return timerq.Done, err
	}
	r, err := lockIncident(ctx, h.Tx, h.Timer.SubjectID)
	if errors.Is(err, ErrNotFound) {
		return timerq.Done, nil
	}
	if err != nil {
		return timerq.Done, err
	}
	if r.State != "triggered" { // acknowledged, resolved or suppressed since: nothing to do
		return timerq.Done, nil
	}
	if out, held, err := holdStep(ctx, h.Tx, r); err != nil || held { // merged under an open incident: wait
		return out, err
	}
	if p.Exhausted {
		return timerq.Done, e.raiseExhausted(ctx, h.Tx, r)
	}
	st, err := stepAtOrAfter(ctx, h.Tx, r.PolicyID, p.Step)
	if err != nil {
		return timerq.Done, err
	}
	if st == nil { // the policy lost its later steps while this was in flight
		return timerq.Done, e.afterLastStep(ctx, h.Tx, r, p.Round, 0)
	}
	if err := e.runStep(ctx, h.Tx, r, st, p.Round); err != nil {
		return timerq.Done, err
	}
	next, err := stepAtOrAfter(ctx, h.Tx, r.PolicyID, st.Index+1)
	if err != nil {
		return timerq.Done, err
	}
	if next != nil {
		return timerq.Done, e.scheduleStep(ctx, h.Tx, r.ID, next.Index, p.Round, time.Duration(next.Delay)*time.Second)
	}
	return timerq.Done, e.afterLastStep(ctx, h.Tx, r, p.Round, st.Delay)
}

// afterLastStep either repeats the policy or, once repeats are used up, waits
// out a final response window and then raises "escalation exhausted".
func (e *Engine) afterLastStep(ctx context.Context, tx tenancy.TenantTx, r incidentRow, round, lastDelay int) error {
	wait := time.Duration(lastDelay) * time.Second
	if wait < time.Minute {
		wait = 5 * time.Minute
	}
	if r.RepeatRemaining > 0 {
		first, err := stepAtOrAfter(ctx, tx, r.PolicyID, 0)
		if err != nil || first == nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE incident SET repeat_remaining = repeat_remaining - 1, current_step = -1 WHERE id = $1::uuid`, r.ID); err != nil {
			return err
		}
		if err := addEvent(ctx, tx, r.ID, "policy_repeat", "system", map[string]any{"remaining": r.RepeatRemaining - 1}); err != nil {
			return err
		}
		return e.scheduleStep(ctx, tx, r.ID, first.Index, round+1, wait)
	}
	_, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: TimerEscalate, SubjectID: r.ID,
		Payload: stepPayload{Exhausted: true, Round: round}, Delay: wait,
		DedupeKey: fmt.Sprintf("exh:%s:%d", r.ID, round)})
	return err
}

func (e *Engine) runStep(ctx context.Context, tx tenancy.TenantTx, r incidentRow, st *step, round int) error {
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil { // database clock
		return err
	}
	if st.Kind == "agent" {
		return e.runAgentStep(ctx, tx, r, st, round)
	}
	targets := append([]schedule.Target{{Kind: st.Kind, ID: st.Target}}, st.Additional...)
	users, gaps, channels, err := schedule.ResolveTargets(ctx, tx, targets, now)
	if err != nil {
		return err
	}
	for _, gap := range gaps {
		if err := addEvent(ctx, tx, r.ID, "no_oncall", "system", map[string]any{"step": st.Index, "schedule": gap}); err != nil {
			return err
		}
	}
	if st.Index != tenancy.AdditionalResponderStep {
		if _, err := tx.Exec(ctx, `UPDATE incident SET current_step = $2 WHERE id = $1::uuid`, r.ID, st.Index); err != nil {
			return err
		}
	}
	// Resolve and deduplicate schedules first. Only responders with a plan
	// consume a turn. Cursor movement and notification insertion commit together.
	plans := make(map[string][]tenancy.PlanStep, len(users))
	eligible := make([]string, 0, len(users))
	for _, u := range users {
		plan, err := tx.EffectivePlan(ctx, u)
		if err != nil {
			return err
		}
		// A rule applies to incidents of its own urgency; if none match, fall
		// back to all of the user's rules rather than paging nobody.
		var use []tenancy.PlanStep
		for _, p := range plan {
			if p.Urgency == r.Urgency {
				use = append(use, p)
			}
		}
		if len(use) == 0 {
			use = plan
		}
		if len(use) == 0 {
			if st.Index < 0 {
				return fmt.Errorf("%w: responder has no notification plan", ErrInvalidState)
			}
			if err := addEvent(ctx, tx, r.ID, "no_notification_plan", "system", map[string]any{"user": u, "step": st.Index}); err != nil {
				return err
			}
			continue
		}
		plans[u] = use
		eligible = append(eligible, u)
	}
	if st.Routing == "round_robin" && len(eligible) > 0 {
		var turn int64
		if err := tx.QueryRow(ctx, `UPDATE escalation_step SET assignment_count=assignment_count+1
 WHERE policy_id=$1 AND step_index=$2 AND routing='round_robin' AND target_id=$3 AND target_kind=$4 AND additional_targets=$5::jsonb
 RETURNING assignment_count-1`, r.PolicyID, st.Index, st.Target, st.Kind, st.Additional).Scan(&turn); err != nil {
			return err
		}
		eligible = []string{eligible[turn%int64(len(eligible))]}
	}
	for _, channel := range channels {
		key := fmt.Sprintf("%s:%d:channel:%s:%d", r.ID, st.Index, channel, round)
		if _, err := tx.Exec(ctx, `INSERT INTO notification(org_id,incident_id,kind,subject,urgency,step_index,idempotency_key,send_after)
 VALUES($1,$2,'slack',$3,$4,$5,$6,now()) ON CONFLICT(org_id,idempotency_key) DO NOTHING`,
			tx.OrgID(), r.ID, channel, r.Urgency, st.Index, key); err != nil {
			return err
		}
	}
	for _, u := range eligible {
		for _, p := range plans[u] {
			key := fmt.Sprintf("%s:%d:%s:%s:%d", r.ID, st.Index, u, p.RuleID, round)
			if _, err := tx.Exec(ctx, `INSERT INTO notification (org_id, incident_id, user_id, notification_rule_id, contact_method_id,
			                                  kind, urgency, step_index, idempotency_key, send_after)
			                           VALUES ($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::uuid,$6,$7,$8,$9, now() + make_interval(secs => $10::float8))
			                           ON CONFLICT (org_id, idempotency_key) DO NOTHING`,
				tx.OrgID(), r.ID, u, p.RuleID, p.ContactMethodID, p.Kind, p.Urgency, st.Index, key,
				float64(p.DelaySeconds)); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(ctx, `SELECT pg_notify('notification_due', '')`); err != nil {
		return err
	}
	if st.Index == tenancy.AdditionalResponderStep {
		return nil
	}
	return addEvent(ctx, tx, r.ID, "escalated", "system", map[string]any{"step": st.Index, "round": round, "users": eligible, "channels": channels})
}

// raiseExhausted never gives up silently: it raises an incident on the org's
// fallback service, and says so on the timeline either way.
func (e *Engine) raiseExhausted(ctx context.Context, tx tenancy.TenantTx, r incidentRow) error {
	if err := addEvent(ctx, tx, r.ID, "escalation_exhausted", "system", nil); err != nil {
		return err
	}
	var fb *string
	if err := tx.QueryRow(ctx, `SELECT fallback_service_id::text FROM org WHERE id = $1::uuid`, tx.OrgID()).Scan(&fb); err != nil {
		return err
	}
	if fb == nil {
		return addEvent(ctx, tx, r.ID, "no_fallback_service", "system", nil)
	}
	_, err := e.Ingest(ctx, tx, *fb, AlertIn{Action: "trigger", Source: "openduty", DedupKey: "exhausted:" + r.ID,
		Severity: "critical", Summary: fmt.Sprintf("Unacknowledged after full escalation: %s", r.Title)})
	return err
}

// runAgentStep hands the incident to the investigator hook on behalf of an automation agent. It never pages and never
// waits: the next step runs on its own delay whatever happens here, so a missing, revoked or slow agent costs nothing
// but a line on the timeline.
func (e *Engine) runAgentStep(ctx context.Context, tx tenancy.TenantTx, r incidentRow, st *step, round int) error {
	var name string
	err := tx.QueryRow(ctx, `SELECT name FROM automation_agent WHERE id = $1::uuid AND revoked_at IS NULL
	                           AND (expires_at IS NULL OR expires_at > now())`, st.Target).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return addEvent(ctx, tx, r.ID, "agent_unavailable", "system", map[string]any{"step": st.Index, "agent": st.Target})
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE incident SET current_step = $2 WHERE id = $1::uuid`, r.ID, st.Index); err != nil {
		return err
	}
	if e.Enrich != nil {
		if _, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: TimerEnrich, SubjectID: r.ID, Delay: 0, MaxAttempts: 2,
			Payload:   map[string]any{"external_only": true},
			DedupeKey: fmt.Sprintf("enrich:%s:agent:%d:%d", r.ID, st.Index, round)}); err != nil {
			return err
		}
	}
	return addEvent(ctx, tx, r.ID, "agent_step", "system", map[string]any{"step": st.Index, "round": round, "agent": name})
}
