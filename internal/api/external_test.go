package api

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/agentsrv"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

type externalCreated struct {
	ID    string `json:"id"`
	Token string `json:"result_token"`
	URL   string `json:"result_url"`
	Stale int    `json:"stale_after_seconds"`
}

func (e *env) newExternal(name string, interval int) externalCreated {
	e.t.Helper()
	var c externalCreated
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": name, "kind": "external", "target": "nightly backup job", "interval_seconds": interval}, 201, &c)
	return c
}

func (e *env) post(c externalCreated, body map[string]any, want int) map[string]any {
	e.t.Helper()
	var out map[string]any
	e.call("POST", "/api/v1/checks/"+c.ID+"/result", c.Token, body, want, &out)
	// Results are limited to one a second per check; tests post in quick succession.
	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(context.Background(), `UPDATE check_agent_state SET last_result_at = last_result_at - interval '5 seconds' WHERE check_id = $1::uuid`, c.ID)
	})
	return out
}

func (e *env) checkState(id string) (state string) {
	e.ownerExec(func(c *pgx.Conn) {
		if err := c.QueryRow(context.Background(), `SELECT state FROM check_def WHERE id = $1::uuid`, id).Scan(&state); err != nil {
			e.t.Fatal(err)
		}
	})
	return
}

func TestAnExternalCheckIsCreatedWithAOneTimeToken(t *testing.T) {
	e := newEnv(t)
	name := uniq("backup")
	c := e.newExternal(name, 3600)
	if !strings.HasPrefix(c.Token, "odchk_") || len(c.Token) != len("odchk_")+48 || c.URL != "https://od.test/api/v1/checks/"+c.ID+"/result" || c.Stale != 7200 {
		t.Fatalf("%+v", c)
	}
	// The token is not stored or listed anywhere.
	var list struct{ Checks []map[string]any }
	raw := e.call("GET", "/api/v1/checks", e.token, nil, 200, &list)
	if strings.Contains(string(raw), c.Token) {
		t.Fatal("the result token is readable from the check list")
	}
	e.ownerExec(func(cn *pgx.Conn) {
		var n int
		// A SHA-256 is 32 bytes; the token itself is 54 characters.
		if err := cn.QueryRow(context.Background(), `SELECT length(result_token_hash) FROM check_def WHERE id = $1::uuid`, c.ID).Scan(&n); err != nil || n != 32 {
			t.Fatalf("the token is not stored as a hash (%d bytes, %v)", n, err)
		}
	})
	if got := e.checkState(c.ID); got != "unknown" {
		t.Fatalf("state %s", got)
	}

	// Rules at creation.
	bad := func(body map[string]any) {
		body["service_id"], body["kind"], body["name"] = e.svc, "external", uniq("x")
		e.call("POST", "/api/v1/checks", e.token, body, 400, nil)
	}
	bad(map[string]any{"agent_selector": map[string]string{"env": "prod"}})
	bad(map[string]any{"config": map[string]any{"method": "GET"}})
	bad(map[string]any{"secrets": map[string]any{"bearer_token": "abc"}})
	bad(map[string]any{"target": "line one\nline two"})
	bad(map[string]any{"interval_seconds": 29})
	bad(map[string]any{"interval_seconds": 86401})
	bad(map[string]any{"target": strings.Repeat("a", 201)})
	var def externalCreated
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq("d"), "kind": "external"}, 201, &def)
	if def.Stale != 600 {
		t.Fatalf("default interval: %+v", def)
	}
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": name, "kind": "external"}, 400, nil) // duplicate name
}

func TestAnExternalCheckIsNeverGivenToAnAgent(t *testing.T) {
	e := newEnv(t)
	var en struct {
		Token string `json:"enrolment_token"`
	}
	e.call("POST", "/api/v1/agents/enrolments", e.token, map[string]any{"labels": map[string]string{"env": "x"}}, 201, &en)
	if _, _, err := e.store.AgentEnrol(context.Background(), agentsrv.HashEnrolmentToken(en.Token), "a1", agentsrv.HashEnrolmentToken(uniq("s")), "t", 3); err != nil {
		t.Fatal(err)
	}
	c := e.newExternal(uniq("ext"), 300)
	_ = e.store.InTenant(context.Background(), e.org, "", func(tx tenancy.TenantTx) error { return checks.Reconcile(context.Background(), tx) })
	e.ownerExec(func(cn *pgx.Conn) {
		var n int
		if err := cn.QueryRow(context.Background(), `SELECT count(*) FROM agent_assignment WHERE check_id = $1::uuid`, c.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("an external check was assigned to an agent (%d, %v)", n, err)
		}
	})
}

