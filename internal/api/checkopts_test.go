package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/incident"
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

func TestJourneyCheckAtTheAPIKeepsItsSecretVariablesPrivate(t *testing.T) {
	e := newEnv(t)
	zone := uniq("jz")
	e.enrolAgentAt(map[string]string{"zone": zone}, 4)
	steps := []any{
		map[string]any{"name": "login", "method": "POST", "url": "/login", "body": `{"password":"{{secret.pw}}"}`, "extract": map[string]any{"t": "json:$.token"}},
		map[string]any{"name": "me", "url": "/me", "headers": map[string]any{"Authorization": "Bearer {{var.t}}"}},
	}
	body := map[string]any{"service_id": e.svc, "name": uniq("journey"), "kind": "journey", "target": "https://shop.example.com",
		"agent_selector": map[string]string{"zone": zone}, "config": map[string]any{"steps": steps},
		"secrets": map[string]any{"vars": map[string]string{"pw": secretVal}}}
	var c struct {
		ID string
		// agents that match but are too old to run a journey are reported
		Upgrade int `json:"agents_needing_upgrade"`
	}
	e.call("POST", "/api/v1/checks", e.token, body, 201, &c)

	raw := e.call("GET", "/api/v1/checks", e.token, nil, 200, nil)
	if strings.Contains(string(raw), secretVal) {
		t.Fatalf("a secret variable came back from the API: %s", raw)
	}
	var l struct {
		Checks []struct {
			ID      string
			Kind    string
			Secrets map[string]any
			Config  map[string]any
		}
	}
	json.Unmarshal(raw, &l)
	seen := false
	for _, ch := range l.Checks {
		if ch.ID == c.ID {
			seen = true
			names, _ := ch.Secrets["var_names"].([]any)
			if ch.Kind != "journey" || len(names) != 1 || names[0] != "pw" || len(ch.Config["steps"].([]any)) != 2 {
				t.Fatalf("%+v", ch)
			}
		}
	}
	if !seen {
		t.Fatal("not listed")
	}

	ctx := context.Background()
	var cfgJSON string
	var enc []byte
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT config_json::text, secret_enc FROM check_def WHERE id = $1::uuid`, c.ID).Scan(&cfgJSON, &enc)
	})
	if len(enc) == 0 || strings.Contains(string(enc), secretVal) || strings.Contains(cfgJSON, secretVal) {
		t.Fatal("secret stored in the clear")
	}
	var specs []checks.Spec
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		var id string
		tx.QueryRow(ctx, `SELECT agent_id::text FROM agent_assignment WHERE check_id = $1::uuid LIMIT 1`, c.ID).Scan(&id)
		specs, _, _ = checks.AssignmentsForBox(ctx, tx, id, e.s.Secrets)
		return nil
	})
	got := false
	for _, sp := range specs {
		if sp.ID == c.ID {
			got = strings.Contains(sp.ConfigJSON, secretVal) && strings.Contains(sp.ConfigJSON, `"secret_vars"`)
		}
	}
	if !got {
		t.Fatal("the agent did not receive the secret variable")
	}

	// Refusals.
	post := func(mut func(map[string]any), want int) []byte {
		b := map[string]any{"service_id": e.svc, "name": uniq("j2"), "kind": "journey", "target": "https://shop.example.com",
			"agent_selector": map[string]string{"zone": zone}, "config": map[string]any{"steps": steps}}
		mut(b)
		return e.call("POST", "/api/v1/checks", e.token, b, want, nil)
	}
	post(func(b map[string]any) { b["secrets"] = map[string]any{"bearer_token": "x"} }, 400)
	post(func(b map[string]any) { b["secrets"] = map[string]any{"headers": map[string]string{"X-A": "x"}} }, 400)
	post(func(b map[string]any) { b["target"] = "ftp://shop.example.com" }, 400)
	post(func(b map[string]any) {
		b["config"] = map[string]any{"steps": []any{map[string]any{"url": "/x", "headers": map[string]any{"Authorization": "Bearer literal"}}}}
	}, 400)
	post(func(b map[string]any) { b["config"] = map[string]any{"steps": steps, "method": "GET"} }, 400)
	// variables are only for journeys
	h := map[string]any{"service_id": e.svc, "name": uniq("h"), "kind": "http", "target": "https://shop.example.com",
		"agent_selector": map[string]string{"zone": zone}, "secrets": map[string]any{"vars": map[string]string{"a": "b"}}}
	e.call("POST", "/api/v1/checks", e.token, h, 400, nil)
}

func TestJourneyNeedsAnAgentThatSpeaksProtocolFour(t *testing.T) {
	e := newEnv(t)
	zone := uniq("old")
	e.enrolAgentAt(map[string]string{"zone": zone}, 3)
	var c struct {
		ID      string
		Match   int `json:"matching_agents"`
		Upgrade int `json:"agents_needing_upgrade"`
	}
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq("j"), "kind": "journey", "target": "https://shop.example.com",
		"agent_selector": map[string]string{"zone": zone}, "config": map[string]any{"steps": []any{map[string]any{"url": "/x"}}}}, 201, &c)
	if c.Match != 0 || c.Upgrade != 1 {
		t.Fatalf("an agent on an older protocol cannot run a journey and must be reported as needing an upgrade: %+v", c)
	}
	if n := e.count(`SELECT count(*) FROM agent_assignment WHERE check_id = $1::uuid`, c.ID); n != 0 {
		t.Fatalf("an old agent was assigned the journey (%d)", n)
	}
}

func TestHistoryShowsEachJourneyStepOfAFailure(t *testing.T) {
	e := newEnv(t)
	var c struct{ ID string }
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq("j"), "kind": "journey", "target": "https://shop.example.com",
		"config": map[string]any{"steps": []any{map[string]any{"url": "/x"}}}}, 201, &c)
	agent := e.enrolAgentAt(map[string]string{"zone": uniq("z")}, 4)
	_ = agent
	e.ownerExec(func(cn *pgx.Conn) {
		ctx := context.Background()
		var org string
		if err := cn.QueryRow(ctx, `SELECT org_id::text FROM check_def WHERE id = $1::uuid`, c.ID).Scan(&org); err != nil {
			t.Fatal(err)
		}
		var agentID string
		if err := cn.QueryRow(ctx, `SELECT id::text FROM agent WHERE org_id = $1::uuid LIMIT 1`, org).Scan(&agentID); err != nil {
			t.Fatal(err)
		}
		for _, row := range []struct{ err, detail string }{
			{"step 2 (profile): unexpected status 401", `{"failed_step":2,"steps":[{"name":"login","ok":true,"status":200,"ms":41},{"name":"profile","ok":false,"status":401,"ms":12,"error":"unexpected status 401"}]}`},
			{"timeout", `{}`},
		} {
			if _, err := cn.Exec(ctx, `INSERT INTO check_result (org_id, check_id, agent_id, ts, received_at, ok, error, detail_json) VALUES ($1::uuid,$2::uuid,$5::uuid,now(),now(),false,$3,$4::jsonb)`, org, c.ID, row.err, row.detail, agentID); err != nil {
				t.Fatal(err)
			}
		}
	})
	var h struct {
		Failures []struct {
			Error string
			Steps []struct {
				Name string
				OK   bool
				MS   int
			}
		} `json:"recent_failures"`
	}
	e.call("GET", "/api/v1/checks/"+c.ID+"/history", e.token, nil, 200, &h)
	if len(h.Failures) != 2 {
		t.Fatalf("%+v", h)
	}
	var withSteps, without int
	for _, f := range h.Failures {
		if len(f.Steps) == 2 && f.Steps[0].Name == "login" && f.Steps[0].OK && !f.Steps[1].OK && f.Steps[1].MS == 12 {
			withSteps++
		} else if len(f.Steps) == 0 {
			without++
		}
	}
	if withSteps != 1 || without != 1 {
		t.Fatalf("each failure should carry its own steps, and a plain failure none: %+v", h.Failures)
	}
}

func TestAIPrivateAssignmentsAndCredentials(t *testing.T) {
	e := newEnv(t)
	labels := map[string]string{"zone": uniq("ai")}
	e.enrolAgentAt(labels, 8)
	body := map[string]any{"service_id": e.svc, "name": uniq("ai"), "kind": "helicone", "target": "https://api.helicone.ai", "agent_selector": labels,
		"config": map[string]any{"metric": "cost_usd", "threshold": 10, "window_minutes": 30}, "secrets": map[string]any{"bearer_token": secretVal}}
	const path = "/api/v1/checks"
	e.call("POST", path, e.token, body, 400, nil)
	id := e.enrolAgentAt(labels, 9)
	var c struct{ ID string }
	e.call("POST", path, e.token, body, 201, &c)
	if got := e.assignedAgents(c.ID); len(got) != 1 || !got[id] {
		t.Fatalf("assignments %v", got)
	}
	for _, patch := range []map[string]any{{"clear_secrets": true}, {"secrets": map[string]any{}}, {"agent_selector": map[string]string{"hosted": "true"}}, {"config": map[string]any{"bearer_token": secretVal}}} {
		e.call("PATCH", path+"/"+c.ID, e.token, patch, 400, nil)
	}
	e.call("PATCH", path+"/"+c.ID, e.token, map[string]any{"interval_seconds": 120}, 200, nil)
	e.call("PATCH", path+"/"+c.ID, e.token, map[string]any{"secrets": map[string]string{"bearer_token": secretVal + "2"}}, 200, nil)
	if strings.Contains(string(e.call("GET", path, e.token, nil, 200, nil)), secretVal) {
		t.Fatal("secret returned")
	}
	ctx := context.Background()
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		specs, _, err := checks.AssignmentsForBox(ctx, tx, id, e.s.Secrets)
		if err == nil && (len(specs) != 1 || !strings.Contains(specs[0].ConfigJSON, secretVal+"2")) {
			t.Error("missing rotated secret")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	body["kind"] = "langfuse"
	body["name"] = uniq("lf")
	e.call("POST", path, e.token, body, 400, nil)
	body["secrets"] = map[string]any{"basic_auth": map[string]string{"username": "pk", "password": secretVal}}
	e.call("POST", path, e.token, body, 201, nil)
	body["kind"] = "llm"
	body["name"] = uniq("llm")
	body["config"] = map[string]string{"model": "test", "prompt": "ping", "expect_contains": "pong"}
	delete(body, "secrets")
	e.call("POST", path, e.token, body, 400, nil)
	body["secrets"] = map[string]string{"bearer_token": secretVal}
	e.call("POST", path, e.token, body, 201, nil)
}

func TestAIValidation(t *testing.T) {
	for _, target := range []string{"http://test", "https://user:pass@test", "https://test?key=value", "https://test#secret", "https://:443"} {
		if validateTarget("llm", target) == nil {
			t.Errorf("accepted %q", target)
		}
	}
	for _, cfg := range []map[string]any{
		{"metric": "tokens", "threshold": 1.0, "window_minutes": 1.0},
		{"metric": "cost_usd", "window_minutes": 1.0},
		{"metric": "cost_usd", "threshold": -1.0, "window_minutes": 1.0},
		{"metric": "cost_usd", "threshold": 1.0, "window_minutes": 1.5},
		{"metric": "cost_usd", "threshold": 1.0, "window_minutes": 1441.0},
		{"metric": "error_percent", "threshold": 101.0, "window_minutes": 1.0},
		{"metric": "spend_ratio", "threshold": 1.0, "window_minutes": 1.0, "min_spend_usd": 0.0},
		{"metric": "spend_ratio", "threshold": 1.0, "window_minutes": 1.0},
	} {
		if checks.ValidateConfig("helicone", cfg) == nil {
			t.Errorf("accepted %v", cfg)
		}
	}
	for _, prompt := range []string{"  ", strings.Repeat("x", 4097)} {
		if checks.ValidateConfig("llm", map[string]any{"model": "test", "prompt": prompt, "expect_contains": "ok"}) == nil {
			t.Error("accepted invalid prompt")
		}
	}
}

func TestLLMIncidentLifecycle(t *testing.T) {
	e := newEnv(t)
	agent := e.enrolAgentAt(map[string]string{}, 9)
	const path = "/api/v1/checks"
	for i, tc := range []struct{ failure, stored string }{
		{"timeout", "timeout"},
		{"AI provider HTTP 429", "AI provider HTTP 429"},
		{"completion did not contain expected text", "completion did not contain expected text"},
		{"AI provider HTTP 429 private reply " + secretVal, "completion failed"},
	} {
		var c struct{ ID string }
		e.call("POST", path, e.token, map[string]any{
			"service_id": e.svc, "name": uniq("llm"), "kind": "llm", "target": "https://model.example/v1",
			"config":  map[string]string{"model": "test", "prompt": "private ping", "expect_contains": "private pong"},
			"secrets": map[string]string{"bearer_token": secretVal},
		}, 201, &c)
		for j, ok := range []bool{false, true} {
			ctx := t.Context()
			err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
				r := checks.Result{CheckID: c.ID, TS: time.Now(), OK: ok, Error: tc.failure, DetailJSON: `{"steps":[{"error":"private reply"}]}`}
				st, err := checks.IngestBatch(ctx, tx, checks.AgentInfo{ID: agent}, checks.Batch{Seq: int64(2*i + j + 1), Results: []checks.Result{r}})
				if err != nil {
					return err
				}
				if st.Live != 1 || len(st.Evaluate) != 1 || st.Evaluate[0] != c.ID {
					t.Fatalf("ingest %+v", st)
				}
				state, err := checks.Evaluate(ctx, tx, e.s.Engine.Raiser(), c.ID)
				if err != nil {
					return err
				}
				var incidentState, stored, detail string
				if err := tx.QueryRow(ctx, `SELECT state FROM incident WHERE service_id=$1 AND source='check' AND fingerprint=$2`, e.svc, incident.Fingerprint(e.svc, "check", "check:"+c.ID)).Scan(&incidentState); err != nil {
					return err
				}
				if err := tx.QueryRow(ctx, `SELECT error,detail_json::text FROM check_result WHERE check_id=$1 ORDER BY ts DESC LIMIT 1`, c.ID).Scan(&stored, &detail); err != nil {
					return err
				}
				if state != []string{"down", "up"}[j] || incidentState != []string{"triggered", "resolved"}[j] || stored != []string{tc.stored, ""}[j] || detail != "{}" {
					t.Fatalf("state=%s incident=%s error=%q detail=%s", state, incidentState, stored, detail)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			history := string(e.call("GET", path+"/"+c.ID+"/history", e.token, nil, 200, nil))
			if strings.Contains(history, "private ") || strings.Contains(history, secretVal) || !strings.Contains(history, tc.stored) {
				t.Fatal(history)
			}
		}
	}
}
