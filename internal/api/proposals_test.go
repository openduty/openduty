package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type propResp struct {
	Status     string
	ProposalID string `json:"proposal_id"`
}

type propList struct {
	Proposals []struct {
		ID, Agent, Action, Reason, State string
		IncidentID                       string `json:"incident_id"`
		Params                           map[string]any
	}
}

func (e *env) proposals(tok, query string) (l propList) {
	e.t.Helper()
	e.call("GET", "/api/v1/proposals"+query, tok, nil, 200, &l)
	return
}

func (e *env) holdResolve(agent agentMade, id, note string) propResp {
	e.t.Helper()
	var r propResp
	e.call("POST", "/api/v1/incidents/"+id+"/resolve", agent.Token, map[string]any{"note": note}, 202, &r)
	return r
}

func TestAnAgentsResolveIsHeldUntilAResponderApprovesIt(t *testing.T) {
	e := newEnv(t)
	a := e.newAgent("closer", "responder", "read", "resolve")
	id := e.freshIncident()
	r := e.holdResolve(a, id, "the queue drained")
	if r.Status != "pending_approval" || r.ProposalID == "" {
		t.Fatalf("%+v", r)
	}
	if e.incidentState(id) != "triggered" {
		t.Fatal("a held action changed the incident")
	}
	// The responder sees who, why and exactly what.
	_, _, responder := e.newMember("responder")
	l := e.proposals(responder, "?state=pending")
	if len(l.Proposals) != 1 || l.Proposals[0].Agent != "closer" || l.Proposals[0].Action != "resolve" || l.Proposals[0].Reason != "the queue drained" || l.Proposals[0].IncidentID != id {
		t.Fatalf("%+v", l)
	}
	// It is on the timeline as a proposal.
	var seen bool
	for _, ev := range e.timeline(id).Events {
		seen = seen || (ev.Kind == "agent_proposal" && ev.Actor == "agent:closer" && ev.Detail["reason"] == "the queue drained")
	}
	if !seen {
		t.Fatal("proposal not on the timeline")
	}
	// A viewer cannot decide, and neither can the agent whatever its scopes.
	_, _, viewer := e.newMember("viewer")
	e.call("POST", "/api/v1/proposals/"+r.ProposalID+"/approve", viewer, nil, 403, nil)
	e.call("POST", "/api/v1/proposals/"+r.ProposalID+"/approve", responder, map[string]any{"note": strings.Repeat("n", 501)}, 400, nil)
	e.call("POST", "/api/v1/proposals/"+r.ProposalID+"/approve", a.Token, nil, 403, nil)
	e.call("POST", "/api/v1/proposals/"+r.ProposalID+"/reject", a.Token, nil, 403, nil)
	if e.incidentState(id) != "triggered" {
		t.Fatal("changed without approval")
	}
	e.call("POST", "/api/v1/proposals/"+r.ProposalID+"/approve", responder, map[string]any{"note": "looks right"}, 200, nil)
	tl := e.timeline(id)
	if tl.Incident.State != "resolved" {
		t.Fatalf("%s", tl.Incident.State)
	}
	var by, approved string
	for _, ev := range tl.Events {
		if ev.Kind == "resolved" {
			by = ev.Actor
		}
		if ev.Kind == "agent_proposal_approved" {
			approved = ev.Actor
		}
	}
	if by != "agent:closer" || !strings.HasPrefix(approved, "user:") {
		t.Fatalf("resolved by %q, approved by %q", by, approved)
	}
	if got := e.auditActors("proposal.approved"); len(got) != 1 || !strings.HasPrefix(got[0], "user:") {
		t.Fatalf("%v", got)
	}
	// It cannot be decided twice.
	e.call("POST", "/api/v1/proposals/"+r.ProposalID+"/approve", responder, nil, 409, nil)
	e.call("POST", "/api/v1/proposals/"+r.ProposalID+"/reject", responder, nil, 409, nil)
	if l := e.proposals(responder, "?state=pending"); len(l.Proposals) != 0 {
		t.Fatalf("%+v", l)
	}
}

