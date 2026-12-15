package api

import (
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/timerq"
)

func TestManualIncident(t *testing.T) {
	e := newEnv(t)
	const path = "/api/v1/incidents"
	responder := e.makeMember("responder")
	in := map[string]string{"service_id": e.svc, "title": "Checkout outage", "summary": "Customer report", "urgency": "high", "dedup_key": "checkout"}
	e.call("POST", path, "", in, 401, nil)
	e.call("POST", path, e.makeMember("viewer"), in, 403, nil)
	for k, v := range map[string]string{"title": "  ", "urgency": "medium", "service_id": "bad"} {
		old := in[k]
		in[k] = v
		e.call("POST", path, responder, in, 400, nil)
		in[k] = old
	}
	in["service_id"] = "00000000-0000-0000-0000-000000000000"
	e.call("POST", path, responder, in, 404, nil)
	in["service_id"] = e.svc
	e.archive(e.svc, true, 200)
	if body := e.call("POST", path, responder, in, 409, nil); !strings.Contains(string(body), "archived") {
		t.Fatal(string(body))
	}
	e.archive(e.svc, false, 200)
	var result struct {
		ID     string `json:"incident_id"`
		Status string
		Key    string `json:"dedup_key"`
	}
	e.call("POST", path, responder, in, 202, &result)
	if result.ID == "" || result.Status != "triggered" || result.Key != "checkout" {
		t.Fatal(result)
	}
	id := result.ID
	worker := timerq.Worker{Store: e.store, ID: "manual", ClaimPool: e.claim, Handlers: e.s.Engine.Handlers()}
	if n, err := worker.RunOnce(t.Context()); err != nil || n != 1 {
		t.Fatalf("escalation: %d, %v", n, err)
	}
	if e.count("SELECT count(*) FROM incident WHERE id=$1 AND title='Checkout outage' AND source='manual' AND urgency='high'", id) != 1 ||
		e.count("SELECT count(*) FROM alert WHERE incident_id=$1 AND summary='Customer report'", id) != 1 ||
		e.count("SELECT count(*) FROM notification WHERE incident_id=$1 AND state='pending'", id) != 1 {
		t.Fatal("missing incident, summary or page")
	}
	var audit struct {
		Entries []struct {
			Action, Subject string
			Name            string `json:"actor_name"`
		}
	}
	e.call("GET", "/api/v1/audit", e.token, nil, 200, &audit)
	found := 0
	for _, entry := range audit.Entries {
		if entry.Action == "POST "+path {
			found++
			if entry.Subject != id || entry.Name != "responder" {
				t.Fatal(entry)
			}
		}
	}
	if found != 1 {
		t.Fatalf("got %d creation audit entries", found)
	}
	e.call("POST", path, responder, in, 202, &result)
	if result.ID != id || result.Status != "deduped" {
		t.Fatal(result)
	}

	delete(in, "summary")
	delete(in, "dedup_key")
	in["urgency"] = "low"
	e.call("POST", path, responder, in, 202, &result)
	if result.ID == id || result.Key == "" || e.count("SELECT count(*) FROM alert WHERE incident_id=$1 AND summary='Checkout outage' AND dedup_key=$2", result.ID, result.Key) != 1 {
		t.Fatal(result)
	}
}
