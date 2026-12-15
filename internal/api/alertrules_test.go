package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
)

type ruleBody = map[string]any

func (e *env) rule(extra ruleBody) string {
	e.t.Helper()
	body := ruleBody{"service_id": e.svc, "name": uniq("r"), "action": "apply"}
	for k, v := range extra {
		body[k] = v
	}
	var out struct{ ID string }
	e.call("POST", "/api/v1/alert-rules", e.token, body, 201, &out)
	return out.ID
}

func (e *env) ruleErr(extra ruleBody, want string) {
	e.t.Helper()
	body := ruleBody{"service_id": e.svc, "name": uniq("r"), "action": "apply"}
	for k, v := range extra {
		body[k] = v
	}
	if b := e.call("POST", "/api/v1/alert-rules", e.token, body, 400, nil); !strings.Contains(string(b), want) {
		e.t.Fatalf("want error containing %q, got %s", want, b)
	}
}

func (e *env) newService(name string) (id, tok string) {
	e.t.Helper()
	var svc struct {
		ID  string `json:"id"`
		Tok string `json:"ingest_token"`
	}
	e.call("POST", "/api/v1/services", e.token, ruleBody{"name": name, "slug": uniq("s"), "escalation_policy_id": e.policy}, 201, &svc)
	return svc.ID, svc.Tok
}

// send posts an alert to a service with a payload, so rules can look inside it.
func (e *env) send(tok string, body ruleBody) (status, incident string) {
	e.t.Helper()
	var out struct {
		Status     string `json:"status"`
		IncidentID string `json:"incident_id"`
	}
	if _, ok := body["action"]; !ok {
		body["action"] = "trigger"
	}
	e.call("POST", "/api/v1/alerts", tok, body, 202, &out)
	return out.Status, out.IncidentID
}

func (e *env) incidentView(id string) (service, urgency, severity string) {
	e.t.Helper()
	var r struct {
		Incident struct {
			ServiceID string `json:"service_id"`
			Urgency   string `json:"urgency"`
			Severity  string `json:"severity"`
		}
	}
	e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, &r)
	return r.Incident.ServiceID, r.Incident.Urgency, r.Incident.Severity
}

func TestSuppressRuleDropsTheAlertWithoutAnIncident(t *testing.T) {
	e := newEnv(t)
	e.rule(ruleBody{"action": "suppress", "conditions": []ruleBody{{"field": "$.labels.env", "op": "eq", "value": "staging"}}})
	st, id := e.send(e.svcTok, ruleBody{"dedup_key": "a", "summary": "x", "severity": "critical", "details": ruleBody{"labels": ruleBody{"env": "staging"}}})
	if st != "filtered" || id != "" {
		t.Fatalf("got %q %q", st, id)
	}
	if n := len(e.openIncidents()); n != 0 {
		t.Fatalf("a suppressed alert opened %d incidents", n)
	}
	// A different environment still pages.
	if st, id := e.send(e.svcTok, ruleBody{"dedup_key": "b", "summary": "x", "severity": "critical", "details": ruleBody{"labels": ruleBody{"env": "prod"}}}); st != "triggered" || id == "" {
		t.Fatalf("prod alert: %q %q", st, id)
	}
}

func TestSuppressRuleDoesNotStrandAnIncidentOpenedBeforeIt(t *testing.T) {
	e := newEnv(t)
	st, id := e.alert("trigger", "disk")
	if st != "triggered" {
		t.Fatal(st)
	}
	e.rule(ruleBody{"action": "suppress", "conditions": []ruleBody{{"field": "source", "op": "exists"}}})
	if st, _ := e.alert("resolve", "disk"); st != "resolved" || e.stateOf(id) != "resolved" {
		t.Fatalf("resolve must still close the incident that was already open, got %q / %s", st, e.stateOf(id))
	}
	if st, _ := e.alert("trigger", "disk2"); st != "filtered" {
		t.Fatalf("new alerts are dropped, got %q", st)
	}
}

func TestRuleSetsUrgencyAndSeverity(t *testing.T) {
	e := newEnv(t)
	e.rule(ruleBody{"conditions": []ruleBody{{"field": "summary", "op": "contains", "value": "batch"}}, "set_urgency": "low", "set_severity": "warning"})
	_, id := e.send(e.svcTok, ruleBody{"dedup_key": "j", "summary": "nightly batch slow", "severity": "critical", "urgency": "high"})
	if _, urg, sev := e.incidentView(id); urg != "low" || sev != "warning" {
		t.Fatalf("urgency %s severity %s", urg, sev)
	}
	if !e.hasEvent(id, "rule_applied") {
		t.Fatal("the incident timeline must say a rule changed it")
	}
	_, id2 := e.send(e.svcTok, ruleBody{"dedup_key": "k", "summary": "checkout down", "severity": "critical", "urgency": "high"})
	if _, urg, sev := e.incidentView(id2); urg != "high" || sev != "critical" || e.hasEvent(id2, "rule_applied") {
		t.Fatalf("an alert no rule matches is untouched: %s %s", urg, sev)
	}
}

