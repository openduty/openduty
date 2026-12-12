package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// dependsOn makes svc depend on the given upstream services.
func (e *env) dependsOn(svc string, ups ...string) {
	e.t.Helper()
	e.call("PATCH", "/api/v1/services/"+svc, e.token, map[string]any{"depends_on": append([]string{}, ups...)}, 200, nil)
}

func (e *env) eventCount(incident, kind string) (n int) {
	e.t.Helper()
	var d struct {
		Timeline []struct{ Kind string } `json:"timeline"`
	}
	e.call("GET", "/api/v1/incidents/"+incident, e.token, nil, 200, &d)
	for _, ev := range d.Timeline {
		if ev.Kind == kind {
			n++
		}
	}
	return
}

func (e *env) fire(tok, action, key string) (status, incident string) {
	e.t.Helper()
	var out struct {
		Status     string `json:"status"`
		IncidentID string `json:"incident_id"`
	}
	e.call("POST", "/api/v1/alerts", tok, map[string]any{"action": action, "dedup_key": key, "summary": "failing " + key, "severity": "critical"}, 202, &out)
	return out.Status, out.IncidentID
}

func TestDownstreamFailuresAreHeldWhileUpstreamIsDown(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	var down []string
	var toks []string
	for i := 0; i < 5; i++ {
		id, tok := e.newService(uniq("app"))
		e.dependsOn(id, e.svc)
		down, toks = append(down, id), append(toks, tok)
	}
	other, otherTok := e.newService(uniq("unrelated"))
	_ = other

	if st, _ := e.fire(e.svcTok, "trigger", "db"); st != "triggered" {
		t.Fatalf("the upstream itself must page: %s", st)
	}
	var held []string
	for i, tok := range toks {
		st, id := e.fire(tok, "trigger", "x")
		if st != "held" || e.stateOf(id) != "maintenance" {
			t.Fatalf("downstream %d: %s %s", i, st, e.stateOf(id))
		}
		held = append(held, id)
	}
	if st, id := e.fire(otherTok, "trigger", "y"); st != "triggered" || e.stateOf(id) != "triggered" {
		t.Fatalf("an unrelated alert must page normally: %s", st)
	}
	e.drain(tw)
	for _, id := range held {
		if n := e.notifications(id); n != 0 {
			t.Fatalf("held incident notified %d times", n)
		}
		if e.timers("escalate", id) != 0 || e.timers("upstream_release", id) != 1 {
			t.Fatal("a held incident needs a release timer and no escalation")
		}
		var d struct {
			Timeline []struct {
				Kind   string
				Detail struct {
					Reason   string
					Upstream []struct{ Service string }
				}
			}
		}
		e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, &d)
		ok := false
		for _, ev := range d.Timeline {
			if ev.Kind == "held" && ev.Detail.Reason == "upstream" && len(ev.Detail.Upstream) == 1 && ev.Detail.Upstream[0].Service == "web" {
				ok = true
			}
		}
		if !ok {
			t.Fatalf("the timeline does not explain the hold: %+v", d.Timeline)
		}
	}
	_ = down
}