func TestPostingResultsDrivesTheCheckAndItsIncidents(t *testing.T) {
	e := newEnv(t)
	name := uniq("backup")
	c := e.newExternal(name, 300)

	// Authentication: only this check's token, only on this check.
	e.call("POST", "/api/v1/checks/"+c.ID+"/result", "", map[string]any{"status": "ok"}, 401, nil)
	e.call("POST", "/api/v1/checks/"+c.ID+"/result", "odchk_nope", map[string]any{"status": "ok"}, 401, nil)
	e.call("POST", "/api/v1/checks/"+c.ID+"/result", e.token, map[string]any{"status": "ok"}, 401, nil)  // a user token is not a result token
	e.call("POST", "/api/v1/checks/"+c.ID+"/result", e.svcTok, map[string]any{"status": "ok"}, 401, nil) // nor a service ingest token
	other := e.newExternal(uniq("other"), 300)
	e.call("POST", "/api/v1/checks/"+c.ID+"/result", other.Token, map[string]any{"status": "ok"}, 401, nil) // nor another check's
	e.call("POST", "/api/v1/checks/"+other.ID+"/result", c.Token, map[string]any{"status": "ok"}, 401, nil)
	someoneElse := newEnv(t)
	someoneElse.call("POST", "/api/v1/checks/"+c.ID+"/result", someoneElse.token, map[string]any{"status": "ok"}, 401, nil)

	// Validation.
	for _, b := range []map[string]any{{}, {"status": "fine"}, {"status": "OK!"}, {"status": "ok", "latency_ms": -1}, {"status": "ok", "latency_ms": 600001},
		{"status": "ok", "message": strings.Repeat("x", 501)}, {"status": "ok", "details": "text"}, {"status": "ok", "details": []int{1}},
		{"status": "ok", "details": map[string]any{"blob": strings.Repeat("y", 5000)}}} {
		e.call("POST", "/api/v1/checks/"+c.ID+"/result", c.Token, b, 400, nil)
	}
	if got := e.checkState(c.ID); got != "unknown" {
		t.Fatalf("rejected input changed the state to %s", got)
	}

	out := e.post(c, map[string]any{"status": "OK", "message": "all good", "latency_ms": 1200, "details": map[string]any{"rows": 42}}, 200)
	if out["state"] != "up" || e.checkState(c.ID) != "up" {
		t.Fatalf("%v", out)
	}
	if open, _ := e.incidentsWithTitle(name); open != 0 {
		t.Fatal("an ok result opened an incident")
	}

	// A warning is a low-urgency incident; a critical result escalates to a down check.
	if out := e.post(c, map[string]any{"status": "warning", "message": "slow: 12m"}, 200); out["state"] != "partial" {
		t.Fatalf("%v", out)
	}
	open, _ := e.incidentsWithTitle(name)
	if open != 1 {
		t.Fatalf("warning: %d open incidents", open)
	}
	e.post(c, map[string]any{"status": "warning", "message": "still slow"}, 200) // the same state again opens nothing new
	if open, _ := e.incidentsWithTitle(name); open != 1 {
		t.Fatalf("a repeated warning opened %d incidents", open)
	}
	if out := e.post(c, map[string]any{"status": "critical", "message": "backup failed: disk full"}, 200); out["state"] != "down" {
		t.Fatalf("%v", out)
	}
	if open, resolved := e.incidentsWithTitle(name); open != 1 || resolved != 1 {
		t.Fatalf("critical after warning: open %d resolved %d (the warning should have been resolved into the outage)", open, resolved)
	}
	e.post(c, map[string]any{"status": "critical"}, 200)
	if open, _ := e.incidentsWithTitle(name); open != 1 {
		t.Fatalf("a repeated critical opened %d incidents", open)
	}
	// Down to warning: the outage is resolved and a warning takes its place.
	if out := e.post(c, map[string]any{"status": "warning"}, 200); out["state"] != "partial" {
		t.Fatalf("%v", out)
	}
	if open, resolved := e.incidentsWithTitle(name); open != 1 || resolved != 2 {
		t.Fatalf("critical then warning: open %d resolved %d", open, resolved)
	}
	e.post(c, map[string]any{"status": "critical"}, 200)
	// Recovery resolves it.
	if out := e.post(c, map[string]any{"status": "ok", "message": "back to normal"}, 200); out["state"] != "up" {
		t.Fatalf("%v", out)
	}
	if open, resolved := e.incidentsWithTitle(name); open != 0 || resolved != 4 {
		t.Fatalf("after recovery: open %d resolved %d", open, resolved)
	}
	e.ownerExec(func(cn *pgx.Conn) {
		var n int
		if err := cn.QueryRow(context.Background(), `SELECT count(*) FROM check_result WHERE check_id = $1::uuid AND ok AND error <> ''`, c.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("an ok result stored an error text (%d, %v)", n, err)
		}
	})
	// And a warning that clears resolves too.
	e.post(c, map[string]any{"status": "warning"}, 200)
	e.post(c, map[string]any{"status": "ok"}, 200)
	if open, _ := e.incidentsWithTitle(name); open != 0 || e.checkState(c.ID) != "up" {
		t.Fatalf("open %d", open)
	}

	// Results are kept: history shows the failures, attributed to the external source.
	var h struct {
		Failures []struct{ Agent, Error string } `json:"recent_failures"`
	}
	e.call("GET", "/api/v1/checks/"+c.ID+"/history", e.token, nil, 200, &h)
	found := false
	for _, f := range h.Failures {
		if f.Agent == "external" && strings.Contains(f.Error, "disk full") {
			found = true
		}
	}
	if !found {
		t.Fatalf("history does not show the failure: %+v", h)
	}
}

