package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/tenancy"
)

const secretVal = "S3CRET-DO-NOT-LEAK"

func TestCheckCredentialsAreEncryptedNeverReturnedAndReachOnlyTheAgent(t *testing.T) {
	e := newEnv(t)
	zone := uniq("cz")
	e.enrolAgent(map[string]string{"zone": zone})
	body := map[string]any{"service_id": e.svc, "name": uniq("api"), "kind": "http", "target": "https://api.example.com/health",
		"agent_selector": map[string]string{"zone": zone},
		"config":         map[string]any{"keyword": "ok", "expect_status": []int{200}, "headers": map[string]any{"Accept": "application/json"}},
		"secrets":        map[string]any{"bearer_token": secretVal, "headers": map[string]string{"X-Api-Key": secretVal + "-hdr"}}}
	var c struct{ ID string }
	e.call("POST", "/api/v1/checks", e.token, body, 201, &c)

	// The list says what is set, never the values.
	raw := e.call("GET", "/api/v1/checks", e.token, nil, 200, nil)
	if strings.Contains(string(raw), secretVal) {
		t.Fatalf("a credential came back from the API: %s", raw)
	}
	var l struct {
		Checks []struct {
			ID      string
			Secrets map[string]any
			Config  map[string]any
		}
	}
	json.Unmarshal(raw, &l)
	var got map[string]any
	var cfg map[string]any
	for _, ch := range l.Checks {
		if ch.ID == c.ID {
			got, cfg = ch.Secrets, ch.Config
		}
	}
	if got["bearer_token"] != true || got["basic_auth"] != false || got["header_names"].([]any)[0] != "X-Api-Key" {
		t.Fatalf("summary %v", got)
	}
	if cfg["keyword"] != "ok" {
		t.Fatalf("config %v", cfg)
	}

	// At rest: no plaintext in the row, and it is not in config_json.
	ctx := context.Background()
	var cfgJSON string
	var enc []byte
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT config_json::text, secret_enc FROM check_def WHERE id = $1::uuid`, c.ID).Scan(&cfgJSON, &enc)
	}); err != nil {
		t.Fatal(err)
	}
	if len(enc) == 0 || strings.Contains(string(enc), secretVal) || strings.Contains(cfgJSON, secretVal) {
		t.Fatalf("secret stored in the clear: %q / %q", enc, cfgJSON)
	}

	// The agent, and only the agent's assignment set, receives them.
	var specs []checks.Spec
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		var id string
		tx.QueryRow(ctx, `SELECT agent_id::text FROM agent_assignment WHERE check_id = $1::uuid LIMIT 1`, c.ID).Scan(&id)
		var err error
		specs, _, err = checks.AssignmentsForBox(ctx, tx, id, e.s.Secrets)
		return err
	})
	var found bool
	for _, sp := range specs {
		if sp.ID == c.ID {
			found = true
			if !strings.Contains(sp.ConfigJSON, secretVal) || !strings.Contains(sp.ConfigJSON, `"keyword":"ok"`) {
				t.Fatalf("the agent did not get the merged config: %s", sp.ConfigJSON)
			}
		}
	}
	if !found {
		t.Fatal("check not assigned")
	}
	// Without the key the check is still delivered, minus credentials.
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		var id string
		tx.QueryRow(ctx, `SELECT agent_id::text FROM agent_assignment WHERE check_id = $1::uuid LIMIT 1`, c.ID).Scan(&id)
		specs, _, _ = checks.AssignmentsForBox(ctx, tx, id, nil)
		return nil
	})
	for _, sp := range specs {
		if sp.ID == c.ID && strings.Contains(sp.ConfigJSON, secretVal) {
			t.Fatal("secret merged without a key")
		}
	}
}

func TestCheckConfigAndCredentialValidationAtTheAPI(t *testing.T) {
	e := newEnv(t)
	mk := func(extra map[string]any) map[string]any {
		m := map[string]any{"service_id": e.svc, "name": uniq("v"), "kind": "http", "target": "https://example.com"}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	bad := []map[string]any{
		mk(map[string]any{"config": map[string]any{"keywrod": "x"}}),
		mk(map[string]any{"config": map[string]any{"headers": map[string]any{"Authorization": "Bearer " + secretVal}}}),
		mk(map[string]any{"target": "https://user:" + secretVal + "@example.com"}),
		mk(map[string]any{"kind": "tcp", "target": "h:1", "secrets": map[string]any{"bearer_token": "x"}}),
		mk(map[string]any{"secrets": map[string]any{"bearer_token": "t", "basic_auth": map[string]any{"username": "u", "password": "p"}}}),
		mk(map[string]any{"config": map[string]any{"expect_status": []int{999}}}),
	}
	for i, b := range bad {
		raw := e.call("POST", "/api/v1/checks", e.token, b, 400, nil)
		if strings.Contains(string(raw), secretVal) {
			t.Fatalf("case %d echoed the credential in its error: %s", i, raw)
		}
	}
}

func TestPatchCheckReplacesKeepsAndClearsCredentials(t *testing.T) {
	e := newEnv(t)
	var c struct{ ID string }
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq("p"), "kind": "http", "target": "https://example.com",
		"secrets": map[string]any{"bearer_token": "first"}}, 201, &c)
	state := func() (summary map[string]any, version int) {
		ctx := context.Background()
		var enc []byte
		e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
			return tx.QueryRow(ctx, `SELECT secret_enc, version FROM check_def WHERE id = $1::uuid`, c.ID).Scan(&enc, &version)
		})
		if len(enc) > 0 {
			sec, err := e.s.Secrets.Open(c.ID, enc)
			if err != nil {
				t.Fatal(err)
			}
			summary = map[string]any{"bearer": sec.BearerToken, "basic": sec.BasicAuth != nil}
		}
		return
	}
	s0, v0 := state()
	// Changing only the interval keeps the credentials, and bumps the version so agents refetch.
	e.call("PATCH", "/api/v1/checks/"+c.ID, e.token, map[string]any{"interval_seconds": 120}, 200, nil)
	if s, v := state(); s["bearer"] != "first" || v != v0+1 {
		t.Fatalf("%v v%d (was %v v%d)", s, v, s0, v0)
	}
	e.call("PATCH", "/api/v1/checks/"+c.ID, e.token, map[string]any{"secrets": map[string]any{"basic_auth": map[string]any{"username": "u", "password": "p"}}}, 200, nil)
	if s, _ := state(); s["bearer"] != "" || s["basic"] != true {
		t.Fatalf("replace: %v", s)
	}
	e.call("PATCH", "/api/v1/checks/"+c.ID, e.token, map[string]any{"clear_secrets": true}, 200, nil)
	if s, _ := state(); s != nil {
		t.Fatalf("clear: %v", s)
	}
	e.call("PATCH", "/api/v1/checks/"+c.ID, e.token, map[string]any{"config": map[string]any{"nope": 1}}, 400, nil)
	e.call("PATCH", "/api/v1/checks/00000000-0000-0000-0000-000000000000", e.token, map[string]any{"name": "x"}, 404, nil)
	// A viewer cannot change checks.
	_, tok := e.newResponder()
	e.call("PATCH", "/api/v1/checks/"+c.ID, tok, map[string]any{"name": "x"}, 403, nil)
}

func TestCredentialsRefusedWhenNoKeyIsConfigured(t *testing.T) {
	e := newEnv(t)
	e.s.Secrets = nil
	raw := e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq("n"), "kind": "http", "target": "https://example.com",
		"secrets": map[string]any{"bearer_token": secretVal}}, 400, nil)
	if !strings.Contains(string(raw), "OPENDUTY_SECRETS_KEY") || strings.Contains(string(raw), secretVal) {
		t.Fatalf("%s", raw)
	}
}
