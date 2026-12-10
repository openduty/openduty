package api

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/agentsrv"
	"github.com/openduty/openduty/internal/tenancy"
)

func (e *env) enrolAgent(labels map[string]string) string {
	e.t.Helper()
	var out struct {
		Token string `json:"enrolment_token"`
	}
	e.call("POST", "/api/v1/agents/enrolments", e.token, map[string]any{"labels": labels}, 201, &out)
	if !strings.HasPrefix(out.Token, "odenr_") {
		e.t.Fatalf("token %q", out.Token)
	}
	ctx := context.Background()
	if _, _, err := e.store.AgentEnrol(ctx, agentsrv.HashEnrolmentToken(out.Token), "a", []byte(uniq("s")), "1", 1); err != nil {
		e.t.Fatal(err)
	}
	return out.Token
}

func TestCheckValidationAndQuorumDefaults(t *testing.T) {
	e := newEnv(t)
	base := func(m map[string]any) map[string]any {
		out := map[string]any{"service_id": e.svc, "name": uniq("c"), "kind": "http", "target": "https://example.com"}
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	// Validation: unknown kinds are refused, targets are checked per kind.
	e.call("POST", "/api/v1/checks", e.token, base(map[string]any{"kind": "ftp", "target": "x.test:21"}), 400, nil)
	e.call("POST", "/api/v1/checks", e.token, base(map[string]any{"target": "ftp://x"}), 400, nil)
	e.call("POST", "/api/v1/checks", e.token, base(map[string]any{"kind": "tcp", "target": "no-port"}), 400, nil)
	e.call("POST", "/api/v1/checks", e.token, base(map[string]any{"timeout_seconds": 90, "interval_seconds": 60}), 400, nil)
	e.call("POST", "/api/v1/checks", e.token, base(map[string]any{"service_id": ""}), 400, nil)

	// With no matching agents, quorum defaults to 1.
	var c1 struct {
		ID string
		CQ int `json:"confirm_quorum"`
	}
	e.call("POST", "/api/v1/checks", e.token, base(map[string]any{"agent_selector": map[string]string{"zone": "solo"}}), 201, &c1)
	if c1.CQ != 1 {
		t.Fatalf("quorum %d", c1.CQ)
	}
	// With two matching agents it defaults to 2...
	e.enrolAgent(map[string]string{"zone": "pair"})
	e.enrolAgent(map[string]string{"zone": "pair"})
	var c2 struct {
		CQ       int `json:"confirm_quorum"`
		Matching int `json:"matching_agents"`
	}
	e.call("POST", "/api/v1/checks", e.token, base(map[string]any{"agent_selector": map[string]string{"zone": "pair"}}), 201, &c2)
	if c2.CQ != 2 || c2.Matching != 2 {
		t.Fatalf("%+v", c2)
	}
	// ...an explicit value always wins, and is later NUDGED about, never silently rewritten.
	var c3 struct {
		ID string
		CQ int `json:"confirm_quorum"`
	}
	e.call("POST", "/api/v1/checks", e.token, base(map[string]any{"agent_selector": map[string]string{"zone": "pair"}, "confirm_quorum": 1}), 201, &c3)
	if c3.CQ != 1 {
		t.Fatal("explicit quorum overridden")
	}
	var list struct {
		Checks []struct {
			ID         string `json:"id"`
			CQ         int    `json:"confirm_quorum"`
			Suggestion string `json:"quorum_suggestion"`
			Assigned   int    `json:"assigned_agents"`
		}
	}
	e.call("GET", "/api/v1/checks", e.token, nil, 200, &list)
	found := false
	for _, c := range list.Checks {
		if c.ID == c3.ID {
			found = true
			if c.CQ != 1 || c.Suggestion == "" || c.Assigned != 2 {
				t.Fatalf("%+v", c)
			}
		}
	}
	if !found {
		t.Fatal("check not listed")
	}
}

func TestEnrolmentAuthRevocationAndAgentList(t *testing.T) {
	e := newEnv(t)
	// Unauthenticated access is refused.
	e.call("POST", "/api/v1/agents/enrolments", "", map[string]any{}, 401, nil)
	e.call("GET", "/api/v1/agents", "bogus", nil, 401, nil)

	e.enrolAgent(map[string]string{"region": "eu"})
	var l struct {
		Agents []struct {
			ID          string `json:"id"`
			State       string
			Assignments int
			Stale       bool
			Lag         int `json:"protocol_lag"`
		}
	}
	e.call("GET", "/api/v1/agents", e.token, nil, 200, &l)
	if len(l.Agents) != 1 || l.Agents[0].State != "active" || l.Agents[0].Lag != agentsrv.CurrentMinor-1 {
		t.Fatalf("%+v", l)
	}
	id := l.Agents[0].ID
	e.call("POST", "/api/v1/agents/"+id+"/revoke", e.token, nil, 200, nil)
	e.call("POST", "/api/v1/agents/00000000-0000-0000-0000-000000000000/revoke", e.token, nil, 404, nil)
	e.call("GET", "/api/v1/agents", e.token, nil, 200, &l)
	if l.Agents[0].State != "revoked" {
		t.Fatal("not revoked")
	}
	// Mutations are audited.
	var aud struct {
		Entries []struct{ Action string } `json:"entries"`
	}
	e.call("GET", "/api/v1/audit", e.token, nil, 200, &aud)
	if !strings.Contains(string(mustJSON(aud)), "revoke") {
		t.Fatalf("revocation not audited: %+v", aud)
	}
}

func TestDNSBaselineAcceptStoresObservedAnswersAndBumpsVersion(t *testing.T) {
	e := newEnv(t)
	var c struct{ ID string }
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq("dns"), "kind": "dns", "target": "svc.example.test"}, 201, &c)
	// Nothing observed yet.
	e.call("POST", "/api/v1/checks/"+c.ID+"/baseline", e.token, nil, 400, nil)
	// A non-DNS check has no baseline.
	var h struct{ ID string }
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq("h"), "kind": "http", "target": "https://example.com"}, 201, &h)
	e.call("POST", "/api/v1/checks/"+h.ID+"/baseline", e.token, nil, 400, nil)

	ctx := context.Background()
	var agent string
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO agent (org_id, name, session_hash) VALUES ($1::uuid,'a',$2) RETURNING id::text`, e.org, []byte(uniq("h"))).Scan(&agent); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO check_result (org_id, check_id, agent_id, ts, received_at, ok, latency_ms, detail_json) VALUES ($1::uuid,$2::uuid,$3::uuid,now(),now(),true,3,'{"answers":"10.0.0.1,10.0.0.2"}')`, e.org, c.ID, agent)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var out struct{ Baseline string }
	e.call("POST", "/api/v1/checks/"+c.ID+"/baseline", e.token, nil, 200, &out)
	if out.Baseline != "10.0.0.1,10.0.0.2" {
		t.Fatalf("%+v", out)
	}
	var cfg string
	var ver int
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT config_json::text, version FROM check_def WHERE id = $1::uuid`, c.ID).Scan(&cfg, &ver)
	})
	if !strings.Contains(cfg, "10.0.0.1,10.0.0.2") || ver < 2 {
		t.Fatalf("%s v%d", cfg, ver)
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func TestWebAgentsPanelShowsStaleSkewAndProtocolLag(t *testing.T) {
	e := newEnv(t)
	b := newBrowser(t, e)
	if code, _, loc := b.do("GET", "/agents", nil, ""); code != 303 || loc != "/login" {
		t.Fatalf("anon: %d %s", code, loc)
	}
	e.enrolAgent(map[string]string{"region": "<b>eu</b>"})
	ctx := context.Background()
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE agent SET last_seen_at = now() - interval '1 hour', clock_skew_ms = 9000, protocol_minor = 0`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	b.do("POST", "/login", url.Values{"email": {e.email}, "password": {"correct-horse-1"}}, b.base)
	code, body, _ := b.do("GET", "/agents", nil, "")
	if code != 200 || !strings.Contains(body, "stale") || !strings.Contains(body, "clock off by 9000 ms") || !strings.Contains(body, "protocol 1 behind") {
		t.Fatalf("%d %s", code, body)
	}
	if strings.Contains(body, "<b>eu</b>") {
		t.Fatal("label was not escaped")
	}
}