func TestExternalResultsAreRateLimitedAndRedacted(t *testing.T) {
	e := newEnv(t)
	c := e.newExternal(uniq("burst"), 300)
	e.call("POST", "/api/v1/checks/"+c.ID+"/result", c.Token, map[string]any{"status": "ok"}, 200, nil)
	e.call("POST", "/api/v1/checks/"+c.ID+"/result", c.Token, map[string]any{"status": "ok"}, 429, nil)

	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(context.Background(), `UPDATE check_agent_state SET last_result_at = last_result_at - interval '5 seconds' WHERE check_id = $1::uuid`, c.ID)
	})
	e.call("POST", "/api/v1/checks/"+c.ID+"/result", c.Token, map[string]any{"status": "critical", "message": "login failed with Authorization: Bearer sk_live_abcdef1234567890",
		"details": map[string]any{"password": "hunter2", "rows": 3}}, 200, nil)
	e.ownerExec(func(cn *pgx.Conn) {
		var errText, detail string
		if err := cn.QueryRow(context.Background(), `SELECT error, detail_json::text FROM check_result WHERE check_id = $1::uuid AND NOT ok`, c.ID).Scan(&errText, &detail); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(errText, "sk_live_abcdef1234567890") || strings.Contains(detail, "hunter2") {
			t.Fatalf("secrets were stored: %q %q", errText, detail)
		}
		if !strings.Contains(detail, `"rows": 3`) || !strings.Contains(detail, `"status": "critical"`) {
			t.Fatalf("details lost: %s", detail)
		}
	})
}