func TestHeldFailuresAreReevaluatedWhenUpstreamRecovers(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	a, aTok := e.newService(uniq("still-failing"))
	b, bTok := e.newService(uniq("recovers"))
	e.dependsOn(a, e.svc)
	e.dependsOn(b, e.svc)
	e.fire(e.svcTok, "trigger", "db")
	_, ia := e.fire(aTok, "trigger", "x")
	_, ib := e.fire(bTok, "trigger", "x")
	e.fire(bTok, "resolve", "x") // this one recovers by itself while held

	// Nothing is released while the upstream is still down.
	e.fastForward("upstream_release")
	e.drain(tw)
	if e.stateOf(ia) != "maintenance" {
		t.Fatalf("released while the upstream was still failing: %s", e.stateOf(ia))
	}
	if e.timers("upstream_release", ia) != 1 {
		t.Fatal("must wait again, not give up")
	}

	e.fire(e.svcTok, "resolve", "db")
	if e.timers("upstream_release", ia) != 1 {
		t.Fatal("the release timer should be kept")
	}
	e.fastForward("upstream_release")
	e.drain(tw)
	if got := e.stateOf(ia); got != "triggered" {
		t.Fatalf("still failing after recovery must page: %s", got)
	}
	if got := e.stateOf(ib); got != "resolved" {
		t.Fatalf("a recovered service must not page: %s", got)
	}
	e.drain(tw)
	if e.notifications(ia) == 0 {
		t.Fatal("promoted but nobody was notified")
	}
	if e.notifications(ib) != 0 {
		t.Fatal("a recovered service was paged")
	}
	// A retried or duplicated release changes nothing: paged once.
	before := e.notifications(ia)
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `INSERT INTO timer (org_id, kind, subject_id, due_at, dedupe_key)
		   SELECT org_id, 'upstream_release', id, now() - interval '1s', 'dup:' || id FROM incident WHERE id = $1::uuid`, ia); err != nil {
			t.Fatal(err)
		}
	})
	e.drain(tw)
	if e.eventCount(ia, "upstream_hold_ended") != 1 || e.notifications(ia) != before {
		t.Fatalf("paged twice: %d events, %d -> %d notifications", e.eventCount(ia, "upstream_hold_ended"), before, e.notifications(ia))
	}
}