func TestARejectedProposalChangesNothingAndTheAgentCanSeeWhy(t *testing.T) {
	e := newEnv(t)
	a := e.newAgent("hopeful", "responder", "read", "resolve", "snooze")
	id := e.freshIncident()
	r := e.holdResolve(a, id, "looks fine to me")
	e.call("POST", "/api/v1/proposals/"+r.ProposalID+"/reject", e.token, map[string]any{"note": "it is still failing"}, 200, nil)
	if e.incidentState(id) != "triggered" {
		t.Fatal("a rejected proposal changed the incident")
	}
	l := e.proposals(a.Token, "?incident_id="+id)
	if len(l.Proposals) != 1 || l.Proposals[0].State != "rejected" {
		t.Fatalf("%+v", l)
	}
	var seen bool
	for _, ev := range e.timeline(id).Events {
		seen = seen || (ev.Kind == "agent_proposal_rejected" && strings.HasPrefix(ev.Actor, "user:") && ev.Detail["note"] == "it is still failing")
	}
	if !seen {
		t.Fatal("rejection not on the timeline")
	}
	// After a decision the agent may propose again.
	e.holdResolve(a, id, "now it really is fixed")
}

func TestAHeldSnoozeCarriesItsMinutesAndAppliesTheSameOnApproval(t *testing.T) {
	e := newEnv(t)
	a := e.newAgent("sleeper", "responder", "snooze")
	id := e.freshIncident()
	var r propResp
	e.call("POST", "/api/v1/incidents/"+id+"/snooze", a.Token, map[string]any{"minutes": 45, "reason": "deploy window"}, 202, &r)
	if e.incidentState(id) != "triggered" {
		t.Fatal("changed")
	}
	l := e.proposals(e.token, "?state=pending")
	if len(l.Proposals) != 1 || l.Proposals[0].Params["minutes"] != float64(45) {
		t.Fatalf("%+v", l)
	}
	e.call("POST", "/api/v1/proposals/"+r.ProposalID+"/approve", e.token, nil, 200, nil)
	if e.incidentState(id) != "acknowledged" {
		t.Fatal("snooze not applied")
	}
	if n := e.count(`SELECT count(*) FROM incident WHERE id = $1::uuid AND ack_expires_at > now() + interval '40 minutes' AND ack_expires_at < now() + interval '50 minutes'`, id); n != 1 {
		t.Fatalf("snooze did not last the 45 minutes asked for")
	}
	var noted bool
	for _, ev := range e.timeline(id).Events {
		noted = noted || (ev.Kind == "note" && ev.Actor == "agent:sleeper" && strings.Contains(ev.Detail["text"].(string), "deploy window"))
	}
	if !noted {
		t.Fatal("reason missing from the timeline")
	}
}