func (e *env) runFreshness() {
	e.t.Helper()
	err := e.store.InTenant(context.Background(), e.org, "", func(tx tenancy.TenantTx) error {
		_, err := checks.ExternalFreshnessHandler(e.s.Engine.Raiser())(context.Background(), timerq.Handle{Tx: tx})
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func TestASilentExternalCheckRaisesAnIncidentAndAResultResolvesIt(t *testing.T) {
	e := newEnv(t)
	name := uniq("nightly")
	c := e.newExternal(name, 300) // stale after 10 minutes
	e.runFreshness()
	if open, _ := e.incidentsWithTitle(name); open != 0 || e.checkState(c.ID) != "unknown" {
		t.Fatal("a brand new check was called silent")
	}

	// Never reported, and created long ago.
	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(context.Background(), `UPDATE check_def SET created_at = now() - interval '11 minutes' WHERE id = $1::uuid`, c.ID)
	})
	e.runFreshness()
	if open, _ := e.incidentsWithTitle(name); open != 1 || e.checkState(c.ID) != "down" {
		t.Fatalf("a check that never reported: open %d, state %s", open, e.checkState(c.ID))
	}
	e.runFreshness() // not raised twice
	if open, _ := e.incidentsWithTitle(name); open != 1 {
		t.Fatalf("raised %d times", open)
	}
	e.post(c, map[string]any{"status": "ok"}, 200)
	if open, resolved := e.incidentsWithTitle(name); open != 0 || resolved != 1 || e.checkState(c.ID) != "up" {
		t.Fatalf("open %d resolved %d state %s", open, resolved, e.checkState(c.ID))
	}

	// A check that reported recently is not silent; one whose last result is older than twice its interval is.
	e.runFreshness()
	if open, _ := e.incidentsWithTitle(name); open != 0 {
		t.Fatal("a check that just reported was called silent")
	}
	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(context.Background(), `UPDATE check_agent_state SET last_result_at = now() - interval '9 minutes' WHERE check_id = $1::uuid`, c.ID)
	})
	e.runFreshness()
	if open, _ := e.incidentsWithTitle(name); open != 0 {
		t.Fatal("silent before twice its interval")
	}
	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(context.Background(), `UPDATE check_agent_state SET last_result_at = now() - interval '11 minutes' WHERE check_id = $1::uuid`, c.ID)
	})
	e.runFreshness()
	if open, _ := e.incidentsWithTitle(name); open != 1 || e.checkState(c.ID) != "down" {
		t.Fatalf("open %d state %s", open, e.checkState(c.ID))
	}

	// A disabled check is not expected to report.
	off := e.newExternal(uniq("off"), 300)
	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(context.Background(), `UPDATE check_def SET created_at = now() - interval '1 hour', enabled = false WHERE id = $1::uuid`, off.ID)
	})
	e.runFreshness()
	if e.checkState(off.ID) != "unknown" {
		t.Fatal("a disabled check was called silent")
	}

	// A short interval still waits at least a minute.
	short := e.newExternal(uniq("short"), 30)
	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(context.Background(), `UPDATE check_def SET created_at = now() - interval '50 seconds' WHERE id = $1::uuid`, short.ID)
	})
	e.runFreshness()
	if e.checkState(short.ID) != "unknown" {
		t.Fatal("a 30s check was called silent after 50s")
	}
}

func TestRotatingAResultTokenReplacesIt(t *testing.T) {
	e := newEnv(t)
	c := e.newExternal(uniq("rot"), 300)
	var r struct {
		Token string `json:"result_token"`
	}
	_, _, viewer := e.newMember("viewer")
	e.call("POST", "/api/v1/checks/"+c.ID+"/rotate-token", viewer, nil, 403, nil)
	e.call("POST", "/api/v1/checks/"+c.ID+"/rotate-token", "", nil, 401, nil)
	e.call("POST", "/api/v1/checks/"+c.ID+"/rotate-token", e.token, nil, 200, &r)
	if !strings.HasPrefix(r.Token, "odchk_") || r.Token == c.Token {
		t.Fatalf("%+v", r)
	}
	e.call("POST", "/api/v1/checks/"+c.ID+"/result", c.Token, map[string]any{"status": "ok"}, 401, nil)
	e.call("POST", "/api/v1/checks/"+c.ID+"/result", r.Token, map[string]any{"status": "ok"}, 200, nil)
	// A check of another kind has no token to rotate.
	var h struct{ ID string }
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq("h"), "kind": "http", "target": "https://example.com", "interval_seconds": 60}, 201, &h)
	e.call("POST", "/api/v1/checks/"+h.ID+"/rotate-token", e.token, nil, 404, nil)
	e.call("POST", "/api/v1/checks/not-a-uuid/rotate-token", e.token, nil, 400, nil)
	// A disabled check refuses results.
	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(context.Background(), `UPDATE check_def SET enabled = false WHERE id = $1::uuid`, c.ID)
	})
	e.call("POST", "/api/v1/checks/"+c.ID+"/result", r.Token, map[string]any{"status": "ok"}, 401, nil)
}
