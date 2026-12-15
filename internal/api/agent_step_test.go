package api

import "testing"

// A policy may try an automation agent first, but must end with a person or a schedule, and the agent must exist.
func TestAgentEscalationStepRules(t *testing.T) {
	e := newEnv(t)
	ag := e.newAgent("triage-"+uniq("a")[:6], "responder", "read", "note")
	step := func(delay int, kind, id string) map[string]any {
		return map[string]any{"delay_seconds": delay, "target_kind": kind, "target_id": id}
	}
	mk := func(steps ...map[string]any) map[string]any {
		return map[string]any{"name": uniq("pol"), "steps": steps}
	}
	var pol struct{ ID string }
	e.call("POST", "/api/v1/escalation-policies", e.token, mk(step(0, "agent", ag.ID), step(300, "user", e.user)), 201, &pol)

	// Listed back with the agent step, so the screen can show it.
	var list struct {
		Policies []struct {
			ID    string
			Steps []struct {
				TargetKind string `json:"target_kind"`
			}
		} `json:"escalation_policies"`
	}
	e.call("GET", "/api/v1/escalation-policies", e.token, nil, 200, &list)
	found := false
	for _, p := range list.Policies {
		if p.ID == pol.ID && len(p.Steps) == 2 && p.Steps[0].TargetKind == "agent" {
			found = true
		}
	}
	if !found {
		t.Fatalf("agent step not listed: %+v", list)
	}

	// A person must be reached last.
	e.call("POST", "/api/v1/escalation-policies", e.token, mk(step(0, "user", e.user), step(60, "agent", ag.ID)), 400, nil)
	e.call("POST", "/api/v1/escalation-policies", e.token, mk(step(0, "agent", ag.ID)), 400, nil)
	e.call("PUT", "/api/v1/escalation-policies/"+pol.ID, e.token, map[string]any{"name": uniq("pol"), "steps": []map[string]any{step(0, "agent", ag.ID)}}, 400, nil)
	// The agent must exist in this organization and not be revoked.
	e.call("POST", "/api/v1/escalation-policies", e.token, mk(step(0, "agent", "00000000-0000-4000-8000-000000000000"), step(60, "user", e.user)), 400, nil)
	e.call("DELETE", "/api/v1/automation-agents/"+ag.ID, e.token, nil, 200, nil)
	e.call("POST", "/api/v1/escalation-policies", e.token, mk(step(0, "agent", ag.ID), step(60, "user", e.user)), 400, nil)
	e.call("PUT", "/api/v1/escalation-policies/"+pol.ID, e.token, map[string]any{"name": uniq("pol"), "steps": []map[string]any{step(0, "agent", ag.ID), step(60, "user", e.user)}}, 400, nil)
	// Unknown kinds are still refused.
	e.call("POST", "/api/v1/escalation-policies", e.token, mk(step(0, "robot", ag.ID), step(60, "user", e.user)), 400, nil)
}