func TestHoldEndsAtTheMaximumHoldTime(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	a, aTok := e.newService(uniq("app"))
	e.dependsOn(a, e.svc)
	e.call("PATCH", "/api/v1/services/"+a, e.token, map[string]any{"hold_max_seconds": 120}, 200, nil)
	e.fire(e.svcTok, "trigger", "db")
	_, id := e.fire(aTok, "trigger", "x")
	var secs float64
	e.ownerExec(func(c *pgx.Conn) {
		if err := c.QueryRow(context.Background(), `SELECT extract(epoch FROM held_until - triggered_at) FROM incident WHERE id = $1::uuid`, id).Scan(&secs); err != nil {
			t.Fatal(err)
		}
	})
	if secs < 110 || secs > 130 {
		t.Fatalf("hold is %.0fs, want about 120", secs)
	}
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE incident SET held_until = now() - interval '1s' WHERE id = $1::uuid`, id); err != nil {
			t.Fatal(err)
		}
	})
	e.fastForward("upstream_release")
	e.drain(tw)
	if e.stateOf(id) != "triggered" {
		t.Fatalf("a hold must not outlast its maximum: %s", e.stateOf(id))
	}
}

func TestOverlappingDependenciesHoldAndPageOnce(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	b, bTok := e.newService(uniq("b"))
	c, cTok := e.newService(uniq("c"))
	e.dependsOn(b, e.svc)
	e.dependsOn(c, e.svc, b) // depends on the root directly and through b
	e.fire(e.svcTok, "trigger", "root")
	_, ib := e.fire(bTok, "trigger", "x")
	_, ic := e.fire(cTok, "trigger", "x")
	if e.stateOf(ib) != "maintenance" || e.stateOf(ic) != "maintenance" {
		t.Fatalf("%s %s", e.stateOf(ib), e.stateOf(ic))
	}
	// The root recovers. b is still failing and is paged. c depends on b as well as on the root, so it keeps waiting
	// for b whichever of the two was re-checked first.
	e.fire(e.svcTok, "resolve", "root")
	e.fastForward("upstream_release")
	e.drain(tw)
	if e.stateOf(ib) != "triggered" || e.stateOf(ic) != "maintenance" {
		t.Fatalf("b %s, c %s", e.stateOf(ib), e.stateOf(ic))
	}
	// b recovers; c is still failing and is paged, once.
	e.fire(bTok, "resolve", "x")
	e.fastForward("upstream_release")
	e.drain(tw)
	e.fastForward("upstream_release")
	e.drain(tw)
	if e.stateOf(ic) != "triggered" || e.eventCount(ic, "upstream_hold_ended") != 1 {
		t.Fatalf("c: %s, promotions %d", e.stateOf(ic), e.eventCount(ic, "upstream_hold_ended"))
	}
}

func TestADeepDependencyChainHoldsToo(t *testing.T) {
	e := newEnv(t)
	mid, _ := e.newService(uniq("mid"))
	leaf, leafTok := e.newService(uniq("leaf"))
	e.dependsOn(mid, e.svc)
	e.dependsOn(leaf, mid)
	e.fire(e.svcTok, "trigger", "root")
	if st, _ := e.fire(leafTok, "trigger", "x"); st != "held" {
		t.Fatalf("a failure two levels down from an outage should be held: %s", st)
	}
}

func TestAnUpstreamThatIsItselfHeldDoesNotHoldOthers(t *testing.T) {
	e := newEnv(t)
	d, dTok := e.newService(uniq("down"))
	e.dependsOn(d, e.svc)
	w := e.window(nil) // maintenance on web: its incident is held, so nobody is paged for it
	_ = w
	if st, _ := e.fire(e.svcTok, "trigger", "db"); st != "held" {
		t.Fatalf("setup: %s", st)
	}
	if st, _ := e.fire(dTok, "trigger", "x"); st != "triggered" {
		t.Fatalf("nobody is being paged for the upstream, so this must page: %s", st)
	}
}

func TestServiceDependencyValidation(t *testing.T) {
	e := newEnv(t)
	a, _ := e.newService(uniq("a"))
	b, _ := e.newService(uniq("b"))
	e.dependsOn(a, b)

	// cycle, direct and through a chain
	e.call("PATCH", "/api/v1/services/"+b, e.token, map[string]any{"depends_on": []string{a}}, 409, nil)
	c, _ := e.newService(uniq("c"))
	e.dependsOn(c, a)
	e.call("PATCH", "/api/v1/services/"+b, e.token, map[string]any{"depends_on": []string{c}}, 409, nil)
	// itself, malformed, unknown
	e.call("PATCH", "/api/v1/services/"+a, e.token, map[string]any{"depends_on": []string{a}}, 400, nil)
	e.call("PATCH", "/api/v1/services/"+a, e.token, map[string]any{"depends_on": []string{"nope"}}, 400, nil)
	e.call("PATCH", "/api/v1/services/"+a, e.token, map[string]any{"depends_on": []string{"00000000-0000-4000-8000-000000000000"}}, 404, nil)
	// another organization's service cannot be referenced
	e2 := newEnv(t)
	e.call("PATCH", "/api/v1/services/"+a, e.token, map[string]any{"depends_on": []string{e2.svc}}, 404, nil)
	// hold time bounds
	for _, n := range []int{0, 59, 86401} {
		if body := e.call("PATCH", "/api/v1/services/"+a, e.token, map[string]any{"hold_max_seconds": n}, 400, nil); !strings.Contains(string(body), "hold_max_seconds") {
			t.Fatalf("the refusal should name the field: %s", body)
		}
	}
	e.call("PATCH", "/api/v1/services/"+a, e.token, map[string]any{"hold_max_seconds": 60}, 200, nil)
	e.call("PATCH", "/api/v1/services/"+a, e.token, map[string]any{"hold_max_seconds": 86400}, 200, nil)
	// too many upstreams
	many := make([]string, 21)
	for i := range many {
		many[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
	}
	e.call("PATCH", "/api/v1/services/"+a, e.token, map[string]any{"depends_on": many}, 400, nil)
	e.call("PATCH", "/api/v1/services/"+a, e.token, map[string]any{"hold_max_seconds": 3600}, 200, nil)
	// none of the refusals changed anything
	var l struct {
		Services []struct {
			ID             string   `json:"id"`
			DependsOn      []string `json:"depends_on"`
			HoldMaxSeconds int      `json:"hold_max_seconds"`
		}
	}
	e.call("GET", "/api/v1/services", e.token, nil, 200, &l)
	for _, s := range l.Services {
		if s.ID == a && (len(s.DependsOn) != 1 || s.DependsOn[0] != b || s.HoldMaxSeconds != 3600) {
			t.Fatalf("%+v", s)
		}
	}
	// clearing, and a PATCH that does not mention depends_on leaves them alone
	e.call("PATCH", "/api/v1/services/"+a, e.token, map[string]any{"name": "renamed"}, 200, nil)
	if e.count(`SELECT count(*) FROM service_dependency WHERE service_id = $1::uuid`, a) != 1 {
		t.Fatal("an unrelated edit dropped the dependencies")
	}
	e.dependsOn(a, b) // the same list again is not a change and is not audited
	e.dependsOn(a)
	if e.count(`SELECT count(*) FROM service_dependency WHERE service_id = $1::uuid`, a) != 0 {
		t.Fatal("empty list should clear")
	}
	var audits int
	e.ownerExec(func(c *pgx.Conn) {
		c.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = 'service.dependencies_change' AND subject = $1`, a).Scan(&audits)
	})
	if audits != 2 {
		t.Fatalf("%d audit entries, want 2 (set, clear; the repeat is no change)", audits)
	}
}

