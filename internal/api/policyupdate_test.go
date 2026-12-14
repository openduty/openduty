package api

import (
	"strings"
	"testing"
)

func (e *env) policySteps(id string) (name string, repeat int, steps []struct {
	Delay     int    `json:"delay_seconds"`
	Kind      string `json:"target_kind"`
	Target    string `json:"target_id"`
	StepIndex int    `json:"step_index"`
}) {
	e.t.Helper()
	var l struct {
		P []struct {
			ID     string
			Name   string
			Repeat int `json:"repeat_count"`
			Steps  []struct {
				Delay     int    `json:"delay_seconds"`
				Kind      string `json:"target_kind"`
				Target    string `json:"target_id"`
				StepIndex int    `json:"step_index"`
			}
		} `json:"escalation_policies"`
	}
	e.call("GET", "/api/v1/escalation-policies", e.token, nil, 200, &l)
	for _, p := range l.P {
		if p.ID == id {
			return p.Name, p.Repeat, p.Steps
		}
	}
	e.t.Fatal("policy not listed")
	return
}

func TestAPolicyIsUpdatedInPlaceEvenWhenServicesAndIncidentsUseIt(t *testing.T) {
	e := newEnv(t)
	e.freshIncident() // an incident was paged with e.policy, so it can never be deleted and replaced
	var sch struct{ ID string }
	e.call("POST", "/api/v1/schedules", e.token, map[string]any{"name": uniq("sch"), "timezone": "UTC"}, 201, &sch)
	name := uniq("renamed")
	e.call("PUT", "/api/v1/escalation-policies/"+e.policy, e.token, map[string]any{"name": name, "repeat_count": 3, "steps": []map[string]any{
		{"delay_seconds": 0, "target_kind": "schedule", "target_id": sch.ID},
		{"delay_seconds": 300, "target_kind": "user", "target_id": e.user},
		{"delay_seconds": 900, "target_kind": "user", "target_id": e.user},
	}}, 200, nil)
	n, repeat, steps := e.policySteps(e.policy)
	if n != name || repeat != 3 || len(steps) != 3 || steps[0].Kind != "schedule" || steps[0].Target != sch.ID || steps[2].Delay != 900 || steps[2].StepIndex != 2 {
		t.Fatalf("%q %d %+v", n, repeat, steps)
	}
	// Fewer steps replace, not append.
	e.call("PUT", "/api/v1/escalation-policies/"+e.policy, e.token, map[string]any{"name": name, "steps": []map[string]any{
		{"delay_seconds": 60, "target_kind": "user", "target_id": e.user}}}, 200, nil)
	if _, repeat, steps := e.policySteps(e.policy); repeat != 0 || len(steps) != 1 || steps[0].Delay != 60 {
		t.Fatalf("%d %+v", repeat, steps)
	}
	if got := e.auditActors("escalation_policy.update"); len(got) != 2 || !strings.HasPrefix(got[0], "user:") {
		t.Fatalf("%v", got)
	}
	// The service still uses it, and a new incident still pages.
	if e.freshIncident() == "" {
		t.Fatal("no incident")
	}
}

func TestAPolicyUpdateIsValidatedAndLeavesThePolicyAloneWhenItFails(t *testing.T) {
	e := newEnv(t)
	before, _, bsteps := e.policySteps(e.policy)
	user := map[string]any{"delay_seconds": 0, "target_kind": "user", "target_id": e.user}
	for name, body := range map[string]map[string]any{
		"no name":      {"name": " ", "steps": []map[string]any{user}},
		"no steps":     {"name": "x", "steps": []map[string]any{}},
		"bad kind":     {"name": "x", "steps": []map[string]any{{"delay_seconds": 0, "target_kind": "team", "target_id": e.user}}},
		"negative":     {"name": "x", "steps": []map[string]any{{"delay_seconds": -1, "target_kind": "user", "target_id": e.user}}},
		"repeat high":  {"name": "x", "repeat_count": 51, "steps": []map[string]any{user}},
		"repeat low":   {"name": "x", "repeat_count": -1, "steps": []map[string]any{user}},
		"unknown user": {"name": "x", "steps": []map[string]any{{"delay_seconds": 0, "target_kind": "user", "target_id": "00000000-0000-4000-8000-000000000000"}}},
		"malformed id": {"name": "x", "steps": []map[string]any{{"delay_seconds": 0, "target_kind": "user", "target_id": "nope"}}},
	} {
		e.call("PUT", "/api/v1/escalation-policies/"+e.policy, e.token, body, 400, nil)
		_ = name
	}
	after, _, asteps := e.policySteps(e.policy)
	if after != before || len(asteps) != len(bsteps) {
		t.Fatalf("a refused update changed the policy: %q -> %q, %d -> %d steps", before, after, len(bsteps), len(asteps))
	}
	e.call("PUT", "/api/v1/escalation-policies/not-a-uuid", e.token, map[string]any{"name": "x", "steps": []map[string]any{user}}, 400, nil)
	e.call("PUT", "/api/v1/escalation-policies/00000000-0000-4000-8000-000000000000", e.token, map[string]any{"name": "x", "steps": []map[string]any{user}}, 404, nil)
	// A name another policy has is refused.
	var other struct{ ID string }
	e.call("POST", "/api/v1/escalation-policies", e.token, map[string]any{"name": uniq("other"), "steps": []map[string]any{user}}, 201, &other)
	e.call("PUT", "/api/v1/escalation-policies/"+other.ID, e.token, map[string]any{"name": before, "steps": []map[string]any{user}}, 400, nil)
}

func TestOnlyAdministratorsAndOnlyTheirOwnOrganizationUpdatePolicies(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	_, _, responder := e.newMember("responder")
	user := map[string]any{"delay_seconds": 0, "target_kind": "user", "target_id": e.user}
	body := map[string]any{"name": "x", "steps": []map[string]any{user}}
	e.call("PUT", "/api/v1/escalation-policies/"+e.policy, responder, body, 403, nil)
	e.call("PUT", "/api/v1/escalation-policies/"+e.policy, "", body, 401, nil)
	e.call("PUT", "/api/v1/escalation-policies/"+other.policy, e.token, body, 404, nil)
	a := e.newAgent("not-admin", "responder", "read", "ack", "note", "snooze", "resolve")
	e.call("PUT", "/api/v1/escalation-policies/"+e.policy, a.Token, body, 403, nil)
	// A step may not point at another organization's user.
	e.call("PUT", "/api/v1/escalation-policies/"+e.policy, e.token, map[string]any{"name": "x", "steps": []map[string]any{
		{"delay_seconds": 0, "target_kind": "user", "target_id": other.user}}}, 400, nil)
}
