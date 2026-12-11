package api

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/agentsrv"
)

type conflictResp struct {
	Error string `json:"error"`
}

func (e *env) count(sql string, args ...any) (n int) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		if err := c.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
			e.t.Fatal(err)
		}
	})
	return
}

func (e *env) checkListed(id string) (listed, enabled bool) {
	e.t.Helper()
	var l struct {
		Checks []struct {
			ID      string
			Enabled bool
		}
	}
	e.call("GET", "/api/v1/checks", e.token, nil, 200, &l)
	for _, c := range l.Checks {
		if c.ID == id {
			return true, c.Enabled
		}
	}
	return false, false
}

func TestDeletingACheckRemovesItsDataAndResolvesItsIncident(t *testing.T) {
	e := newEnv(t)
	name := uniq("doomed")
	c := e.newExternal(name, 300)
	e.post(c, map[string]any{"status": "ok"}, 200)
	e.post(c, map[string]any{"status": "critical", "message": "boom"}, 200)
	if open, _ := e.incidentsWithTitle(name); open != 1 {
		t.Fatalf("setup: %d open", open)
	}

	// An SLO on it blocks the delete until it is removed.
	var slo struct{ ID string }
	e.call("POST", "/api/v1/slos", e.token, map[string]any{"check_id": c.ID, "name": uniq("slo"), "target": 99.5, "window_days": 30}, 201, &slo)
	var cf conflictResp
	e.call("DELETE", "/api/v1/checks/"+c.ID, e.token, nil, 409, &cf)
	if !strings.Contains(cf.Error, "1 SLO") {
		t.Fatalf("%+v", cf)
	}
	if listed, _ := e.checkListed(c.ID); !listed {
		t.Fatal("a refused delete removed the check")
	}
	e.call("DELETE", "/api/v1/slos/"+slo.ID, e.token, nil, 200, nil)

	// Old measurements exist as rollups too (the maintenance job writes them); they must go with the check.
	e.ownerExec(func(cn *pgx.Conn) {
		for _, tbl := range []string{"check_rollup_1m", "check_rollup_1h"} {
			if _, err := cn.Exec(context.Background(), `INSERT INTO `+tbl+` (org_id, check_id, agent_id, bucket, total, failed, latency_sum_ms, latency_max_ms)
			    VALUES ($1::uuid, $2::uuid, $2::uuid, date_trunc('hour', now() - interval '3 days'), 5, 1, 100, 40)`, e.org, c.ID); err != nil {
				t.Fatal(err)
			}
		}
	})
	if e.count(`SELECT count(*) FROM check_rollup_1m WHERE check_id = $1::uuid`, c.ID) != 1 {
		t.Fatal("setup: no rollup row")
	}

	// Roles and ids.
	_, _, viewer := e.newMember("viewer")
	e.call("DELETE", "/api/v1/checks/"+c.ID, viewer, nil, 403, nil)
	e.call("DELETE", "/api/v1/checks/"+c.ID, "", nil, 401, nil)
	e.call("DELETE", "/api/v1/checks/not-a-uuid", e.token, nil, 400, nil)
	e.call("DELETE", "/api/v1/checks/00000000-0000-0000-0000-000000000000", e.token, nil, 404, nil)
	someoneElse := newEnv(t)
	someoneElse.call("DELETE", "/api/v1/checks/"+c.ID, someoneElse.token, nil, 404, nil) // not theirs

	var out struct {
		Deleted bool
		Name    string
	}
	e.call("DELETE", "/api/v1/checks/"+c.ID, e.token, nil, 200, &out)
	if !out.Deleted || out.Name != name {
		t.Fatalf("%+v", out)
	}
	if listed, _ := e.checkListed(c.ID); listed {
		t.Fatal("the check is still listed")
	}
	if open, resolved := e.incidentsWithTitle(name); open != 0 || resolved != 1 {
		t.Fatalf("its incident: open %d resolved %d", open, resolved)
	}
	for _, tbl := range []string{"check_result", "check_rollup_1m", "check_rollup_1h", "check_agent_state", "check_def"} {
		col := "check_id"
		if tbl == "check_def" {
			col = "id"
		}
		if n := e.count(`SELECT count(*) FROM `+tbl+` WHERE `+col+` = $1::uuid`, c.ID); n != 0 {
			t.Errorf("%d rows left in %s", n, tbl)
		}
	}
	// The token no longer works, and a second delete is a 404.
	e.call("POST", "/api/v1/checks/"+c.ID+"/result", c.Token, map[string]any{"status": "ok"}, 401, nil)
	e.call("DELETE", "/api/v1/checks/"+c.ID, e.token, nil, 404, nil)

	// Audited, with the name that is no longer anywhere else.
	var l struct {
		Entries []struct{ Action, Subject string }
	}
	e.call("GET", "/api/v1/audit", e.token, nil, 200, &l)
	found := false
	for _, a := range l.Entries {
		if a.Action == "check.delete" && a.Subject == c.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("no audit entry: %+v", l.Entries)
	}
}