func TestMaintenanceThatEndsDuringAnUpstreamOutageKeepsHolding(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	d, dTok := e.newService(uniq("down"))
	e.dependsOn(d, e.svc)
	// A window on the downstream service only.
	win := e.window(map[string]any{"service_id": d})
	_, id := e.fire(dTok, "trigger", "x")
	if e.stateOf(id) != "maintenance" {
		t.Fatal("setup")
	}
	e.fire(e.svcTok, "trigger", "db")
	e.endWindowNow(win)
	e.fastForward("maintenance_release")
	e.drain(tw)
	if e.stateOf(id) != "maintenance" || !strings.Contains(e.heldBy(id), "upstream") {
		t.Fatalf("should now be held for the upstream: %s %q", e.stateOf(id), e.heldBy(id))
	}
	e.fire(e.svcTok, "resolve", "db")
	e.fastForward("upstream_release")
	e.drain(tw)
	if e.stateOf(id) != "triggered" {
		t.Fatalf("%s", e.stateOf(id))
	}
}

func (e *env) heldBy(id string) (s string) {
	e.ownerExec(func(c *pgx.Conn) {
		c.QueryRow(context.Background(), `SELECT coalesce(held_by,'') FROM incident WHERE id = $1::uuid`, id).Scan(&s)
	})
	return
}

func TestRecoveryPullsTheReleaseCheckForward(t *testing.T) {
	e := newEnv(t)
	a, aTok := e.newService(uniq("app"))
	e.dependsOn(a, e.svc)
	e.fire(e.svcTok, "trigger", "db")
	_, id := e.fire(aTok, "trigger", "x")
	wait := func() (secs float64) {
		e.ownerExec(func(c *pgx.Conn) {
			if err := c.QueryRow(context.Background(), `SELECT extract(epoch FROM due_at - now()) FROM timer WHERE kind = 'upstream_release' AND subject_id = $1::uuid`, id).Scan(&secs); err != nil {
				t.Fatal(err)
			}
		})
		return
	}
	if w := wait(); w < 1000 {
		t.Fatalf("while the upstream is down the check waits for the maximum hold, not %.0fs", w)
	}
	e.fire(e.svcTok, "resolve", "db")
	if w := wait(); w > 150 || w < 60 {
		t.Fatalf("after recovery the check should come in about two minutes, not %.0fs", w)
	}
}

func TestReleaseCheckOnAnIncidentThatResolvedDoesNothing(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	a, aTok := e.newService(uniq("app"))
	e.dependsOn(a, e.svc)
	e.fire(e.svcTok, "trigger", "db")
	_, id := e.fire(aTok, "trigger", "x")
	e.fire(aTok, "resolve", "x")
	e.fire(e.svcTok, "resolve", "db")
	e.fastForward("upstream_release")
	e.drain(tw)
	if e.stateOf(id) != "resolved" || e.eventCount(id, "upstream_hold_ended") != 0 || e.timers("escalate", id) != 0 || e.notifications(id) != 0 {
		t.Fatalf("a resolved incident was touched: %s", e.stateOf(id))
	}
}
