package api

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func (e *env) archive(svc string, on bool, want int) (out struct {
	Note  string `json:"note"`
	Error string `json:"error"`
}) {
	e.t.Helper()
	e.call("PATCH", "/api/v1/services/"+svc, e.token, map[string]any{"archived": on}, want, &out)
	return
}

func (e *env) listedServices(query string) map[string]bool {
	e.t.Helper()
	var l struct {
		Services []struct {
			ID       string
			Archived bool
		}
	}
	e.call("GET", "/api/v1/services"+query, e.token, nil, 200, &l)
	m := map[string]bool{}
	for _, s := range l.Services {
		m[s.ID] = s.Archived
	}
	return m
}

func (e *env) newTCPCheck(svc string) string {
	e.t.Helper()
	var c struct{ ID string }
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": svc, "name": uniq("c"), "kind": "tcp", "target": "127.0.0.1:9"}, 201, &c)
	return c.ID
}

func TestArchivedServiceIsHiddenButShownOnRequestAndComesBack(t *testing.T) {
	e := newEnv(t)
	a, _ := e.newService(uniq("old"))
	e.archive(a, true, 200)
	if _, ok := e.listedServices("")[a]; ok {
		t.Fatal("an archived service must be left out of the default list (and so of pickers)")
	}
	if arch, ok := e.listedServices("?archived=include")[a]; !ok || !arch {
		t.Fatalf("include should list it, marked archived: %v %v", ok, arch)
	}
	only := e.listedServices("?archived=only")
	if _, ok := only[a]; !ok || len(only) < 1 {
		t.Fatal("only should list it")
	}
	if _, ok := only[e.svc]; ok {
		t.Fatal("only must not list active services")
	}
	e.call("GET", "/api/v1/services?archived=bogus", e.token, nil, 400, nil)

	note := e.archive(a, false, 200).Note
	if !strings.Contains(note, "unarchived") {
		t.Fatal(note)
	}
	if arch, ok := e.listedServices("")[a]; !ok || arch {
		t.Fatal("unarchive should restore it to the list")
	}
	// Repeating either is a harmless no-op.
	if e.archive(a, false, 200).Note != "" {
		t.Fatal("unarchiving an active service says nothing")
	}
}

func TestArchivedServiceRejectsAlertsFromEverySourceAndRecordsNothing(t *testing.T) {
	e := newEnv(t)
	a, tok := e.newService(uniq("old"))
	e.archive(a, true, 200)

	var r struct{ Error string }
	e.call("POST", "/api/v1/alerts", tok, map[string]any{"action": "trigger", "dedup_key": "x", "summary": "boom"}, 409, &r)
	if !strings.Contains(r.Error, "archived") || !strings.Contains(r.Error, "unarchive") {
		t.Fatalf("the error should say why and what to do: %q", r.Error)
	}
	e.call("POST", "/v2/enqueue", "", map[string]any{"routing_key": tok, "event_action": "trigger", "dedup_key": "x", "payload": map[string]any{"summary": "boom", "source": "s", "severity": "critical"}}, 409, nil)
	e.call("POST", "/api/v1/alertmanager", tok, map[string]any{"status": "firing", "alerts": []map[string]any{{"status": "firing", "labels": map[string]string{"alertname": "Boom"}}}}, 409, nil)

	if n := e.count(`SELECT count(*) FROM alert WHERE service_id = $1::uuid`, a); n != 0 {
		t.Fatalf("%d alerts recorded for an archived service", n)
	}
	if n := e.count(`SELECT count(*) FROM incident WHERE service_id = $1::uuid`, a); n != 0 {
		t.Fatalf("%d incidents for an archived service", n)
	}
	e.archive(a, false, 200)
	e.call("POST", "/api/v1/alerts", tok, map[string]any{"action": "trigger", "dedup_key": "x", "summary": "boom"}, 202, nil)
}

func TestAlertRoutedToAnArchivedServiceByARuleIsNotPaged(t *testing.T) {
	e := newEnv(t)
	dest, _ := e.newService(uniq("dest"))
	e.rule(ruleBody{"route_service_id": dest, "conditions": []ruleBody{{"field": "source", "op": "exists"}}})
	e.archive(dest, true, 200)
	var r struct{ Error string }
	e.call("POST", "/api/v1/alerts", e.svcTok, map[string]any{"action": "trigger", "dedup_key": "routed", "summary": "x"}, 409, &r)
	if !strings.Contains(r.Error, "archived") || !strings.Contains(r.Error, "rule") {
		t.Fatalf("an alert routed into an archived service must be refused and say why: %q", r.Error)
	}
	if n := e.count(`SELECT count(*) FROM incident WHERE service_id = $1::uuid`, dest); n != 0 {
		t.Fatal("an incident was opened on the archived service")
	}
}

func TestAServiceWithAnOpenIncidentCannotBeArchivedUntilItIsResolved(t *testing.T) {
	e := newEnv(t)
	a, tok := e.newService(uniq("busy"))
	_, inc := e.send(tok, ruleBody{"action": "trigger", "dedup_key": "k", "summary": "down", "severity": "critical"})
	if got := e.archive(a, true, 409).Error; !strings.Contains(got, "open incident") {
		t.Fatalf("%q", got)
	}
	if _, ok := e.listedServices("")[a]; !ok {
		t.Fatal("a refused archive must change nothing")
	}
	e.call("POST", "/api/v1/incidents/"+inc+"/resolve", e.token, map[string]any{}, 200, nil)
	e.archive(a, true, 200)
}