func TestMeAndMembersEndpoints(t *testing.T) {
	e := newEnv(t)
	var me struct {
		User struct{ ID, Email string }
		Role string
		Can  map[string]bool
		Orgs []struct {
			ID string `json:"id"`
		}
	}
	e.call("GET", "/api/v1/me", e.token, nil, 200, &me)
	if me.User.ID != e.user || me.Role != "owner" || !me.Can["manage"] || len(me.Orgs) != 1 {
		t.Fatalf("%+v", me)
	}
	var m struct{ Members []struct{ ID, Role string } }
	e.call("GET", "/api/v1/members", e.token, nil, 200, &m)
	if len(m.Members) != 1 || m.Members[0].ID != e.user {
		t.Fatalf("%+v", m)
	}
	e.call("GET", "/api/v1/me", "", nil, 401, nil)
}

func TestNewCheckKindsValidateTargetsConfigAndInterval(t *testing.T) {
	e := newEnv(t)
	mk := func(kind, target string, extra map[string]any) map[string]any {
		out := map[string]any{"service_id": e.svc, "name": uniq("k"), "kind": kind, "target": target}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	post := func(want int, body map[string]any) { e.call("POST", "/api/v1/checks", e.token, body, want, nil) }

	// Valid targets, one per kind.
	for _, c := range []struct{ kind, target string }{
		{"icmp", "db.internal"}, {"icmp", "10.0.0.7"}, {"icmp", "2001:db8::1"},
		{"smtp", "mail.example.com:25"}, {"grpc", "api.internal:50051"},
		{"postgres", "db.internal:5432"}, {"redis", "cache.internal:6379"},
	} {
		post(201, mk(c.kind, c.target, nil))
	}
	post(201, mk("domain", "example.com", nil))

	// Targets that do not fit their kind.
	post(400, mk("icmp", "db.internal:80", nil))     // no port on a ping
	post(400, mk("icmp", "http://db.internal", nil)) // no URL
	post(400, mk("smtp", "mail.example.com", nil))   // needs host:port
	post(400, mk("redis", ":6379", nil))             // empty host
	post(400, mk("postgres", "db.internal:", nil))   // empty port
	post(400, mk("domain", "https://example.com", nil))
	post(400, mk("domain", "example.com:443", nil))

	// Options belong to their kind: an unknown or misplaced one is refused.
	post(400, mk("icmp", "db.internal", map[string]any{"config": map[string]any{"keyword": "x"}}))
	post(400, mk("redis", "cache.internal:6379", map[string]any{"config": map[string]any{"max_loss_percent": 10}}))
	post(400, mk("icmp", "db.internal", map[string]any{"config": map[string]any{"count": 99}}))
	post(400, mk("smtp", "mail.example.com:25", map[string]any{"config": map[string]any{"tls": true, "starttls": true}}))
	post(201, mk("icmp", "db.internal", map[string]any{"config": map[string]any{"count": 5, "max_loss_percent": 20, "max_rtt_ms": 150}}))
	post(201, mk("smtp", "mail.example.com:587", map[string]any{"config": map[string]any{"starttls": true}}))

	// Domain checks read a public registry, so they cannot run more than hourly.
	post(400, mk("domain", "example.org", map[string]any{"interval_seconds": 60}))
	post(201, mk("domain", "example.net", map[string]any{"interval_seconds": 3600}))
	var def struct {
		ID       string
		Interval int `json:"interval_seconds"`
	}
	e.call("POST", "/api/v1/checks", e.token, mk("domain", "example.io", nil), 201, &def)
	if def.ID == "" {
		t.Fatal("no id")
	}
	var list struct {
		Checks []struct {
			ID       string `json:"id"`
			Kind     string `json:"kind"`
			Interval int    `json:"interval_seconds"`
		} `json:"checks"`
	}
	e.call("GET", "/api/v1/checks", e.token, nil, 200, &list)
	found := false
	for _, c := range list.Checks {
		if c.ID == def.ID {
			found = true
			if c.Interval != 86400 {
				t.Fatalf("a domain check with no interval should default to daily, got %d", c.Interval)
			}
		}
	}
	if !found {
		t.Fatal("created domain check not listed")
	}
	// The same floor applies when editing.
	e.call("PATCH", "/api/v1/checks/"+def.ID, e.token, map[string]any{"interval_seconds": 30}, 400, nil)
	e.call("PATCH", "/api/v1/checks/"+def.ID, e.token, map[string]any{"interval_seconds": 7200}, 200, nil)
}