func TestPausingAndResumingAChecks(t *testing.T) {
	e := newEnv(t)
	name := uniq("pausable")
	c := e.newExternal(name, 300)
	e.post(c, map[string]any{"status": "critical", "message": "down"}, 200)
	if open, _ := e.incidentsWithTitle(name); open != 1 {
		t.Fatalf("setup: %d open", open)
	}
	if _, on := e.checkListed(c.ID); !on {
		t.Fatal("a new check is not enabled")
	}

	_, _, viewer := e.newMember("viewer")
	e.call("PATCH", "/api/v1/checks/"+c.ID, viewer, map[string]any{"enabled": false}, 403, nil)
	e.call("PATCH", "/api/v1/checks/"+c.ID, e.token, map[string]any{"enabled": false}, 200, nil)
	e.call("PATCH", "/api/v1/checks/"+c.ID, e.token, map[string]any{"enabled": false}, 200, nil) // pausing twice is fine
	if n := e.count(`SELECT count(*) FROM check_agent_state WHERE check_id = $1::uuid`, c.ID); n != 0 {
		t.Fatalf("a paused check kept %d state rows", n)
	}
	if _, on := e.checkListed(c.ID); on {
		t.Fatal("still enabled")
	}
	if open, resolved := e.incidentsWithTitle(name); open != 0 || resolved != 1 {
		t.Fatalf("pausing must resolve its incident: open %d resolved %d", open, resolved)
	}
	if got := e.checkState(c.ID); got != "unknown" {
		t.Fatalf("state %s", got)
	}
	e.call("POST", "/api/v1/checks/"+c.ID+"/result", c.Token, map[string]any{"status": "ok"}, 401, nil) // a paused check takes no results

	// Resuming restarts the silence clock: it was quiet for a day while paused and must not alert at once.
	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(context.Background(), `UPDATE check_def SET created_at = now() - interval '2 days' WHERE id = $1::uuid`, c.ID)
	})
	e.call("PATCH", "/api/v1/checks/"+c.ID, e.token, map[string]any{"enabled": true}, 200, nil)
	if _, on := e.checkListed(c.ID); !on {
		t.Fatal("not enabled after resume")
	}
	e.runFreshness()
	if open, _ := e.incidentsWithTitle(name); open != 0 || e.checkState(c.ID) == "down" {
		t.Fatalf("a resumed check was called silent at once (open %d, state %s)", open, e.checkState(c.ID))
	}
	e.post(c, map[string]any{"status": "ok"}, 200)
}

// Pausing or deleting a check that has nothing open must leave no alert history behind: that history would pin its
// service for good.
func TestPausingOrDeletingAQuietCheckLeavesNoAlertHistory(t *testing.T) {
	e := newEnv(t)
	svc, _ := e.newService(uniq("quiet"))
	var c externalCreated
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": svc, "name": uniq("q"), "kind": "external", "interval_seconds": 300}, 201, &c)
	e.call("POST", "/api/v1/checks/"+c.ID+"/result", c.Token, map[string]any{"status": "ok"}, 200, nil)
	e.call("PATCH", "/api/v1/checks/"+c.ID, e.token, map[string]any{"enabled": false}, 200, nil)
	e.call("PATCH", "/api/v1/checks/"+c.ID, e.token, map[string]any{"enabled": true}, 200, nil)
	e.call("DELETE", "/api/v1/checks/"+c.ID, e.token, nil, 200, nil)
	if n := e.count(`SELECT count(*) FROM alert WHERE service_id = $1::uuid`, svc); n != 0 {
		t.Fatalf("%d alerts were recorded for a check that never alerted", n)
	}
	e.call("DELETE", "/api/v1/services/"+svc, e.token, nil, 200, nil)

	// A warning that is open when the check is paused is resolved (the partial alert), not left behind.
	svc2, _ := e.newService(uniq("warn"))
	name := uniq("w")
	var w externalCreated
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": svc2, "name": name, "kind": "external", "interval_seconds": 300}, 201, &w)
	e.call("POST", "/api/v1/checks/"+w.ID+"/result", w.Token, map[string]any{"status": "warning", "message": "slow"}, 200, nil)
	if open, _ := e.incidentsWithTitle(name); open != 1 {
		t.Fatalf("setup: %d open", open)
	}
	e.call("DELETE", "/api/v1/checks/"+w.ID, e.token, nil, 200, nil)
	if open, resolved := e.incidentsWithTitle(name); open != 0 || resolved != 1 {
		t.Fatalf("a warning was left open by delete: open %d resolved %d", open, resolved)
	}
}

