package api

import (
	"context"
	"testing"

	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

func TestIncidentResponse(t *testing.T) {
	e := newEnv(t)
	uid, token := e.newResponder()
	id := e.freshIncident()
	path := "/api/v1/incidents/" + id
	bulk := ruleBody{"action": "ack", "ids": []string{id}, "request_id": id}
	e.call("POST", "/api/v1/incidents/bulk", token, bulk, 200, nil)
	route := func(kind, target, request string, status int) {
		e.call("POST", path+"/route", token, ruleBody{"kind": kind, "target_id": target, "request_id": request}, status, nil)
	}
	e.call("POST", path+"/route", token, ruleBody{"kind": "commander", "request_id": id}, 400, nil)
	route("commander", e.svc, id, 404)
	route("commander", uid, id, 200)
	e.call("POST", path+"/route", token, ruleBody{"kind": "priority", "priority": "P6", "request_id": e.policy}, 400, nil)
	e.call("POST", path+"/route", token, ruleBody{"kind": "priority", "priority": "P5", "request_id": e.policy}, 200, nil)
	for range 2 {
		route("responder", e.user, e.user, 202)
	}
	var got struct{ Incident incidentJSON }
	e.call("GET", path, token, nil, 200, &got)
	i := got.Incident
	if i.State != "acknowledged" || i.Urgency != "high" || i.Priority != "P5" || i.CommanderID != uid || len(i.ResponderIDs) != 1 || i.ResponderIDs[0] != e.user {
		t.Fatal(i)
	}
	if e.count("SELECT count(*) FROM timer WHERE subject_id=$1 AND kind='ack_expire'", id) != 1 || e.count("SELECT count(*) FROM incident_event WHERE incident_id=$1 AND kind='manual_route'", id) != 3 {
		t.Fatal("lost expiry or wrong action count")
	}
	if e.count("SELECT count(*) FROM incident_event WHERE incident_id=$1 AND kind='escalated'", id) != 0 {
		t.Fatal("additional responder emitted policy escalation")
	}
	if deliveries := e.deliver(false, "https://od.test"); len(deliveries) != 1 || deliveries[0].Notification.UserID != e.user {
		t.Fatal(deliveries)
	}
	route("commander", "", e.org, 200)
	e.call("POST", path+"/route", token, ruleBody{"kind": "priority", "priority": "", "request_id": uid}, 200, nil)
	if e.count("SELECT count(*) FROM incident WHERE id=$1 AND priority IS NULL AND commander_id IS NULL AND state='acknowledged'", id) != 1 {
		t.Fatal("failed to clear command and priority")
	}
	route("user", e.user, e.svc, 202)
	var result struct{ Results map[string]string }
	e.call("POST", "/api/v1/incidents/bulk", token, bulk, 200, &result)
	if result.Results[id] != "unchanged" || e.count("SELECT count(*) FROM incident WHERE id=$1 AND state='triggered'", id) != 1 {
		t.Fatal(result)
	}
	bulk["action"] = "resolve"
	e.call("POST", "/api/v1/incidents/bulk", token, bulk, 200, &result)
	if result.Results[id] != "conflict" || e.count("SELECT count(*) FROM audit_log WHERE subject=$1 AND action='incident.bulk.ack' AND detail_json->>'request_id'=$1", id) != 1 {
		t.Fatal(result)
	}
	if err := e.store.InTenant(t.Context(), e.org, e.user, func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(t.Context(), "UPDATE membership SET role='viewer' WHERE user_id=$1", uid)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	route("next", "", e.org, 403)
	e.call("POST", "/api/v1/incidents/bulk", token, bulk, 403, nil)
	e.call("POST", path+"/route", e.token, ruleBody{"kind": "responder", "target_id": uid, "request_id": e.org}, 404, nil)
}

func TestManualRouteFencesRunningTimer(t *testing.T) {
	e := newEnv(t)
	id := e.freshIncident()
	handlers := e.s.Engine.Handlers()
	escalate := handlers["escalate"]
	handlers["escalate"] = func(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
		err := e.store.InTenant(ctx, e.org, e.user, func(tx tenancy.TenantTx) error {
			return e.s.Engine.Route(ctx, tx, id, "user:"+e.user, id, "user", e.user)
		})
		if err != nil {
			t.Error(err)
			return timerq.Done, err
		}
		return escalate(ctx, h)
	}
	worker := timerq.Worker{Store: e.store, ID: "stale", ClaimPool: e.claim, Handlers: handlers}
	if _, err := worker.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e.count("SELECT count(*) FROM notification WHERE incident_id=$1 AND step_index=-1 AND state='pending'", id) != 1 ||
		e.count("SELECT count(*) FROM incident_event WHERE incident_id=$1 AND kind='escalated'", id) != 1 ||
		e.count("SELECT count(*) FROM timer WHERE subject_id=$1 AND kind='escalate'", id) != 1 {
		t.Fatal("stale worker overwrote reassignment")
	}
}