func TestRuleRoutesToAnotherServiceAndItsPolicy(t *testing.T) {
	e := newEnv(t)
	dbSvc, _ := e.newService("database")
	e.rule(ruleBody{"conditions": []ruleBody{{"field": "$.labels.team", "op": "eq", "value": "dba"}}, "route_service_id": dbSvc})
	_, id := e.send(e.svcTok, ruleBody{"dedup_key": "q", "summary": "replica lag", "severity": "critical", "details": ruleBody{"labels": ruleBody{"team": "dba"}}})
	if svc, _, _ := e.incidentView(id); svc != dbSvc {
		t.Fatalf("incident is on %s, want the routed service %s", svc, dbSvc)
	}
	// The resolve finds the same incident, because it is routed the same way.
	if st, rid := e.send(e.svcTok, ruleBody{"action": "resolve", "dedup_key": "q", "details": ruleBody{"labels": ruleBody{"team": "dba"}}}); st != "resolved" || rid != id {
		t.Fatalf("resolve: %q %q (want %q)", st, rid, id)
	}
	if !e.hasEvent(id, "rule_applied") {
		t.Fatal("missing rule_applied")
	}
}

func TestRoutedAlertsAreNotRunThroughTheTargetsRulesAgain(t *testing.T) {
	e := newEnv(t)
	dbSvc, dbTok := e.newService("database")
	// The target would drop everything if rules were applied to it a second time.
	var out struct{ ID string }
	e.call("POST", "/api/v1/alert-rules", e.token, ruleBody{"service_id": dbSvc, "name": "drop all", "action": "suppress", "conditions": []ruleBody{{"field": "source", "op": "exists"}}}, 201, &out)
	e.rule(ruleBody{"route_service_id": dbSvc, "conditions": []ruleBody{{"field": "source", "op": "exists"}}})
	if st, id := e.send(e.svcTok, ruleBody{"dedup_key": "z", "summary": "x", "severity": "critical"}); st != "triggered" || id == "" {
		t.Fatalf("routed alert: %q %q", st, id)
	}
	// Sent directly to the target, its own rule applies.
	if st, _ := e.send(dbTok, ruleBody{"dedup_key": "z2", "summary": "x", "severity": "critical"}); st != "filtered" {
		t.Fatalf("direct: %q", st)
	}
}

func TestGroupingMergesRelatedAlertsIntoOneIncident(t *testing.T) {
	e := newEnv(t)
	e.rule(ruleBody{"group_by": []string{"$.labels.cluster"}, "conditions": []ruleBody{{"field": "source", "op": "exists"}}})
	send := func(dedup, cluster string) (string, string) {
		return e.send(e.svcTok, ruleBody{"dedup_key": dedup, "summary": "pod " + dedup + " crashing", "severity": "critical",
			"details": ruleBody{"labels": ruleBody{"cluster": cluster}}})
	}
	st1, id1 := send("pod-1", "eu-1")
	st2, id2 := send("pod-2", "eu-1")
	st3, id3 := send("pod-3", "eu-1")
	if st1 != "triggered" || st2 != "deduped" || st3 != "deduped" || id1 != id2 || id1 != id3 {
		t.Fatalf("one cluster must be one incident: %s/%s %s/%s %s/%s", st1, id1, st2, id2, st3, id3)
	}
	if _, other := send("pod-9", "us-1"); other == id1 || other == "" {
		t.Fatal("a different cluster must be a different incident")
	}
	if n := len(e.openIncidents()); n != 2 {
		t.Fatalf("%d open incidents, want 2", n)
	}
	// One member clearing does not close the group.
	if st, rid := e.send(e.svcTok, ruleBody{"action": "resolve", "dedup_key": "pod-1", "details": ruleBody{"labels": ruleBody{"cluster": "eu-1"}}}); st != "ignored" || rid != id1 {
		t.Fatalf("resolve of one member: %q %q", st, rid)
	}
	if e.stateOf(id1) == "resolved" {
		t.Fatal("a grouped incident must not auto-resolve when one member clears")
	}
	if !e.hasEvent(id1, "resolve_received") || !e.hasEvent(id1, "alert_appended") {
		t.Fatal("the timeline must record each member")
	}
	// A human can still resolve it.
	e.call("POST", "/api/v1/incidents/"+id1+"/resolve", e.token, nil, 200, nil)
	if e.stateOf(id1) != "resolved" {
		t.Fatal("manual resolve")
	}
	// Once resolved, the next alert in the group opens a fresh incident.
	if st, nid := send("pod-4", "eu-1"); st != "triggered" || nid == id1 {
		t.Fatalf("after resolve: %q %q", st, nid)
	}
}