func TestPausingAnAgentCheckTakesItOffTheAgentAndResumingPutsItBack(t *testing.T) {
	e := newEnv(t)
	var en struct {
		Token string `json:"enrolment_token"`
	}
	e.call("POST", "/api/v1/agents/enrolments", e.token, map[string]any{"labels": map[string]string{"env": "x"}}, 201, &en)
	agent, _, err := e.store.AgentEnrol(context.Background(), agentsrv.HashEnrolmentToken(en.Token), "a1", agentsrv.HashEnrolmentToken(uniq("s")), "t", 3)
	if err != nil {
		t.Fatal(err)
	}
	var c struct{ ID string }
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq("agentcheck"), "kind": "tcp", "target": "example.com:443", "interval_seconds": 60}, 201, &c)
	assigned := func() int {
		return e.count(`SELECT count(*) FROM agent_assignment WHERE check_id = $1::uuid AND agent_id = $2::uuid`, c.ID, agent)
	}
	if assigned() != 1 {
		t.Fatal("setup: the check is not assigned")
	}
	e.call("PATCH", "/api/v1/checks/"+c.ID, e.token, map[string]any{"enabled": false}, 200, nil)
	if assigned() != 0 {
		t.Fatal("a paused check is still assigned to its agent")
	}
	e.call("PATCH", "/api/v1/checks/"+c.ID, e.token, map[string]any{"enabled": true}, 200, nil)
	if assigned() != 1 {
		t.Fatal("a resumed check was not given back to its agent")
	}
	// Deleting it removes the assignment too.
	e.call("DELETE", "/api/v1/checks/"+c.ID, e.token, nil, 200, nil)
	if assigned() != 0 {
		t.Fatal("the assignment outlived the check")
	}
}

func TestDeletingAServiceIsRefusedWhileAnythingDependsOnIt(t *testing.T) {
	e := newEnv(t)
	del := func(id string, want int) conflictResp {
		var cf conflictResp
		e.call("DELETE", "/api/v1/services/"+id, e.token, nil, want, &cf)
		return cf
	}
	// Nothing on it: deleted.
	empty, _ := e.newService(uniq("empty"))
	_, _, viewer := e.newMember("viewer")
	e.call("DELETE", "/api/v1/services/"+empty, viewer, nil, 403, nil)
	del("not-a-uuid", 400)
	del("00000000-0000-0000-0000-000000000000", 404)
	del(empty, 200)
	del(empty, 404)

	// Each kind of dependent blocks it, and the message names it.
	for name, setup := range map[string]struct {
		want string
		make func(svc string)
	}{
		"check": {"1 check", func(svc string) {
			e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": svc, "name": uniq("c"), "kind": "external"}, 201, nil)
		}},
		"heartbeat": {"1 heartbeat", func(svc string) {
			e.call("POST", "/api/v1/heartbeats", e.token, map[string]any{"service_id": svc, "name": uniq("h"), "interval_seconds": 3600}, 201, nil)
		}},
		"alert rule": {"1 alert rule", func(svc string) {
			e.call("POST", "/api/v1/alert-rules", e.token, map[string]any{"service_id": svc, "name": uniq("r"), "action": "suppress",
				"conditions": []map[string]any{{"field": "severity", "op": "eq", "value": "info"}}}, 201, nil)
		}},
		"alert rule routing to it": {"1 alert rule", func(svc string) {
			e.call("POST", "/api/v1/alert-rules", e.token, map[string]any{"service_id": e.svc, "name": uniq("route"), "action": "apply", "route_service_id": svc,
				"conditions": []map[string]any{{"field": "source", "op": "eq", "value": "dba"}}}, 201, nil)
		}},
		"maintenance window": {"1 maintenance window", func(svc string) {
			e.call("POST", "/api/v1/maintenance-windows", e.token, map[string]any{"name": uniq("w"), "service_id": svc,
				"starts_at": "2099-01-01T02:00:00Z", "ends_at": "2099-01-01T03:00:00Z"}, 201, nil)
		}},
	} {
		svc, _ := e.newService(uniq(strings.ReplaceAll(name, " ", "")))
		setup.make(svc)
		if cf := del(svc, 409); !strings.Contains(cf.Error, setup.want) {
			t.Errorf("%s: %q", name, cf.Error)
		}
	}

	// History is kept: a service that has had an incident is never deleted.
	used, tok := e.newService(uniq("used"))
	e.enqueue(trigger(tok, uniq("k")), 202)
	if cf := del(used, 409); !strings.Contains(cf.Error, "incident") || !strings.Contains(cf.Error, "history") {
		t.Errorf("%q", cf.Error)
	}

	// The fallback service is protected.
	fb, _ := e.newService(uniq("fallback"))
	e.ownerExec(func(c *pgx.Conn) {
		_, _ = c.Exec(context.Background(), `UPDATE org SET fallback_service_id = $2::uuid WHERE id = $1::uuid`, e.org, fb)
	})
	if cf := del(fb, 409); !strings.Contains(cf.Error, "fallback") {
		t.Errorf("%q", cf.Error)
	}
}

