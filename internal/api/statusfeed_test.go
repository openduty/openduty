package api

import (
	"context"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/tenancy"
)

func TestVendorFeedHoldsDownstream(t *testing.T) {
	e := newEnv(t)
	down, tok := e.newService(uniq("dependent"))
	e.dependsOn(down, e.svc)
	e.enrolAgentAt(map[string]string{}, 9)
	in := map[string]any{"service_id": e.svc, "kind": "status_feed", "name": "GitHub Actions", "target": "https://www.githubstatus.com/history.atom", "config": map[string]any{"title_contains": "Actions"}}
	e.call("POST", "/api/v1/checks", e.token, in, 400, nil)
	agent := e.enrolAgentAt(map[string]string{}, 10)
	var c struct{ ID string }
	e.call("POST", "/api/v1/checks", e.token, in, 201, &c)
	if a := e.assignedAgents(c.ID); len(a) != 1 || !a[agent] {
		t.Fatal(a)
	}
	ctx := context.Background()
	send := func(seq int64, ok bool, detail string) {
		t.Helper()
		err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
			st, err := checks.IngestBatch(ctx, tx, checks.AgentInfo{ID: agent}, checks.Batch{Seq: seq, Results: []checks.Result{{CheckID: c.ID, TS: time.Now(), OK: ok, DetailJSON: detail}}})
			if err != nil {
				return err
			}
			for _, id := range st.Evaluate {
				if _, err = checks.Evaluate(ctx, tx, e.s.Engine.Raiser(), id); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	send(1, false, "{}")
	if st, _ := e.fire(tok, "trigger", "first"); st != "triggered" {
		t.Fatal(st)
	}
	e.fire(tok, "resolve", "first")
	send(2, false, `{"vendor_incident":true}`)
	st, id := e.fire(tok, "trigger", "second")
	if st != "held" {
		t.Fatal(st)
	}
	send(3, false, "{}")
	tw := e.timerWorker()
	e.fastForward("upstream_release")
	e.drain(tw)
	if e.stateOf(id) != "maintenance" {
		t.Fatal("feed error released downstream")
	}
	send(4, true, "{}")
	e.fastForward("upstream_release")
	e.drain(tw)
	if e.stateOf(id) != "triggered" {
		t.Fatal("still failing after vendor recovery")
	}
}