func TestTheFallbackServiceCannotBeArchived(t *testing.T) {
	e := newEnv(t)
	fb, _ := e.newService(uniq("fallback"))
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE org SET fallback_service_id = $2::uuid WHERE id = $1::uuid`, e.org, fb); err != nil {
			t.Fatal(err)
		}
	})
	if got := e.archive(fb, true, 409).Error; !strings.Contains(got, "fallback") {
		t.Fatalf("%q", got)
	}
}

func TestArchivingPausesChecksAndHeartbeatsAndUnarchivingResumesOnlyThose(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	a, _ := e.newService(uniq("old"))
	running := e.newTCPCheck(a)
	byHand := e.newTCPCheck(a)
	e.call("PATCH", "/api/v1/checks/"+byHand, e.token, map[string]any{"enabled": false}, 200, nil)
	var hb struct {
		ID string `json:"id"`
	}
	e.call("POST", "/api/v1/heartbeats", e.token, map[string]any{"service_id": a, "name": uniq("job"), "interval_seconds": 60, "grace_seconds": 10}, 201, &hb)

	e.archive(a, true, 200)
	if _, on := e.checkListed(running); on {
		t.Fatal("archiving must pause the service's checks")
	}
	if e.count(`SELECT count(*) FROM check_def WHERE id = $1::uuid AND paused_by_archive`, running) != 1 ||
		e.count(`SELECT count(*) FROM check_def WHERE id = $1::uuid AND paused_by_archive`, byHand) != 0 {
		t.Fatal("only the checks archiving paused are marked")
	}
	// A missed heartbeat on an archived service raises nothing.
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE heartbeat SET expected_by = now() - interval '1 hour' WHERE id = $1::uuid`, hb.ID); err != nil {
			t.Fatal(err)
		}
	})
	e.fastForward("heartbeat_expire")
	e.drain(tw)
	if e.count(`SELECT count(*) FROM incident WHERE service_id = $1::uuid`, a) != 0 || e.count(`SELECT count(*) FROM heartbeat WHERE id = $1::uuid AND state = 'down'`, hb.ID) != 0 {
		t.Fatal("a heartbeat on an archived service must not alert or turn down")
	}

	// Nothing new can be attached, and a check cannot be switched on, while it is archived.
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": a, "name": uniq("c"), "kind": "tcp", "target": "127.0.0.1:9"}, 409, nil)
	e.call("POST", "/api/v1/heartbeats", e.token, map[string]any{"service_id": a, "name": uniq("j"), "interval_seconds": 60}, 409, nil)
	e.call("PATCH", "/api/v1/checks/"+running, e.token, map[string]any{"enabled": true}, 409, nil)

	e.ownerExec(func(c *pgx.Conn) { // it was down when archived, with its incident since resolved by hand
		c.Exec(context.Background(), `UPDATE heartbeat SET state = 'down' WHERE id = $1::uuid`, hb.ID)
	})
	e.archive(a, false, 200)
	if e.count(`SELECT count(*) FROM heartbeat WHERE id = $1::uuid AND state = 'new'`, hb.ID) != 1 {
		t.Fatal("a resumed heartbeat starts over, so its next miss alerts afresh")
	}
	if _, on := e.checkListed(running); !on {
		t.Fatal("unarchiving resumes the checks archiving paused")
	}
	if _, on := e.checkListed(byHand); on {
		t.Fatal("a check someone paused by hand must stay paused")
	}
	var wait float64
	e.ownerExec(func(c *pgx.Conn) {
		if err := c.QueryRow(context.Background(), `SELECT extract(epoch FROM expected_by - now()) FROM heartbeat WHERE id = $1::uuid`, hb.ID).Scan(&wait); err != nil {
			t.Fatal(err)
		}
	})
	if wait < 30 {
		t.Fatalf("a resumed heartbeat starts a fresh period, not %.0fs", wait)
	}
	e.fastForward("heartbeat_expire")
	e.drain(tw)
	if e.count(`SELECT count(*) FROM incident WHERE service_id = $1::uuid`, a) != 0 {
		t.Fatal("the time spent archived must not count as a missed heartbeat")
	}
}

func TestArchivingKeepsHistoryReadableAndIsAudited(t *testing.T) {
	e := newEnv(t)
	a, tok := e.newService(uniq("history"))
	_, inc := e.send(tok, ruleBody{"action": "trigger", "dedup_key": "k", "summary": "was down", "severity": "critical"})
	e.call("POST", "/api/v1/incidents/"+inc+"/resolve", e.token, map[string]any{}, 200, nil)
	e.archive(a, true, 200)

	var d struct {
		Incident struct{ Title, State string }
	}
	e.call("GET", "/api/v1/incidents/"+inc, e.token, nil, 200, &d)
	if d.Incident.State != "resolved" || d.Incident.Title != "was down" {
		t.Fatalf("%+v", d)
	}
	var l struct{ Incidents []struct{ ID string } }
	e.call("GET", "/api/v1/incidents?state=resolved", e.token, nil, 200, &l)
	found := false
	for _, i := range l.Incidents {
		found = found || i.ID == inc
	}
	if !found {
		t.Fatal("the incident list must still show an archived service's history")
	}
	// A service with history cannot be deleted, archived or not.
	var r struct{ Error string }
	e.call("DELETE", "/api/v1/services/"+a, e.token, nil, 409, &r)

	e.archive(a, false, 200)
	var n int
	e.ownerExec(func(c *pgx.Conn) {
		c.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE subject = $1 AND action IN ('service.archive','service.unarchive')`, a).Scan(&n)
	})
	if n != 2 {
		t.Fatalf("%d audit entries, want 2", n)
	}
}

func TestArchivingNeedsTheManageRole(t *testing.T) {
	e := newEnv(t)
	a, _ := e.newService(uniq("x"))
	_, _, tok := e.newMember("responder")
	e.call("PATCH", "/api/v1/services/"+a, tok, map[string]any{"archived": true}, 403, nil)
}
