package api

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/timerq"
)

func TestSimultaneousTargets(t *testing.T) {
	e := newEnv(t)
	second, tok := e.newResponder()
	cm := e.contact(tok, "sms", "+15551234567")
	e.call("POST", "/api/v1/me/notification-rules", tok, ruleBody{"contact_method_id": cm}, 201, nil)
	var sch struct{ ID string }
	e.call("POST", "/api/v1/schedules", e.token, ruleBody{"name": "shared", "timezone": "UTC"}, 201, &sch)
	e.call("POST", "/api/v1/schedules/"+sch.ID+"/layers", e.token, ruleBody{"users": []string{e.user}, "rotation_kind": "weekly", "handoff_at": time.Now().Add(-time.Hour)}, 201, nil)
	step := ruleBody{"target_kind": "user", "target_id": e.user, "additional_targets": []ruleBody{{"target_kind": "schedule", "target_id": sch.ID}, {"target_kind": "user", "target_id": second}}}
	path := "/api/v1/escalation-policies"
	e.call("PUT", path+"/"+e.policy, e.token, ruleBody{"name": "both", "repeat_count": 1, "steps": []ruleBody{step}}, 200, nil)
	var listing struct {
		Policies []policyInput `json:"escalation_policies"`
	}
	e.call("GET", path, e.token, nil, 200, &listing)
	if len(listing.Policies) != 1 || len(listing.Policies[0].Steps[0].Additional) != 2 {
		t.Fatal(listing)
	}
	e.call("DELETE", "/api/v1/schedules/"+sch.ID, e.token, nil, 409, nil)
	e.enqueue(trigger(e.svcTok, "multi"), 202)
	ctx := t.Context()
	for round := 1; round <= 2; round++ {
		if round == 2 {
			e.ownerExec(func(c *pgx.Conn) {
				if _, err := c.Exec(ctx, `UPDATE timer SET due_at=now() WHERE kind='escalate' AND org_id=$1`, e.org); err != nil {
					t.Fatal(err)
				}
			})
		}
		var wg sync.WaitGroup

		for i := range 2 {
			wg.Go(func() {
				w := timerq.Worker{Store: e.store, ID: fmt.Sprint(i), ClaimPool: e.claim, Handlers: e.s.Engine.Handlers()}
				if _, err := w.RunOnce(ctx); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		for _, id := range []string{e.user, second} {
			if n := e.count("SELECT count(*) FROM notification WHERE org_id=$1 AND user_id=$2 AND state='pending' AND step_index=0", e.org, id); n != round {
				t.Fatal(id, n)
			}
		}
	}
	e.enqueue(ruleBody{"routing_key": e.svcTok, "event_action": "acknowledge", "dedup_key": "multi"}, 202)
	if n := e.count("SELECT count(*) FROM notification WHERE org_id=$1 AND state='cancelled'", e.org); n != 4 {
		t.Fatal(n)
	}
	for _, invalid := range []ruleBody{{"target_kind": "user", "target_id": e.user}, {"target_kind": "agent", "target_id": e.user}, {"target_kind": "user", "target_id": "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"}} {
		step["additional_targets"] = []ruleBody{invalid}
		e.call("POST", path, e.token, ruleBody{"name": "invalid", "steps": []ruleBody{step}}, 400, nil)
	}
}

func TestApplySimultaneousTargets(t *testing.T) {
	e := newEnv(t)
	other, _ := e.newResponder()
	doc := fmt.Sprintf(`escalation_policies:
  - name: both
    steps:
      - target_kind: user
        target_id: %s
        routing: round_robin
        additional_targets:
          - target_kind: user
            target_id: %s
`, e.user, other)
	for _, want := range []string{"create policy both", "unchanged policy both"} {
		changes, err := ApplyConfig(t.Context(), e.store, e.org, strings.NewReader(doc), false)
		if err != nil || len(changes) != 1 || changes[0] != want {
			t.Fatal(changes, err)
		}
	}
}

func TestRoundRobin(t *testing.T) {
	e := newEnv(t)
	second, tok := e.newResponder()
	cm := e.contact(tok, "sms", "+15551234567")
	e.call("POST", "/api/v1/me/notification-rules", tok, ruleBody{"contact_method_id": cm}, 201, nil)
	noPlan, _ := e.newResponder()
	step := ruleBody{"target_kind": "user", "target_id": e.user, "routing": "round_robin", "additional_targets": []ruleBody{{"target_kind": "user", "target_id": noPlan}, {"target_kind": "user", "target_id": second}}}
	e.call("PUT", "/api/v1/escalation-policies/"+e.policy, e.token, ruleBody{"name": "rotate", "steps": []ruleBody{step}}, 200, nil)
	for range 4 {
		e.freshIncident()
	}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			w := timerq.Worker{Store: e.store, ID: fmt.Sprint(i), ClaimPool: e.claim, Handlers: e.s.Engine.Handlers()}
			if _, err := w.RunOnce(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for _, id := range []string{e.user, second} {
		if n := e.count("SELECT count(DISTINCT incident_id) FROM notification WHERE org_id=$1 AND user_id=$2", e.org, id); n != 2 {
			t.Fatal(id, n)
		}
	}
}