func TestThePolicyDecidesWhichActionsAreHeldAndDefaultsToSnoozeAndResolve(t *testing.T) {
	e := newEnv(t)
	var pol struct {
		RequireApproval []string `json:"require_approval"`
		Default         bool
	}
	e.call("GET", "/api/v1/automation-policy", e.token, nil, 200, &pol)
	if !pol.Default || len(pol.RequireApproval) != 2 {
		t.Fatalf("%+v", pol)
	}
	a := e.newAgent("polite", "responder", "read", "ack", "note", "snooze", "resolve")
	id := e.freshIncident()
	// By default ack and note go straight through, snooze and resolve are held.
	e.call("POST", "/api/v1/incidents/"+id+"/ack", a.Token, nil, 200, nil)
	e.call("POST", "/api/v1/incidents/"+id+"/notes", a.Token, map[string]any{"text": "hello"}, 201, nil)
	e.call("POST", "/api/v1/incidents/"+id+"/snooze", a.Token, map[string]any{"minutes": 5, "reason": "x"}, 202, nil)
	e.call("POST", "/api/v1/incidents/"+id+"/resolve", a.Token, map[string]any{"note": "x"}, 202, nil)
	// Holding everything, including acknowledgement and notes.
	e.setApproval("ack", "note", "snooze", "resolve")
	id2 := e.freshIncident()
	var held propResp
	e.call("POST", "/api/v1/incidents/"+id2+"/ack", a.Token, nil, 202, &held)
	if e.incidentState(id2) != "triggered" {
		t.Fatal("held ack changed the incident")
	}
	var n propResp
	e.call("POST", "/api/v1/incidents/"+id2+"/notes", a.Token, map[string]any{"text": "held note"}, 202, &n)
	if len(e.timelineNotes(id2)) != 0 {
		t.Fatal("a held note was written")
	}
	e.call("POST", "/api/v1/proposals/"+held.ProposalID+"/approve", e.token, nil, 200, nil)
	if e.incidentState(id2) != "acknowledged" {
		t.Fatal("approved ack not applied")
	}
	e.call("POST", "/api/v1/proposals/"+n.ProposalID+"/approve", e.token, nil, 200, nil)
	if got := e.timelineNotes(id2); len(got) != 1 || got[0] != "held note" {
		t.Fatalf("%v", got)
	}
	// Holding nothing.
	e.setApproval()
	id3 := e.freshIncident()
	e.call("POST", "/api/v1/incidents/"+id3+"/resolve", a.Token, map[string]any{"note": "fixed"}, 200, nil)
	// People are never held, whatever the policy.
	e.setApproval("ack", "note", "snooze", "resolve")
	id4 := e.freshIncident()
	e.call("POST", "/api/v1/incidents/"+id4+"/resolve", e.token, map[string]any{"note": "me"}, 200, nil)
	_, _, responder := e.newMember("responder")
	id5 := e.freshIncident()
	e.call("POST", "/api/v1/incidents/"+id5+"/ack", responder, nil, 200, nil)
	// The policy is validated and for administrators only.
	for _, body := range []map[string]any{{}, {"require_approval": []string{"delete"}}, {"require_approval": []string{"ack", "ack"}}} {
		e.call("PUT", "/api/v1/automation-policy", e.token, body, 400, nil)
	}
	e.call("PUT", "/api/v1/automation-policy", responder, map[string]any{"require_approval": []string{}}, 403, nil)
	e.call("GET", "/api/v1/automation-policy", responder, nil, 403, nil)
	e.call("PUT", "/api/v1/automation-policy", a.Token, map[string]any{"require_approval": []string{}}, 403, nil)
}

func (e *env) timelineNotes(id string) (out []string) {
	for _, ev := range e.timeline(id).Events {
		if ev.Kind == "note" {
			if s, ok := ev.Detail["text"].(string); ok {
				out = append(out, s)
			}
		}
	}
	return
}

func TestAProposalLapsesAfterADayAndWhenTheIncidentMovesOn(t *testing.T) {
	e := newEnv(t)
	a := e.newAgent("patient", "responder", "read", "resolve")
	id := e.freshIncident()
	r := e.holdResolve(a, id, "stale")
	e.ownerExec(func(c *pgx.Conn) {
		_, _ = c.Exec(context.Background(), `UPDATE agent_proposal SET expires_at = now() - interval '1 minute' WHERE id = $1::uuid`, r.ProposalID)
	})
	if l := e.proposals(e.token, "?state=pending"); len(l.Proposals) != 0 {
		t.Fatalf("an expired proposal is still pending: %+v", l)
	}
	if l := e.proposals(e.token, "?state=expired"); len(l.Proposals) != 1 || l.Proposals[0].State != "expired" {
		t.Fatalf("%+v", l)
	}
	e.call("POST", "/api/v1/proposals/"+r.ProposalID+"/approve", e.token, nil, 409, nil)
	if e.incidentState(id) != "triggered" {
		t.Fatal("an expired proposal was carried out")
	}
	// An expired one does not block a new one, nor count against the agent's limit.
	r2 := e.holdResolve(a, id, "fresh")
	// A person resolves meanwhile: approving then does nothing and says so.
	e.call("POST", "/api/v1/incidents/"+id+"/resolve", e.token, map[string]any{}, 200, nil)
	var out struct{ Status string }
	e.call("POST", "/api/v1/proposals/"+r2.ProposalID+"/approve", e.token, nil, 200, &out)
	if out.Status != "obsolete" {
		t.Fatalf("%+v", out)
	}
	if l := e.proposals(e.token, "?state=obsolete"); len(l.Proposals) != 1 {
		t.Fatalf("%+v", l)
	}
	// Nothing can be proposed for an incident that is already closed.
	e.call("POST", "/api/v1/incidents/"+id+"/resolve", a.Token, map[string]any{"note": "again"}, 409, nil)
}

