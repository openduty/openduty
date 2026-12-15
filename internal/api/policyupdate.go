package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) policyUpdateRoutes(mux *routeMux) {
	mux.HandleFunc("PUT /api/v1/escalation-policies/{id}", s.with(tenancy.ActionManage, s.updatePolicy))
}

type policyInput struct {
	Name        string `json:"name"`
	RepeatCount int    `json:"repeat_count"`
	Steps       []struct {
		DelaySeconds int    `json:"delay_seconds"`
		TargetKind   string `json:"target_kind"`
		TargetID     string `json:"target_id"`
	} `json:"steps"`
}

// updatePolicy replaces a policy's name, repeat count and steps in place. A policy cannot be deleted once an
// incident was paged with it, so changing one by replacing it is not possible for any policy in real use.
//
// An incident that is open reads its steps when it next escalates, so a change applies to it from then on; it is
// not rerouted for pages already sent.
func (s *Server) updatePolicy(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	id, err := validID(r, "escalation policy")
	if err != nil {
		return nil, 0, err
	}
	var in policyInput
	if err := decodeBody(r, &in); err != nil || strings.TrimSpace(in.Name) == "" || len(in.Steps) == 0 {
		return nil, 0, bad("name and at least one step are required")
	}
	return replacePolicy(ctx, tx, "user:"+userID, id, in)
}

func replacePolicy(ctx context.Context, tx tenancy.TenantTx, actor, id string, in policyInput) (any, int, error) {
	if in.RepeatCount < 0 || in.RepeatCount > 50 {
		return nil, 0, bad("repeat_count must be between 0 and 50")
	}
	if last := in.Steps[len(in.Steps)-1].TargetKind; last == "agent" {
		return nil, 0, bad("the last step must page a person or a schedule, so that someone is always reached")
	}
	var old string
	if err := tx.QueryRow(ctx, `SELECT name FROM escalation_policy WHERE id = $1::uuid FOR UPDATE`, id).Scan(&old); err != nil {
		return nil, 0, notFound("escalation policy not found")
	}
	for i, st := range in.Steps {
		if st.TargetKind != "user" && st.TargetKind != "schedule" && st.TargetKind != "agent" {
			return nil, 0, bad(fmt.Sprintf("step %d: target_kind must be user, schedule or agent", i))
		}
		if st.DelaySeconds < 0 {
			return nil, 0, bad(fmt.Sprintf("step %d: delay_seconds must not be negative", i))
		}
		if err := checkStepTarget(ctx, tx, i, st.TargetKind, st.TargetID); err != nil {
			return nil, 0, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE escalation_policy SET name = $2, repeat_count = $3 WHERE id = $1::uuid`, id, in.Name, in.RepeatCount); err != nil {
		return nil, 0, bad("could not update policy (duplicate name?)")
	}
	if _, err := tx.Exec(ctx, `DELETE FROM escalation_step WHERE policy_id = $1::uuid`, id); err != nil {
		return nil, 0, err
	}
	for i, st := range in.Steps {
		if _, err := tx.Exec(ctx, `INSERT INTO escalation_step (org_id, policy_id, step_index, delay_seconds, target_kind, target_id)
		                            VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6::uuid)`, tx.OrgID(), id, i, st.DelaySeconds, st.TargetKind, st.TargetID); err != nil {
			return nil, 0, bad(fmt.Sprintf("step %d is invalid (unknown user or schedule?)", i))
		}
	}
	return map[string]any{"id": id}, http.StatusOK, tx.Audit(ctx, actor, "escalation_policy.update", id, map[string]any{"name": in.Name, "was": old, "steps": len(in.Steps)})
}

// checkStepTarget makes sure a step pages someone who exists in this organization: a member, or one of its schedules.
func checkStepTarget(ctx context.Context, tx tenancy.TenantTx, i int, kind, id string) error {
	if !uuidRe.MatchString(id) {
		return bad(fmt.Sprintf("step %d: target_id is not a valid id", i))
	}
	var ok bool
	q := `SELECT EXISTS (SELECT 1 FROM membership WHERE user_id = $1::uuid)` // membership rows are visible only for this organization
	switch kind {
	case "schedule":
		q = `SELECT EXISTS (SELECT 1 FROM schedule WHERE id = $1::uuid)`
	case "agent":
		q = `SELECT EXISTS (SELECT 1 FROM automation_agent WHERE id = $1::uuid AND revoked_at IS NULL)`
	}
	if err := tx.QueryRow(ctx, q, id).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return bad(fmt.Sprintf("step %d: that %s does not exist in this organization", i, kind))
	}
	return nil
}
