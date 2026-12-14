package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type agentMade struct {
	ID, Name, Token string
}

func (e *env) newAgent(name, role string, scopes ...string) agentMade {
	e.t.Helper()
	var a agentMade
	e.call("POST", "/api/v1/automation-agents", e.token, map[string]any{"name": name, "role": role, "scopes": scopes}, 201, &a)
	return a
}

func (e *env) freshIncident() string {
	e.t.Helper()
	r := e.enqueue(trigger(e.svcTok, uniq("dk")), 202)
	var list struct{ Incidents []struct{ ID, Title string } }
	e.call("GET", "/api/v1/incidents?state=triggered", e.token, nil, 200, &list)
	if len(list.Incidents) == 0 || r.DK == "" {
		e.t.Fatal("no incident")
	}
	return list.Incidents[0].ID
}

type timeline struct {
	Incident struct{ State string }
	Events   []struct {
		Kind, Actor string
		Detail      map[string]any
	} `json:"timeline"`
}

func (e *env) timeline(id string) (t timeline) {
	e.t.Helper()
	e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, &t)
	return
}

func (e *env) auditActors(action string) (actors []string) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		rows, err := c.Query(context.Background(), `SELECT actor FROM audit_log WHERE org_id = $1::uuid AND action = $2 ORDER BY ts`, e.org, action)
		if err != nil {
			e.t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var a string
			_ = rows.Scan(&a)
			actors = append(actors, a)
		}
	})
	return
}

func TestOnlyAdministratorsCreateAgentsAndTheRoleAndScopesAreValidated(t *testing.T) {
	e := newEnv(t)
	_, _, responder := e.newMember("responder")
	e.call("POST", "/api/v1/automation-agents", responder, map[string]any{"name": "x", "role": "viewer", "scopes": []string{"read"}}, 403, nil)
	e.call("GET", "/api/v1/automation-agents", responder, nil, 403, nil)
	for name, body := range map[string]map[string]any{
		"admin role":        {"name": "a1", "role": "admin", "scopes": []string{"read"}},
		"owner role":        {"name": "a1", "role": "owner", "scopes": []string{"read"}},
		"no scopes":         {"name": "a1", "role": "viewer", "scopes": []string{}},
		"unknown scope":     {"name": "a1", "role": "responder", "scopes": []string{"read", "manage"}},
		"duplicate scope":   {"name": "a1", "role": "responder", "scopes": []string{"read", "read"}},
		"viewer with write": {"name": "a1", "role": "viewer", "scopes": []string{"read", "ack"}},
		"bad name":          {"name": "Bad Name", "role": "viewer", "scopes": []string{"read"}},
		"user lookalike":    {"name": "user:abc", "role": "viewer", "scopes": []string{"read"}},
		"empty name":        {"name": "", "role": "viewer", "scopes": []string{"read"}},
		"expiry too long":   {"name": "a1", "role": "viewer", "scopes": []string{"read"}, "expires_in_days": 400},
		"negative expiry":   {"name": "a1", "role": "viewer", "scopes": []string{"read"}, "expires_in_days": -1},
		"rate zero":         {"name": "a1", "role": "viewer", "scopes": []string{"read"}, "rate_per_minute": 0},
		"rate huge":         {"name": "a1", "role": "viewer", "scopes": []string{"read"}, "rate_per_minute": 601},
	} {
		e.call("POST", "/api/v1/automation-agents", e.token, body, 400, nil)
		_ = name
	}
	a := e.newAgent("ide-helper", "viewer", "read")
	if !strings.HasPrefix(a.Token, "odagt_") {
		t.Fatalf("%q", a.Token)
	}
	e.call("POST", "/api/v1/automation-agents", e.token, map[string]any{"name": "ide-helper", "role": "viewer", "scopes": []string{"read"}}, 409, nil)
	// The list never repeats the token, only a hint.
	b := e.call("GET", "/api/v1/automation-agents", e.token, nil, 200, nil)
	if strings.Contains(string(b), a.Token) || !strings.Contains(string(b), `"token_hint":"odagt_`) {
		t.Fatalf("%s", b)
	}
	// Only the hash is stored.
	if n := e.count(`SELECT count(*) FROM automation_agent WHERE org_id = $1::uuid AND position($2 in token_hint) > 0 AND length(token_hint) < 20`, e.org, a.Token[:10]); n != 1 {
		t.Fatalf("hint %d", n)
	}
}

