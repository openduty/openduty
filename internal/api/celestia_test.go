package api

import (
	"context"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/tenancy"
)

func TestCelestiaAlertAndRecovery(t *testing.T) {
	e := newEnv(t)
	e.enrolAgentAt(map[string]string{}, 7)
	in := map[string]any{"service_id": e.svc, "name": "Signing", "kind": "celestia_validator", "target": "A6AE5A4868BE44FF6BBA721467406E75F641C698"}
	e.call("POST", "/api/v1/checks", e.token, in, 400, nil)
	id := e.enrolAgentAt(map[string]string{}, 8)
	var c struct{ ID string }
	e.call("POST", "/api/v1/checks", e.token, in, 201, &c)
	if a := e.assignedAgents(c.ID); len(a) != 1 || !a[id] {
		t.Fatalf("assignments %v", a)
	}
	e.call("PATCH", "/api/v1/checks/"+c.ID, e.token, map[string]any{"config": map[string]any{"missed_blocks": 0}}, 400, nil)
	ctx := context.Background()
	for i, ok := range []bool{false, true} {
		err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
			_, err := checks.IngestBatch(ctx, tx, checks.AgentInfo{ID: id}, checks.Batch{Seq: int64(i + 1), Results: []checks.Result{{CheckID: c.ID, TS: time.Now(), OK: ok, DetailJSON: `{"height":777,"votes":"MMMMM","private":"hidden"}`}}})
			if err != nil {
				return err
			}
			state, err := checks.Evaluate(ctx, tx, e.s.Engine.Raiser(), c.ID)
			if err != nil {
				return err
			}
			if state != []string{"down", "up"}[i] {
				t.Fatalf("state %q after ok=%v", state, ok)
			}
			var incident string
			if err := tx.QueryRow(ctx, "SELECT state FROM incident WHERE service_id=$1 AND source='check'", e.svc).Scan(&incident); err != nil {
				return err
			}
			if incident != []string{"triggered", "resolved"}[i] {
				t.Fatalf("incident %q after ok=%v", incident, ok)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		var h struct {
			Locations []struct{ Celestia map[string]any }
		}
		e.call("GET", "/api/v1/checks/"+c.ID+"/history", e.token, nil, 200, &h)
		if len(h.Locations) != 1 || h.Locations[0].Celestia["height"] != float64(777) || h.Locations[0].Celestia["private"] != nil {
			t.Fatalf("history %+v", h)
		}
	}
}