func TestRulesAreTriedInOrderAndTheFirstMatchWins(t *testing.T) {
	e := newEnv(t)
	cond := []ruleBody{{"field": "source", "op": "exists"}}
	e.rule(ruleBody{"name": "second", "position": 20, "set_urgency": "high", "conditions": cond})
	first := e.rule(ruleBody{"name": "first", "position": 10, "set_urgency": "low", "conditions": cond})
	_, id := e.send(e.svcTok, ruleBody{"dedup_key": "o", "summary": "x", "severity": "critical", "urgency": "high"})
	if _, urg, _ := e.incidentView(id); urg != "low" {
		t.Fatalf("position 10 must win, got urgency %s", urg)
	}
	// Disabling it lets the next rule decide.
	e.call("PATCH", "/api/v1/alert-rules/"+first, e.token, ruleBody{"enabled": false}, 200, nil)
	_, id2 := e.send(e.svcTok, ruleBody{"dedup_key": "o2", "summary": "x", "severity": "critical", "urgency": "low"})
	if _, urg, _ := e.incidentView(id2); urg != "high" {
		t.Fatalf("with the first disabled the second applies, got %s", urg)
	}
}

func TestRuleExpiryIsJudgedByTheDatabaseClock(t *testing.T) {
	e := newEnv(t)
	id := e.rule(ruleBody{"action": "suppress", "conditions": []ruleBody{{"field": "source", "op": "exists"}}, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	if st, _ := e.alert("trigger", "w1"); st != "filtered" {
		t.Fatalf("before expiry: %q", st)
	}
	e.backdateRuleExpiry(id)
	if st, _ := e.alert("trigger", "w2"); st != "triggered" {
		t.Fatalf("after expiry the rule must no longer apply, got %q", st)
	}
	var list struct {
		Rules []struct {
			ID      string `json:"id"`
			Expired bool   `json:"expired"`
		} `json:"alert_rules"`
	}
	e.call("GET", "/api/v1/alert-rules?service_id="+e.svc, e.token, nil, 200, &list)
	if len(list.Rules) != 1 || !list.Rules[0].Expired {
		t.Fatalf("%+v", list.Rules)
	}
}

func TestRuleValidationAndPatchRevalidation(t *testing.T) {
	e := newEnv(t)
	e.ruleErr(ruleBody{"action": "suppress"}, "needs at least one condition")
	e.ruleErr(ruleBody{"action": "apply"}, "must do something")
	e.ruleErr(ruleBody{"set_urgency": "medium"}, "high or low")
	e.ruleErr(ruleBody{"set_urgency": "low", "conditions": []ruleBody{{"field": "colour", "op": "eq", "value": "x"}}}, "field")
	e.ruleErr(ruleBody{"set_urgency": "low", "conditions": []ruleBody{{"field": "summary", "op": "regex", "value": "("}}}, "pattern")
	e.ruleErr(ruleBody{"set_urgency": "low", "route_service_id": e.svc}, "itself")
	e.ruleErr(ruleBody{"set_urgency": "low", "expires_at": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}, "past")
	e.ruleErr(ruleBody{"set_urgency": "low", "route_service_id": "00000000-0000-0000-0000-000000000000"}, "unknown service")
	e.call("POST", "/api/v1/alert-rules", e.token, ruleBody{"name": "x", "action": "apply", "set_urgency": "low"}, 400, nil)

	good := e.rule(ruleBody{"action": "suppress", "conditions": []ruleBody{{"field": "source", "op": "eq", "value": "x"}}})
	// A patch that would make a stored rule invalid is refused, not stored.
	if b := e.call("PATCH", "/api/v1/alert-rules/"+good, e.token, ruleBody{"conditions": []ruleBody{}}, 400, nil); !strings.Contains(string(b), "at least one condition") {
		t.Fatalf("%s", b)
	}
	if b := e.call("PATCH", "/api/v1/alert-rules/"+good, e.token, ruleBody{"set_urgency": "low"}, 400, nil); !strings.Contains(string(b), "cannot also") {
		t.Fatalf("%s", b)
	}
	e.call("PATCH", "/api/v1/alert-rules/"+good, e.token, ruleBody{"name": "renamed"}, 200, nil)
	e.call("PATCH", "/api/v1/alert-rules/00000000-0000-0000-0000-000000000000", e.token, ruleBody{"name": "x"}, 404, nil)
	e.call("DELETE", "/api/v1/alert-rules/"+good, e.token, nil, 200, nil)
	e.call("DELETE", "/api/v1/alert-rules/"+good, e.token, nil, 404, nil)
}

func TestAtMostFiftyRulesPerService(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < maxRulesPerService; i++ {
		e.rule(ruleBody{"set_urgency": "low"})
	}
	e.ruleErr(ruleBody{"set_urgency": "low"}, "at most 50")
}

func TestRulesAreTenantIsolatedAndManagerOnly(t *testing.T) {
	a := newEnv(t)
	b := newEnv(t)
	id := a.rule(ruleBody{"action": "suppress", "conditions": []ruleBody{{"field": "source", "op": "exists"}}})
	var list struct {
		Rules []struct{ ID string } `json:"alert_rules"`
	}
	b.call("GET", "/api/v1/alert-rules", b.token, nil, 200, &list)
	if len(list.Rules) != 0 {
		t.Fatal("another org's rules are visible")
	}
	b.call("PATCH", "/api/v1/alert-rules/"+id, b.token, ruleBody{"name": "mine now"}, 404, nil)
	b.call("DELETE", "/api/v1/alert-rules/"+id, b.token, nil, 404, nil)
	// A rule in org A must not affect org B's alerts.
	if st, _ := b.alert("trigger", "same"); st != "triggered" {
		t.Fatalf("org B alert: %q", st)
	}
	// Creating a rule against another org's service is refused.
	b.call("POST", "/api/v1/alert-rules", b.token, ruleBody{"service_id": a.svc, "name": "x", "action": "apply", "set_urgency": "low"}, 400, nil)
	_, responder := a.newResponder()
	a.call("POST", "/api/v1/alert-rules", responder, ruleBody{"service_id": a.svc, "name": "x", "action": "apply", "set_urgency": "low"}, 403, nil)
	a.call("GET", "/api/v1/alert-rules", responder, nil, 200, nil)
}

func (e *env) backdateRuleExpiry(id string) {
	e.t.Helper()
	ctx := context.Background()
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE alert_rule SET expires_at = now() - interval '1 second' WHERE id = $1::uuid`, id)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func TestTwoGroupingRulesNeverMergeEvenWhenTheirGroupValuesMatch(t *testing.T) {
	e := newEnv(t)
	e.rule(ruleBody{"name": "db", "position": 10, "group_by": []string{"$.labels.cluster"}, "conditions": []ruleBody{{"field": "$.labels.tier", "op": "eq", "value": "db"}}})
	e.rule(ruleBody{"name": "web", "position": 20, "group_by": []string{"$.labels.cluster"}, "conditions": []ruleBody{{"field": "$.labels.tier", "op": "eq", "value": "web"}}})
	send := func(dedup, tier string) string {
		_, id := e.send(e.svcTok, ruleBody{"dedup_key": dedup, "summary": dedup, "severity": "critical",
			"details": ruleBody{"labels": ruleBody{"cluster": "eu-1", "tier": tier}}})
		return id
	}
	if a, b := send("d1", "db"), send("w1", "web"); a == "" || a == b {
		t.Fatalf("same cluster but different rules must be different incidents: %q %q", a, b)
	}
}

func TestGroupingWindow(t *testing.T) {
	e := newEnv(t)
	e.ruleErr(ruleBody{"group_window_seconds": 30, "set_urgency": "high"}, "requires group_by")
	for _, n := range []int{-1, 604801} {
		e.ruleErr(ruleBody{"group_by": []string{"source"}, "group_window_seconds": n}, "group_window_seconds")
	}
	id := e.rule(ruleBody{"group_by": []string{"source"}, "group_window_seconds": 3600})
	send := func(action string) (string, string) {
		return e.send(e.svcTok, ruleBody{"action": action, "dedup_key": "pod", "summary": "down"})
	}
	_, first := send("trigger")
	if st, rid := send("resolve"); st != "ignored" || rid != first {
		t.Fatalf("member clear: %s %s", st, rid)
	}
	path := "/api/v1/alert-rules/" + id
	e.call("PATCH", path, e.token, ruleBody{"group_window_seconds": 0}, 200, nil)
	if st, _ := send("acknowledge"); st != "ignored" {
		t.Fatal("ack crossed windows")
	}
	if st, second := send("trigger"); st != "triggered" || second == first || len(e.openIncidents()) != 2 {
		t.Fatal("expected two open incidents")
	}
}