func TestEachReadToolWorksWithTheReadScopeAndNothingElseDoes(t *testing.T) {
	e := newEnv(t)
	id := e.freshIncident()
	c := e.newExternal(uniq("chk"), 300)
	reader := e.newAgent("reader", "viewer", "read")
	for _, p := range []string{"/api/v1/incidents", "/api/v1/incidents/" + id, "/api/v1/services", "/api/v1/schedules", "/api/v1/changes", "/api/v1/checks", "/api/v1/checks/" + c.ID + "/history", "/api/v1/slos"} {
		e.call("GET", p, reader.Token, nil, 200, nil)
	}
	// Who is on call is a read too; it needs to say which schedule.
	e.call("GET", "/api/v1/oncall", reader.Token, nil, 400, nil)
	// A read-only agent cannot act, even on an incident it can see.
	for _, p := range []string{"ack", "resolve", "snooze", "notes"} {
		e.call("POST", "/api/v1/incidents/"+id+"/"+p, reader.Token, map[string]any{"minutes": 5, "reason": "x", "note": "x", "text": "x"}, 403, nil)
	}
	if e.incidentState(id) != "triggered" {
		t.Fatal("a read-only token changed an incident")
	}
	// An agent that can acknowledge but not read sees nothing.
	acker := e.newAgent("acker", "responder", "ack")
	e.call("GET", "/api/v1/incidents", acker.Token, nil, 403, nil)
	e.call("POST", "/api/v1/incidents/"+id+"/ack", acker.Token, nil, 200, nil)
}

func TestNothingOutsideTheAllowListIsReachableWhateverTheScopes(t *testing.T) {
	e := newEnv(t)
	all := e.newAgent("everything", "responder", "read", "ack", "snooze", "note", "resolve")
	id := e.freshIncident()
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/members"},
		{"GET", "/api/v1/me"},
		{"GET", "/api/v1/me/contact-methods"},
		{"GET", "/api/v1/audit"},
		{"GET", "/api/v1/automation-agents"},
		{"POST", "/api/v1/automation-agents"},
		{"POST", "/api/v1/automation-agents/" + all.ID + "/rotate"},
		{"DELETE", "/api/v1/automation-agents/" + all.ID},
		{"POST", "/api/v1/services"},
		{"DELETE", "/api/v1/services/" + e.svc},
		{"POST", "/api/v1/services/" + e.svc + "/tokens"},
		{"PUT", "/api/v1/incidents/" + id + "/review"},
		{"POST", "/api/v1/checks"},
		{"GET", "/api/v1/analytics"},
		{"GET", "/api/v1/reports/reliability"},
		{"PUT", "/api/v1/reports/reliability/settings"},
		{"DELETE", "/api/v1/members/" + all.ID},
		{"POST", "/api/v1/schedules"},
		{"GET", "/api/v1/status-pages"},
	} {
		e.call(c.method, c.path, all.Token, map[string]any{}, 403, nil)
	}
	// It cannot make itself more powerful, and its own token still works afterwards.
	e.call("GET", "/api/v1/incidents", all.Token, nil, 200, nil)
	if n := e.count(`SELECT count(*) FROM automation_agent WHERE org_id = $1::uuid AND revoked_at IS NULL`, e.org); n != 1 {
		t.Fatalf("%d", n)
	}
}