func TestDeletingPoliciesAndSchedules(t *testing.T) {
	e := newEnv(t)
	var sch, pol struct{ ID string }
	e.call("POST", "/api/v1/schedules", e.token, map[string]any{"name": uniq("sch"), "timezone": "UTC"}, 201, &sch)
	e.call("POST", "/api/v1/escalation-policies", e.token, map[string]any{"name": uniq("pol"), "repeat_count": 1,
		"steps": []map[string]any{{"delay_seconds": 0, "target_kind": "schedule", "target_id": sch.ID}}}, 201, &pol)

	// The schedule is targeted by the policy; the policy is not used by anything yet.
	var cf conflictResp
	e.call("DELETE", "/api/v1/schedules/"+sch.ID, e.token, nil, 409, &cf)
	if !strings.Contains(cf.Error, "1 escalation policy step") {
		t.Fatalf("%q", cf.Error)
	}
	// A service using the policy blocks it.
	var svc struct{ ID string }
	e.call("POST", "/api/v1/services", e.token, map[string]any{"name": uniq("svc"), "slug": uniq("s"), "escalation_policy_id": pol.ID}, 201, &svc)
	e.call("DELETE", "/api/v1/escalation-policies/"+pol.ID, e.token, nil, 409, &cf)
	if !strings.Contains(cf.Error, "1 service") {
		t.Fatalf("%q", cf.Error)
	}
	// The env's own policy is used by its service too.
	e.call("DELETE", "/api/v1/escalation-policies/"+e.policy, e.token, nil, 409, nil)

	// Free them from the bottom up.
	e.call("DELETE", "/api/v1/services/"+svc.ID, e.token, nil, 200, nil)
	_, _, viewer := e.newMember("viewer")
	e.call("DELETE", "/api/v1/escalation-policies/"+pol.ID, viewer, nil, 403, nil)
	e.call("DELETE", "/api/v1/escalation-policies/not-a-uuid", e.token, nil, 400, nil)
	e.call("DELETE", "/api/v1/escalation-policies/"+pol.ID, e.token, nil, 200, nil)
	e.call("DELETE", "/api/v1/escalation-policies/"+pol.ID, e.token, nil, 404, nil)
	e.call("DELETE", "/api/v1/schedules/"+sch.ID, viewer, nil, 403, nil)
	e.call("DELETE", "/api/v1/schedules/"+sch.ID, e.token, nil, 200, nil)
	e.call("DELETE", "/api/v1/schedules/"+sch.ID, e.token, nil, 404, nil)
	e.call("DELETE", "/api/v1/schedules/not-a-uuid", e.token, nil, 400, nil)

	// Incidents keep the policy they were paged with, even after the service moved to another one.
	var old, next struct{ ID string }
	for _, p := range []*struct{ ID string }{&old, &next} {
		e.call("POST", "/api/v1/escalation-policies", e.token, map[string]any{"name": uniq("hist"), "repeat_count": 1,
			"steps": []map[string]any{{"delay_seconds": 0, "target_kind": "user", "target_id": e.user}}}, 201, p)
	}
	hsvc, htok := e.newService(uniq("hist"))
	// The API cannot move a service to another policy (yet), so do it directly.
	move := func(to string) {
		e.ownerExec(func(c *pgx.Conn) {
			if _, err := c.Exec(context.Background(), `UPDATE service SET escalation_policy_id = $2::uuid WHERE id = $1::uuid`, hsvc, to); err != nil {
				t.Fatal(err)
			}
		})
	}
	move(old.ID)
	e.enqueue(trigger(htok, uniq("k")), 202)
	move(next.ID)
	e.call("DELETE", "/api/v1/escalation-policies/"+old.ID, e.token, nil, 409, &cf)
	if !strings.Contains(cf.Error, "1 incident") {
		t.Fatalf("%q", cf.Error)
	}

	// Nobody else's.
	other := newEnv(t)
	other.call("DELETE", "/api/v1/escalation-policies/"+e.policy, other.token, nil, 404, nil)
}
