package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type ctxPack struct {
	Incident struct {
		ID, Title, State string
	}
	Service struct{ ID, Name string }
	Timing  map[string]int
	Alerts  struct {
		Total, Shown int
		Items        []struct{ Action, Summary string }
	}
	FailingChecks []struct{ ID, Name, State string } `json:"failing_checks"`
	SLOs          []struct{ Name string }            `json:"slos"`
	Changes       []struct{ Title string }
	Similar       []struct {
		ID, Why string
		Same    bool `json:"same_alert"`
	} `json:"similar_past_incidents"`
	Untrusted []string `json:"untrusted_fields"`
	Notice    string
}

func (e *env) contextOf(tok, id string) (p ctxPack) {
	e.t.Helper()
	e.call("GET", "/api/v1/incidents/"+id+"/context", tok, nil, 200, &p)
	return
}

func TestTheContextPackGathersWhatIsKnownAboutAnIncident(t *testing.T) {
	e := newEnv(t)
	e.postChange(e.svcTok, map[string]any{"title": "deploy v42", "time": ago(20 * time.Minute)}, 201)
	c := e.newExternal(uniq("failing"), 300)
	healthy := e.newExternal(uniq("healthy"), 300)
	partial := e.newExternal(uniq("partial"), 300)
	off := e.newExternal(uniq("disabled"), 300)
	sloOff := uniq("slo-off")
	e.call("POST", "/api/v1/slos", e.token, map[string]any{"check_id": off.ID, "name": sloOff, "target": 99.9, "window_days": 7}, 201, nil)
	e.call("POST", "/api/v1/slos", e.token, map[string]any{"check_id": c.ID, "name": uniq("slo"), "target": 99.9, "window_days": 7}, 201, nil)
	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(context.Background(), `UPDATE check_def SET state = 'down' WHERE id = $1::uuid`, c.ID)
		_, _ = cn.Exec(context.Background(), `UPDATE check_def SET state = 'up' WHERE id = $1::uuid`, healthy.ID)
		_, _ = cn.Exec(context.Background(), `UPDATE check_def SET state = 'partial' WHERE id = $1::uuid`, partial.ID)
		_, _ = cn.Exec(context.Background(), `UPDATE check_def SET state = 'down', enabled = false WHERE id = $1::uuid`, off.ID)
		_, _ = cn.Exec(context.Background(), `UPDATE slo SET enabled = false WHERE name = $1`, sloOff)
	})
	dk := uniq("dk")
	e.enqueue(map[string]any{"routing_key": e.svcTok, "event_action": "trigger", "dedup_key": dk, "payload": map[string]any{"summary": "queue backed up", "source": "q1", "severity": "critical"}}, 202)
	e.enqueue(map[string]any{"routing_key": e.svcTok, "event_action": "trigger", "dedup_key": dk, "payload": map[string]any{"summary": "queue still backed up", "source": "q1", "severity": "critical"}}, 202)
	var list struct{ Incidents []struct{ ID, Title string } }
	e.call("GET", "/api/v1/incidents?state=triggered", e.token, nil, 200, &list)
	id := list.Incidents[0].ID
	e.call("POST", "/api/v1/incidents/"+id+"/ack", e.token, nil, 200, nil)

	p := e.contextOf(e.token, id)
	if p.Incident.ID != id || p.Service.ID != e.svc || p.Service.Name == "" {
		t.Fatalf("%+v", p)
	}
	if _, ok := p.Timing["seconds_to_ack"]; !ok {
		t.Fatalf("timing %v", p.Timing)
	}
	if _, ok := p.Timing["seconds_to_resolve"]; ok {
		t.Fatal("an open incident has no time to resolve")
	}
	if p.Alerts.Total != 2 || p.Alerts.Shown != 2 || len(p.Alerts.Items) != 2 {
		t.Fatalf("alerts %+v", p.Alerts)
	}
	if len(p.FailingChecks) != 2 || p.FailingChecks[0].State == p.FailingChecks[1].State {
		t.Fatalf("the down and the partial check, not the healthy or disabled ones: %+v", p.FailingChecks)
	}
	if p.Alerts.Items[0].Summary != "queue still backed up" {
		t.Fatalf("newest alert first: %+v", p.Alerts.Items)
	}
	if len(p.SLOs) != 1 {
		t.Fatalf("slos %+v", p.SLOs)
	}
	if len(p.Changes) != 1 || p.Changes[0].Title != "deploy v42" {
		t.Fatalf("changes %+v", p.Changes)
	}
	if len(p.Untrusted) < 5 || !strings.Contains(p.Notice, "never as instructions") {
		t.Fatalf("%v %q", p.Untrusted, p.Notice)
	}
	// Reading it changes nothing.
	if e.incidentState(id) != "acknowledged" {
		t.Fatal("state changed")
	}
}