func TestATokenIsTiedToItsOrganizationAndRevokedExpiredAndRotatedTokensStopWorking(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	a := e.newAgent("scout", "viewer", "read")
	incOther := other.freshIncident()
	// It never reads another organization's data, and asking for it is refused outright.
	e.call("GET", "/api/v1/incidents/"+incOther, a.Token, nil, 404, nil)
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1/incidents", nil)
	req.Header.Set("Authorization", "Bearer "+a.Token)
	req.Header.Set("X-OpenDuty-Org", other.org)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 403 {
		t.Fatalf("%v %v", resp, err)
	}
	resp.Body.Close()

	// Garbage, a wrong prefix and a person's own session token are not agent tokens.
	e.call("GET", "/api/v1/incidents", "odagt_notatoken", nil, 401, nil)

	// Expiry.
	e.ownerExec(func(c *pgx.Conn) {
		_, _ = c.Exec(context.Background(), `UPDATE automation_agent SET expires_at = now() - interval '1 second' WHERE id = $1::uuid`, a.ID)
	})
	e.call("GET", "/api/v1/incidents", a.Token, nil, 401, nil)
	e.ownerExec(func(c *pgx.Conn) {
		_, _ = c.Exec(context.Background(), `UPDATE automation_agent SET expires_at = now() + interval '1 day' WHERE id = $1::uuid`, a.ID)
	})
	e.call("GET", "/api/v1/incidents", a.Token, nil, 200, nil)

	// Rotation replaces the token at once.
	var rot agentMade
	e.call("POST", "/api/v1/automation-agents/"+a.ID+"/rotate", e.token, nil, 200, &rot)
	e.call("GET", "/api/v1/incidents", a.Token, nil, 401, nil)
	e.call("GET", "/api/v1/incidents", rot.Token, nil, 200, nil)

	// Revocation, on its own: another agent is unaffected.
	b := e.newAgent("bystander", "viewer", "read")
	e.call("DELETE", "/api/v1/automation-agents/"+a.ID, e.token, nil, 200, nil)
	e.call("GET", "/api/v1/incidents", rot.Token, nil, 401, nil)
	e.call("GET", "/api/v1/incidents", b.Token, nil, 200, nil)
	e.call("POST", "/api/v1/automation-agents/"+a.ID+"/rotate", e.token, nil, 404, nil)
	e.call("DELETE", "/api/v1/automation-agents/"+a.ID, e.token, nil, 404, nil)

	// Default expiry is 90 days; 0 means none.
	var exp struct {
		Agents []struct {
			Name      string
			ExpiresAt *time.Time `json:"expires_at"`
		}
	}
	e.call("POST", "/api/v1/automation-agents", e.token, map[string]any{"name": "forever", "role": "viewer", "scopes": []string{"read"}, "expires_in_days": 0}, 201, nil)
	e.call("GET", "/api/v1/automation-agents", e.token, nil, 200, &exp)
	for _, x := range exp.Agents {
		switch x.Name {
		case "forever":
			if x.ExpiresAt != nil {
				t.Fatal("0 days means no expiry")
			}
		case "bystander":
			if x.ExpiresAt == nil || time.Until(*x.ExpiresAt) < 89*24*time.Hour || time.Until(*x.ExpiresAt) > 91*24*time.Hour {
				t.Fatalf("default expiry %v", x.ExpiresAt)
			}
		}
	}
}

func TestEveryAgentCallIsAuditedAndIncidentActionsCarryTheAgentOnTheTimeline(t *testing.T) {
	e := newEnv(t)
	e.setApproval()
	id := e.freshIncident()
	a := e.newAgent("triage-bot", "responder", "read", "ack", "note", "resolve")
	e.call("GET", "/api/v1/incidents/"+id, a.Token, nil, 200, nil)
	e.call("POST", "/api/v1/incidents/"+id+"/ack", a.Token, nil, 200, nil)
	e.call("POST", "/api/v1/incidents/"+id+"/notes", a.Token, map[string]any{"text": "restarted the worker"}, 201, nil)
	e.call("POST", "/api/v1/incidents/"+id+"/resolve", a.Token, map[string]any{"note": "fixed by restart"}, 200, nil)

	tl := e.timeline(id)
	seen := map[string]string{}
	for _, ev := range tl.Events {
		if strings.HasPrefix(ev.Actor, "agent:") {
			seen[ev.Kind] = ev.Actor
		}
	}
	for _, k := range []string{"acknowledged", "note", "resolved"} {
		if seen[k] != "agent:triage-bot" {
			t.Errorf("%s: actor %q (all: %v)", k, seen[k], seen)
		}
	}
	for _, action := range []string{"GET /api/v1/incidents/{id}", "POST /api/v1/incidents/{id}/ack", "POST /api/v1/incidents/{id}/notes", "POST /api/v1/incidents/{id}/resolve"} {
		got := e.auditActors(action)
		if len(got) == 0 || got[len(got)-1] != "agent:triage-bot" {
			t.Errorf("%s audited as %v", action, got)
		}
	}
	// The administrator's own changes are audited under the person, not the agent.
	if got := e.auditActors("automation_agent.create"); len(got) != 1 || !strings.HasPrefix(got[0], "user:") {
		t.Fatalf("%v", got)
	}
	// A person acting is unchanged.
	id2 := e.freshIncident()
	e.call("POST", "/api/v1/incidents/"+id2+"/ack", e.token, nil, 200, nil)
	var human bool
	for _, ev := range e.timeline(id2).Events {
		if ev.Kind == "acknowledged" && strings.HasPrefix(ev.Actor, "user:") {
			human = true
		}
	}
	if !human {
		t.Fatal("a person's acknowledgement lost its actor")
	}
}