func TestProposalsAreBoundedAndNeverDuplicated(t *testing.T) {
	e := newEnv(t)
	a := e.newAgent("eager", "responder", "read", "resolve", "snooze")
	id := e.freshIncident()
	e.holdResolve(a, id, "one")
	e.call("POST", "/api/v1/incidents/"+id+"/resolve", a.Token, map[string]any{"note": "two"}, 409, nil)
	// A different action on the same incident is a different proposal.
	e.call("POST", "/api/v1/incidents/"+id+"/snooze", a.Token, map[string]any{"minutes": 5, "reason": "x"}, 202, nil)
	for i := 0; i < 18; i++ {
		e.holdResolve(a, e.freshIncident(), "bulk")
	}
	e.call("POST", "/api/v1/incidents/"+e.freshIncident()+"/resolve", a.Token, map[string]any{"note": "21st"}, 409, nil)
	// Another agent has its own allowance.
	b := e.newAgent("other", "responder", "resolve")
	e.holdResolve(b, e.freshIncident(), "fine")
	e.call("POST", "/api/v1/incidents/00000000-0000-4000-8000-000000000000/resolve", b.Token, map[string]any{"note": "x"}, 404, nil)
}

func TestAgentsSeeOnlyTheirOwnProposalsAndNoOtherOrganizationSeesAny(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	a := e.newAgent("mine", "responder", "read", "resolve")
	b := e.newAgent("yours", "responder", "read", "resolve")
	ra := e.holdResolve(a, e.freshIncident(), "a's")
	e.holdResolve(b, e.freshIncident(), "b's")
	if l := e.proposals(a.Token, ""); len(l.Proposals) != 1 || l.Proposals[0].ID != ra.ProposalID {
		t.Fatalf("%+v", l)
	}
	if l := e.proposals(e.token, ""); len(l.Proposals) != 2 {
		t.Fatalf("%+v", l)
	}
	if l := other.proposals(other.token, ""); len(l.Proposals) != 0 {
		t.Fatalf("%+v", l)
	}
	other.call("POST", "/api/v1/proposals/"+ra.ProposalID+"/approve", other.token, nil, 404, nil)
	// A reader without the read scope cannot list them.
	w := e.newAgent("writer-only", "responder", "resolve")
	e.call("GET", "/api/v1/proposals", w.Token, nil, 403, nil)
	e.call("GET", "/api/v1/proposals?state=bogus", e.token, nil, 400, nil)
	e.call("GET", "/api/v1/proposals?incident_id=x", e.token, nil, 400, nil)
	e.call("POST", "/api/v1/proposals/not-a-uuid/approve", e.token, nil, 400, nil)
	if st := e.rawStatus("POST", "/api/v1/proposals/00000000-0000-4000-8000-000000000000/approve", e.token); st != http.StatusNotFound {
		t.Fatalf("%d", st)
	}
}

func TestAHeldActionThroughMCPSaysItIsPending(t *testing.T) {
	e := newEnv(t)
	a := e.newAgent("mcp-closer", "responder", "read", "resolve")
	id := e.freshIncident()
	txt := e.toolOK(a.Token, "resolve_incident", map[string]any{"id": id, "note": "done"})
	if !strings.Contains(txt, "pending_approval") || e.incidentState(id) != "triggered" {
		t.Fatalf("%s", txt)
	}
}

func (e *env) rawStatus(method, path, tok string) int {
	req, _ := http.NewRequest(method, e.srv.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}
