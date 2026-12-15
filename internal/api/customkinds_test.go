package api

import (
	"context"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/tenancy"
)

// declareKind enrols an agent with the labels and records a declaration for it, as the agent's Hello would.
func (e *env) declareKind(labels map[string]string, name, schema string, secrets []string) string {
	e.t.Helper()
	e.enrolAgent(labels)
	d, err := checks.ParseDeclaration(name, "Probe "+name, "Host", "db1.internal", schema, secrets)
	if err != nil {
		e.t.Fatal(err)
	}
	var id string
	err = e.store.InTenant(context.Background(), e.org, "", func(tx tenancy.TenantTx) error {
		if err := tx.QueryRow(context.Background(), `SELECT id::text FROM agent WHERE labels @> $1::jsonb ORDER BY created_at DESC LIMIT 1`, labels).Scan(&id); err != nil {
			return err
		}
		return checks.StoreDeclarations(context.Background(), tx, id, []checks.Declaration{d})
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func TestCustomChecksAreValidatedAgainstWhatAgentsDeclared(t *testing.T) {
	e := newEnv(t)
	const schema = `{"type":"object","properties":{"count":{"type":"integer","minimum":1,"maximum":10}},"required":["count"]}`
	lab := uniq("lab")
	e.declareKind(map[string]string{"lab": lab}, "probe", schema, []string{"token"})
	e.enrolAgent(map[string]string{"lab": lab}) // same labels, declares nothing
	mk := func(m map[string]any) map[string]any {
		out := map[string]any{"service_id": e.svc, "name": uniq("c"), "kind": "custom:probe", "target": "db1", "agent_selector": map[string]string{"lab": lab}, "config": map[string]any{"count": 3}}
		for k, v := range m {
			out[k] = v
		}
		return out
	}

	var listed struct {
		Enabled bool `json:"enabled"`
		Kinds   []struct {
			Name   string         `json:"name"`
			Title  string         `json:"title"`
			Config map[string]any `json:"config"`
			Agents int            `json:"agents"`
		} `json:"kinds"`
	}
	e.call("GET", "/api/v1/custom-kinds", e.token, nil, 200, &listed)
	if !listed.Enabled || len(listed.Kinds) != 1 || listed.Kinds[0].Name != "probe" || listed.Kinds[0].Agents != 1 || listed.Kinds[0].Config["type"] != "object" {
		t.Fatalf("custom kinds listing: %+v", listed)
	}

	var ok struct{ ID string }
	e.call("POST", "/api/v1/checks", e.token, mk(nil), 201, &ok)
	// Options outside the schema, out of range, missing, or of the wrong type are refused with a reason.
	e.call("POST", "/api/v1/checks", e.token, mk(map[string]any{"config": map[string]any{"count": 99}}), 400, nil)
	e.call("POST", "/api/v1/checks", e.token, mk(map[string]any{"config": map[string]any{}}), 400, nil)
	e.call("POST", "/api/v1/checks", e.token, mk(map[string]any{"config": map[string]any{"count": 2, "x": 1}}), 400, nil)
	e.call("POST", "/api/v1/checks", e.token, mk(map[string]any{"config": map[string]any{"count": "2"}}), 400, nil)
	// A kind nobody offers, or one offered only to other labels, cannot be created.
	e.call("POST", "/api/v1/checks", e.token, mk(map[string]any{"kind": "custom:ghost"}), 400, nil)
	e.call("POST", "/api/v1/checks", e.token, mk(map[string]any{"agent_selector": map[string]string{"lab": "elsewhere"}}), 400, nil)
	e.call("POST", "/api/v1/checks", e.token, mk(map[string]any{"agent_selector": map[string]string{"hosted": "true"}}), 400, nil)
	// A custom name that looks like a built-in is still only a custom kind.
	e.call("POST", "/api/v1/checks", e.token, mk(map[string]any{"kind": "custom:http"}), 400, nil)
	e.call("POST", "/api/v1/checks", e.token, mk(map[string]any{"target": ""}), 400, nil)

	// Updating options re-validates them.
	e.call("PATCH", "/api/v1/checks/"+ok.ID, e.token, map[string]any{"config": map[string]any{"count": 5}}, 200, nil)
	e.call("PATCH", "/api/v1/checks/"+ok.ID, e.token, map[string]any{"config": map[string]any{"count": 0}}, 400, nil)

	// Secrets: only the names the kind declares, only as vars.
	var withSecret struct{ ID string }
	e.call("POST", "/api/v1/checks", e.token, mk(map[string]any{"secrets": map[string]any{"vars": map[string]string{"token": "s3cret"}}}), 201, &withSecret)
	var declaring, bystander string
	e.store.InTenant(context.Background(), e.org, "", func(tx tenancy.TenantTx) error {
		tx.QueryRow(context.Background(), `SELECT agent_id::text FROM agent_kind LIMIT 1`).Scan(&declaring)
		return tx.QueryRow(context.Background(), `SELECT id::text FROM agent WHERE id::text <> $1 ORDER BY created_at LIMIT 1`, declaring).Scan(&bystander)
	})
	e.store.InTenant(context.Background(), e.org, "", func(tx tenancy.TenantTx) error {
		specs, _, err := checks.AssignmentsForBox(context.Background(), tx, declaring, e.s.Secrets)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, sp := range specs {
			if sp.ID == withSecret.ID {
				found = true
				if !strings.Contains(sp.ConfigJSON, `"secret_vars":{"token":"s3cret"}`) {
					t.Errorf("the declaring agent should receive the sealed secret merged into the config: %s", sp.ConfigJSON)
				}
			}
		}
		if !found {
			t.Error("the declaring agent was not assigned the check")
		}
		other, _, err := checks.AssignmentsForBox(context.Background(), tx, bystander, e.s.Secrets)
		if err != nil {
			t.Fatal(err)
		}
		for _, sp := range other {
			if sp.ID == withSecret.ID || strings.Contains(sp.ConfigJSON, "s3cret") {
				t.Errorf("an agent that did not declare the kind must never see the check or its secret: %+v", sp)
			}
		}
		return nil
	})
	e.call("POST", "/api/v1/checks", e.token, mk(map[string]any{"secrets": map[string]any{"vars": map[string]string{"other": "s3cret"}}}), 400, nil)
	e.call("POST", "/api/v1/checks", e.token, mk(map[string]any{"secrets": map[string]any{"bearer_token": "s3cret"}}), 400, nil)

	// An org that turns custom kinds off can neither create nor list them; a viewer cannot flip the switch.
	viewer := e.makeMember("viewer")
	e.call("PUT", "/api/v1/custom-kinds/settings", viewer, map[string]any{"enabled": false}, 403, nil)
	e.call("PUT", "/api/v1/custom-kinds/settings", e.token, map[string]any{"enabled": false}, 200, nil)
	e.call("POST", "/api/v1/checks", e.token, mk(nil), 400, nil)
	e.call("GET", "/api/v1/custom-kinds", e.token, nil, 200, &listed)
	if listed.Enabled || len(listed.Kinds) != 0 {
		t.Fatalf("with custom kinds off nothing is offered: %+v", listed)
	}
	e.call("PUT", "/api/v1/custom-kinds/settings", e.token, map[string]any{"enabled": true}, 200, nil)
	e.call("POST", "/api/v1/checks", e.token, mk(nil), 201, nil)
}