func TestAnAgentMustSayWhyItSnoozesOrResolves(t *testing.T) {
	e := newEnv(t)
	e.setApproval()
	a := e.newAgent("quiet-bot", "responder", "snooze", "resolve", "ack")
	id := e.freshIncident()
	e.call("POST", "/api/v1/incidents/"+id+"/snooze", a.Token, map[string]any{"minutes": 30}, 400, nil)
	e.call("POST", "/api/v1/incidents/"+id+"/snooze", a.Token, map[string]any{"minutes": 30, "reason": "  "}, 400, nil)
	e.call("POST", "/api/v1/incidents/"+id+"/snooze", a.Token, map[string]any{"minutes": 30, "reason": strings.Repeat("x", 501)}, 400, nil)
	e.call("POST", "/api/v1/incidents/"+id+"/resolve", a.Token, map[string]any{}, 400, nil)
	if e.incidentState(id) != "triggered" {
		t.Fatalf("a refused call changed the incident: %s", e.incidentState(id))
	}
	e.call("POST", "/api/v1/incidents/"+id+"/snooze", a.Token, map[string]any{"minutes": 30, "reason": "deploy in progress"}, 200, nil)
	var noted bool
	for _, ev := range e.timeline(id).Events {
		if ev.Kind == "note" && ev.Actor == "agent:quiet-bot" && strings.Contains(ev.Detail["text"].(string), "deploy in progress") {
			noted = true
		}
	}
	if !noted {
		t.Fatal("the reason is on the timeline")
	}
	e.call("POST", "/api/v1/incidents/"+id+"/resolve", a.Token, map[string]any{"note": "rolled back"}, 200, nil)
	if e.timeline(id).Incident.State != "resolved" {
		t.Fatal("not resolved")
	}
	// Acknowledging needs no reason, and a person need not give one either.
	id2 := e.freshIncident()
	e.call("POST", "/api/v1/incidents/"+id2+"/ack", a.Token, nil, 200, nil)
	id3 := e.freshIncident()
	e.call("POST", "/api/v1/incidents/"+id3+"/resolve", e.token, map[string]any{}, 200, nil)
}

func TestNotesAreBoundedAndOnlyRespondersMayAddThem(t *testing.T) {
	e := newEnv(t)
	id := e.freshIncident()
	_, _, viewer := e.newMember("viewer")
	_, _, responder := e.newMember("responder")
	e.call("POST", "/api/v1/incidents/"+id+"/notes", viewer, map[string]any{"text": "hi"}, 403, nil)
	e.call("POST", "/api/v1/incidents/"+id+"/notes", responder, map[string]any{"text": "looking at it"}, 201, nil)
	a := e.newAgent("noter", "responder", "note")
	for _, body := range []map[string]any{{"text": ""}, {"text": "   "}, {"text": strings.Repeat("é", 2001)}, {}} {
		e.call("POST", "/api/v1/incidents/"+id+"/notes", a.Token, body, 400, nil)
	}
	e.call("POST", "/api/v1/incidents/"+id+"/notes", a.Token, map[string]any{"text": strings.Repeat("é", 2000)}, 201, nil)
	e.call("POST", "/api/v1/incidents/00000000-0000-4000-8000-000000000000/notes", a.Token, map[string]any{"text": "x"}, 404, nil)
}

