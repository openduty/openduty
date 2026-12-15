package incident

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/investigate"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

// agentPolicy gives the environment a service whose policy is: an automation agent first, then person A after 60s.
func agentPolicy(t *testing.T, e *env, revoked bool) (agent string) {
	t.Helper()
	ctx := context.Background()
	e.in(func(tx tenancy.TenantTx) error {
		rev := "NULL"
		if revoked {
			rev = "now()"
		}
		if err := tx.QueryRow(ctx, `INSERT INTO automation_agent (org_id, name, role, scopes, token_hash, token_hint, revoked_at)
			VALUES ($1,'triage','responder',ARRAY['read','ack','note'],decode(md5(random()::text),'hex'),'odagt_x',`+rev+`) RETURNING id::text`, e.org).Scan(&agent); err != nil {
			return err
		}
		var pol string
		if err := tx.QueryRow(ctx, `INSERT INTO escalation_policy (org_id, name) VALUES ($1,'agent-first') RETURNING id::text`, e.org).Scan(&pol); err != nil {
			return err
		}
		for i, s := range []struct {
			delay int
			kind  string
			id    string
		}{{0, "agent", agent}, {60, "user", e.users["A"]}} {
			if _, err := tx.Exec(ctx, `INSERT INTO escalation_step (org_id, policy_id, step_index, delay_seconds, target_kind, target_id)
				VALUES ($1,$2,$3,$4,$5,$6)`, e.org, pol, i, s.delay, s.kind, s.id); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE service SET escalation_policy_id = $2 WHERE id = $1`, e.svc, pol)
		return err
	})
	return agent
}

type enrichLog struct {
	mu       sync.Mutex
	payloads []string
}

func (l *enrichLog) handler(_ context.Context, h timerq.Handle) (timerq.Outcome, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.payloads = append(l.payloads, string(h.Timer.Payload))
	return timerq.Done, nil
}

func (e *env) makeEnrichDue() {
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(context.Background(), `UPDATE timer SET due_at = now() - interval '1 second' WHERE kind = 'enrich'`)
		return err
	})
}

func has(kinds []string, k string) bool {
	for _, x := range kinds {
		if x == k {
			return true
		}
	}
	return false
}

// The agent step hands the incident to the outside investigator without paging anyone, and the person is still paged
// on their own delay whatever the agent does.
func TestAgentStepTriesFirstThenPagesAPerson(t *testing.T) {
	e := setup(t, 0)
	log := &enrichLog{}
	e.eng.Enrich = log.handler
	agentPolicy(t, e, false)
	r := e.trigger(AlertIn{Action: "trigger", DedupKey: "agent-first", Summary: "agent first"})
	e.run()
	if !has(e.events(r.IncidentID), "agent_step") {
		t.Fatalf("no agent_step on the timeline: %v", e.events(r.IncidentID))
	}
	eq(t, e.notified(r.IncidentID), []string{}) // nobody is paged by the agent step
	e.makeEnrichDue()
	e.run()
	var external int
	for _, p := range log.payloads {
		var v struct {
			External bool `json:"external_only"`
		}
		_ = json.Unmarshal([]byte(p), &v)
		if v.External {
			external++
		}
	}
	if external != 1 {
		t.Fatalf("want one external-only run for the agent step, got %d of %q", external, log.payloads)
	}
	e.fastForward()
	e.run() // the person's step
	eq(t, e.notified(r.IncidentID), []string{"1:A:pending"})
}

// A revoked agent costs a line on the timeline; the person is still paged.
func TestRevokedAgentStepIsSkippedAndPersonStillPaged(t *testing.T) {
	e := setup(t, 0)
	log := &enrichLog{}
	e.eng.Enrich = log.handler
	agentPolicy(t, e, true)
	r := e.trigger(AlertIn{Action: "trigger", DedupKey: "agent-revoked", Summary: "revoked agent"})
	e.run()
	ev := e.events(r.IncidentID)
	if !has(ev, "agent_unavailable") || has(ev, "agent_step") {
		t.Fatalf("events %v", ev)
	}
	e.makeEnrichDue()
	e.run()
	for _, p := range log.payloads {
		if strings.Contains(p, "external_only") {
			t.Fatalf("a revoked agent still caused an investigation: %q", log.payloads)
		}
	}
	e.fastForward()
	e.run()
	eq(t, e.notified(r.IncidentID), []string{"1:A:pending"})
}

// An agent's acknowledgement holds the page only for the short claim window; a person's holds the usual one.
func TestAgentAckHoldsThePageOnlyBriefly(t *testing.T) {
	e := setup(t, 0)
	ttl := func(actor string) time.Duration {
		r := e.trigger(AlertIn{Action: "trigger", DedupKey: "claim-" + actor, Summary: actor})
		e.in(func(tx tenancy.TenantTx) error {
			return e.eng.Ack(context.Background(), tx, r.IncidentID, "", actor)
		})
		var secs float64
		e.in(func(tx tenancy.TenantTx) error {
			return tx.QueryRow(context.Background(), `SELECT extract(epoch FROM ack_expires_at - now()) FROM incident WHERE id = $1::uuid`, r.IncidentID).Scan(&secs)
		})
		return time.Duration(secs) * time.Second
	}
	if d := ttl("agent:triage"); d < 9*time.Minute || d > 10*time.Minute+time.Second {
		t.Fatalf("agent claim window %s, want about 10m", d)
	}
	if d := ttl("user:A"); d < 29*time.Minute || d > 30*time.Minute+time.Second {
		t.Fatalf("person's ack window %s, want about 30m", d)
	}
}

type fakeInv struct {
	name string
	ran  *[]string
}

func (f fakeInv) Name() string                      { return f.name }
func (f fakeInv) Applies(investigate.Incident) bool { return true }
func (f fakeInv) Collect(context.Context, tenancy.TenantTx, investigate.Incident) (investigate.Evidence, error) {
	*f.ran = append(*f.ran, f.name)
	return investigate.Evidence{Body: map[string]any{"n": f.name}, Summary: f.name}, nil
}

// The agent step re-runs only the outside investigator, not the built-in ones that already ran when the incident opened.
func TestAgentStepRunsOnlyTheExternalInvestigator(t *testing.T) {
	e := setup(t, 0)
	var ran []string
	e.eng.Enrich = investigate.NewEnricher([]investigate.Investigator{fakeInv{"history", &ran}, fakeInv{"external:triage", &ran}})
	agentPolicy(t, e, false)
	e.trigger(AlertIn{Action: "trigger", DedupKey: "agent-only-ext", Summary: "only external"})
	e.run() // the agent step is due at once
	e.makeEnrichDue()
	e.run()
	eq(t, ran, []string{"external:triage", "history", "external:triage"})
}