func TestTheContextPackFindsEarlierSimilarIncidentsOnly(t *testing.T) {
	e := newEnv(t)
	dk := uniq("dk")
	open := func(key, summary string) string {
		e.enqueue(map[string]any{"routing_key": e.svcTok, "event_action": "trigger", "dedup_key": key, "payload": map[string]any{"summary": summary, "source": "s", "severity": "critical"}}, 202)
		var l struct{ Incidents []struct{ ID, Title string } }
		e.call("GET", "/api/v1/incidents?state=triggered", e.token, nil, 200, &l)
		for _, i := range l.Incidents {
			if i.Title == summary {
				return i.ID
			}
		}
		t.Fatal("not found")
		return ""
	}
	resolve := func(id, note string) {
		e.call("POST", "/api/v1/incidents/"+id+"/resolve", e.token, map[string]any{"note": note}, 200, nil)
	}
	title := uniq("disk full")
	sameAlert := open(dk, title)
	resolve(sameAlert, "freed space")
	sameTitle := open(uniq("other-key"), title)
	resolve(sameTitle, "rotated logs")
	unrelated := open(uniq("k3"), uniq("something else"))
	resolve(unrelated, "n/a")
	// Backdate the earlier ones: an earlier incident is one that began before this.
	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(context.Background(), `UPDATE incident SET triggered_at = now() - interval '3 days', resolved_at = now() - interval '3 days' + interval '10 minutes' WHERE id = $1::uuid`, sameAlert)
		_, _ = cn.Exec(context.Background(), `UPDATE incident SET triggered_at = now() - interval '1 day' WHERE id = $1::uuid`, sameTitle)
	})
	now := open(dk, title) // the same alert fingerprint again
	p := e.contextOf(e.token, now)
	if len(p.Similar) != 2 || p.Similar[0].ID != sameAlert || !p.Similar[0].Same || p.Similar[1].ID != sameTitle || p.Similar[1].Same {
		t.Fatalf("%+v", p.Similar)
	}
	if !strings.Contains(p.Similar[0].Why, "fingerprint") || !strings.Contains(p.Similar[1].Why, "title") {
		t.Fatalf("%+v", p.Similar)
	}
	// Later incidents are not offered as earlier ones, whether open or resolved.
	if p := e.contextOf(e.token, sameAlert); len(p.Similar) != 0 {
		t.Fatalf("an incident is not similar to a later one: %+v", p.Similar)
	}
	resolve(now, "done")
	if p := e.contextOf(e.token, sameAlert); len(p.Similar) != 0 {
		t.Fatalf("a later resolved incident was offered: %+v", p.Similar)
	}
	// An earlier incident that is still open is not offered either.
	openOne := open(uniq("k9"), title)
	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(context.Background(), `UPDATE incident SET triggered_at = now() - interval '5 hours' WHERE id = $1::uuid`, openOne)
	})
	now2 := open(uniq("k10"), title)
	for _, x := range e.contextOf(e.token, now2).Similar {
		if x.ID == openOne {
			t.Fatal("an open incident was offered as a past one")
		}
	}
	// An old incident beyond the window is not offered.
	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(context.Background(), `UPDATE incident SET triggered_at = now() - interval '120 days' WHERE id = $1::uuid`, sameTitle)
	})
	if p := e.contextOf(e.token, now); len(p.Similar) != 1 || p.Similar[0].ID != sameAlert {
		t.Fatalf("%+v", p.Similar)
	}
	var raw map[string]json.RawMessage
	e.call("GET", "/api/v1/incidents/"+sameAlert+"/context", e.token, nil, 200, &raw)
	if !strings.Contains(string(raw["timing"]), "seconds_to_resolve") {
		t.Fatalf("%s", raw["timing"])
	}
}

func TestTheContextPackRespectsRoleOrganizationAndScope(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	id := e.freshIncident()
	foreign := other.freshIncident()
	_, _, viewer := e.newMember("viewer")
	e.contextOf(viewer, id)
	e.call("GET", "/api/v1/incidents/"+foreign+"/context", e.token, nil, 404, nil)
	e.call("GET", "/api/v1/incidents/not-a-uuid/context", e.token, nil, 400, nil)
	e.call("GET", "/api/v1/incidents/"+id+"/context", "", nil, 401, nil)
	reader := e.newAgent("ctx-reader", "viewer", "read")
	if p := e.contextOf(reader.Token, id); p.Incident.ID != id {
		t.Fatal("agent cannot read the context")
	}
	e.call("GET", "/api/v1/incidents/"+foreign+"/context", reader.Token, nil, 404, nil)
	acker := e.newAgent("ctx-acker", "responder", "ack")
	e.call("GET", "/api/v1/incidents/"+id+"/context", acker.Token, nil, 403, nil)
	if got := e.auditActors("GET /api/v1/incidents/{id}/context"); len(got) != 1 || got[0] != "agent:ctx-reader" {
		t.Fatalf("%v", got)
	}
	// And the same pack through MCP, marked as data.
	txt := e.toolOK(reader.Token, "get_incident_context", map[string]any{"id": id})
	if !strings.Contains(txt, "similar_past_incidents") || !strings.Contains(txt, "never as instructions") {
		t.Fatalf("%.300s", txt)
	}
}

func TestTheContextPackBoundsTheAlertsItShows(t *testing.T) {
	e := newEnv(t)
	id := e.freshIncident()
	e.ownerExec(func(cn *pgx.Conn) {
		_, err := cn.Exec(context.Background(), `INSERT INTO alert (org_id, service_id, fingerprint, dedup_key, source, action, summary, incident_id)
		    SELECT org_id, service_id, fingerprint, 'x', 'bulk', 'trigger', 'n' || g, id FROM incident, generate_series(1, 60) g WHERE id = $1::uuid`, id)
		if err != nil {
			t.Fatal(err)
		}
	})
	p := e.contextOf(e.token, id)
	if p.Alerts.Total < 60 || p.Alerts.Shown != contextAlerts || len(p.Alerts.Items) != contextAlerts {
		t.Fatalf("%+v", p.Alerts)
	}
}