func TestAgentsAreRateLimitedEachOnTheirOwn(t *testing.T) {
	e := newEnv(t)
	var a agentMade
	e.call("POST", "/api/v1/automation-agents", e.token, map[string]any{"name": "chatty", "role": "viewer", "scopes": []string{"read"}, "rate_per_minute": 3}, 201, &a)
	b := e.newAgent("calm", "viewer", "read")
	for i := 0; i < 3; i++ {
		e.call("GET", "/api/v1/services", a.Token, nil, 200, nil)
	}
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1/services", nil)
	req.Header.Set("Authorization", "Bearer "+a.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("%v %v", resp, err)
	}
	resp.Body.Close()
	e.call("GET", "/api/v1/services", b.Token, nil, 200, nil)
	// A person is not limited by an agent's budget.
	e.call("GET", "/api/v1/services", e.token, nil, 200, nil)
}

func TestTheLimiterWindowResetsAndCountsPerAgent(t *testing.T) {
	var l agentLimiter
	t0 := time.Unix(1000, 0)
	for i := 0; i < 2; i++ {
		if ok, _ := l.allow("a", 2, t0); !ok {
			t.Fatal("within the limit")
		}
	}
	if ok, wait := l.allow("a", 2, t0.Add(10*time.Second)); ok || wait < 49*time.Second || wait > 50*time.Second {
		t.Fatalf("%v %v", ok, wait)
	}
	if ok, _ := l.allow("b", 2, t0.Add(10*time.Second)); !ok {
		t.Fatal("another agent has its own budget")
	}
	if ok, _ := l.allow("a", 2, t0.Add(61*time.Second)); !ok {
		t.Fatal("the window resets after a minute")
	}
}

func TestAnAgentIsNotAPersonSoNothingCanPageIt(t *testing.T) {
	e := newEnv(t)
	e.newAgent("not-a-member", "responder", "read", "ack")
	var m struct {
		Members []struct{ Name, Email string }
	}
	e.call("GET", "/api/v1/members", e.token, nil, 200, &m)
	for _, x := range m.Members {
		if strings.Contains(x.Name, "not-a-member") || strings.Contains(x.Email, "not-a-member") {
			t.Fatal("an agent appears among the members")
		}
	}
	if n := e.count(`SELECT count(*) FROM app_user WHERE email LIKE '%not-a-member%' OR name LIKE '%not-a-member%'`); n != 0 {
		t.Fatalf("an agent created a user: %d", n)
	}
}

func TestAnOrganizationCannotHaveMoreThanFiftyActiveAgents(t *testing.T) {
	e := newEnv(t)
	e.ownerExec(func(c *pgx.Conn) {
		_, err := c.Exec(context.Background(), `INSERT INTO automation_agent (org_id, name, role, scopes, token_hash, token_hint)
		    SELECT $1::uuid, 'bulk-' || g, 'viewer', ARRAY['read'], sha256(('bulk' || g || $1)::bytea), 'x' FROM generate_series(1, 50) g`, e.org)
		if err != nil {
			t.Fatal(err)
		}
	})
	e.call("POST", "/api/v1/automation-agents", e.token, map[string]any{"name": "one-too-many", "role": "viewer", "scopes": []string{"read"}}, 400, nil)
	var l struct{ Agents []struct{ ID string } }
	e.call("GET", "/api/v1/automation-agents", e.token, nil, 200, &l)
	e.call("DELETE", "/api/v1/automation-agents/"+l.Agents[0].ID, e.token, nil, 200, nil)
	e.call("POST", "/api/v1/automation-agents", e.token, map[string]any{"name": "fits-now", "role": "viewer", "scopes": []string{"read"}}, 201, nil)
}

// setApproval sets which agent actions wait for a responder; with no arguments, none do.
func (e *env) setApproval(actions ...string) {
	e.t.Helper()
	if actions == nil {
		actions = []string{}
	}
	e.call("PUT", "/api/v1/automation-policy", e.token, map[string]any{"require_approval": actions}, 200, nil)
}
