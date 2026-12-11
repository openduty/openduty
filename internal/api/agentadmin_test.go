package api

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/agentsrv"
	"github.com/openduty/openduty/internal/checks"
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
		// One minor behind, whatever the current minor is.
		_, err := tx.Exec(ctx, `UPDATE agent SET last_seen_at = now() - interval '1 hour', clock_skew_ms = 9000, protocol_minor = $1`, agentsrv.CurrentMinor-1)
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

// enrolAgentAt enrols an agent that reports the given protocol minor and returns its id.
func (e *env) enrolAgentAt(labels map[string]string, minor int) string {
	e.t.Helper()
	var out struct {
		Token string `json:"enrolment_token"`
	}
	e.call("POST", "/api/v1/agents/enrolments", e.token, map[string]any{"labels": labels}, 201, &out)
	id, _, err := e.store.AgentEnrol(context.Background(), agentsrv.HashEnrolmentToken(out.Token), "a", []byte(uniq("s")), "1", minor)
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) assignedAgents(checkID string) map[string]bool {
	e.t.Helper()
	ctx := context.Background()
	got := map[string]bool{}
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT agent_id::text FROM agent_assignment WHERE check_id = $1::uuid`, checkID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			got[id] = true
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatal(err)
	}
	return got
}

func TestNewKindsAreOnlyAssignedToAgentsThatKnowThem(t *testing.T) {
	e := newEnv(t)
	zone := uniq("z")
	old := e.enrolAgentAt(map[string]string{"zone": zone}, 1)
	fresh := e.enrolAgentAt(map[string]string{"zone": zone}, 2)
	sel := map[string]string{"zone": zone}
	mk := func(kind, target string) (id string, resp struct {
		ID       string `json:"id"`
		Matching int    `json:"matching_agents"`
		Upgrade  int    `json:"agents_needing_upgrade"`
	}) {
		e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq("k"), "kind": kind, "target": target, "agent_selector": sel}, 201, &resp)
		return resp.ID, resp
	}

	// An old kind still goes to both agents.
	httpID, _ := mk("http", "https://example.com")
	if got := e.assignedAgents(httpID); !got[old] || !got[fresh] {
		t.Fatalf("http should reach both agents: %v", got)
	}
	// A newer kind reaches only the agent that speaks it, and the response says why one is missing.
	redisID, r := mk("redis", "cache.internal:6379")
	if got := e.assignedAgents(redisID); got[old] || !got[fresh] || len(got) != 1 {
		t.Fatalf("redis must reach only the up-to-date agent: %v", got)
	}
	if r.Matching != 1 || r.Upgrade != 1 {
		t.Fatalf("matching and upgrade counts: %+v", r)
	}
	// Upgrading the old agent and reconciling hands it the check.
	if err := e.store.AgentTouch(context.Background(), old, "2", 2, 0); err != nil {
		t.Fatal(err)
	}
	mk("tcp", "db.internal:5432") // any create reconciles
	if got := e.assignedAgents(redisID); !got[old] || !got[fresh] {
		t.Fatalf("after the upgrade both agents should have it: %v", got)
	}
	// And a downgrade takes it away again.
	ctx := context.Background()
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE agent SET protocol_minor = 1 WHERE id = $1::uuid`, old); err != nil {
			return err
		}
		return checks.Reconcile(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
	if got := e.assignedAgents(redisID); got[old] || !got[fresh] {
		t.Fatalf("an agent that no longer qualifies loses the check: %v", got)
	}
}

func TestHostChecksMeasureExactlyOneMachine(t *testing.T) {
	e := newEnv(t)
	label := uniq("h")
	mk := func(want int, target string, sel map[string]string, extra map[string]any, out any) {
		body := map[string]any{"service_id": e.svc, "name": uniq("host"), "kind": "host", "target": target}
		if sel != nil {
			body["agent_selector"] = sel
		}
		for k, v := range extra {
			body[k] = v
		}
		e.call("POST", "/api/v1/checks", e.token, body, want, out)
	}
	one := e.enrolAgentAt(map[string]string{"host": label}, 2)
	_ = one

	// Targets.
	for _, bad := range []string{"gpu", "cpu:", "cpu:0", "disk", "disk:", "disk:relative", "memory:/", "load:1", "load1", "loads", ""} {
		mk(400, bad, map[string]string{"host": label}, nil, nil)
	}
	// A selector is mandatory: with none, the check would run on every agent.
	mk(400, "cpu", nil, nil, nil)
	mk(400, "cpu", map[string]string{}, nil, nil)
	// It must match an agent, and exactly one.
	mk(400, "cpu", map[string]string{"host": "nobody-has-this"}, nil, nil)
	// Valid, and the default quorum is 1.
	var ok struct {
		ID       string `json:"id"`
		CQ       int    `json:"confirm_quorum"`
		Matching int    `json:"matching_agents"`
	}
	mk(201, "disk:/var/lib", map[string]string{"host": label}, map[string]any{"config": map[string]any{"max_percent": 85}}, &ok)
	if ok.CQ != 1 || ok.Matching != 1 {
		t.Fatalf("%+v", ok)
	}
	mk(201, "memory", map[string]string{"host": label}, nil, nil)
	for _, tgt := range []string{"load", "load5", "load15"} {
		mk(201, tgt, map[string]string{"host": label}, map[string]any{"config": map[string]any{"max_per_cpu": 1.5}}, nil)
	}
	for _, bad := range []any{0, 0.01, 1001, "2", true} {
		mk(400, "load", map[string]string{"host": label}, map[string]any{"config": map[string]any{"max_per_cpu": bad}}, nil)
	}
	mk(201, "cpu", map[string]string{"host": label}, map[string]any{"config": map[string]any{"max_percent": 95, "sample_ms": 2000}}, nil)

	// Two agents with the same label make it ambiguous, and the error says why.
	e.enrolAgentAt(map[string]string{"host": label}, 2)
	var errBody struct {
		Error string `json:"error"`
	}
	mk(400, "cpu", map[string]string{"host": label}, nil, &errBody)
	if !strings.Contains(errBody.Error, "exactly one agent") || !strings.Contains(errBody.Error, "selects 2") {
		t.Fatalf("the error should explain the one-machine rule: %q", errBody.Error)
	}

	// An agent that is too old for the kind is named as the problem.
	old := uniq("old")
	e.enrolAgentAt(map[string]string{"host": old}, 1)
	mk(400, "cpu", map[string]string{"host": old}, nil, &errBody)
	if !strings.Contains(errBody.Error, "too old") {
		t.Fatalf("%q", errBody.Error)
	}

	// Bad options.
	mk(400, "cpu", map[string]string{"host": label + "x"}, map[string]any{"config": map[string]any{"max_percent": 150}}, nil)
	mk(400, "cpu", map[string]string{"host": label + "x"}, map[string]any{"config": map[string]any{"sample_ms": 50}}, nil)
	mk(400, "cpu", map[string]string{"host": label + "x"}, map[string]any{"config": map[string]any{"threshold": 80}}, nil)
}

// Agents that never stated a protocol minor are recorded as 0. Core has always accepted them,
// and kinds that predate versioning must keep reaching them.
func TestAgentsWithNoStatedProtocolStillGetTheOriginalKinds(t *testing.T) {
	e := newEnv(t)
	zone := uniq("z")
	bare := e.enrolAgentAt(map[string]string{"zone": zone}, 0)
	for _, kind := range []string{"http", "tcp", "tls", "dns"} {
		target := map[string]string{"http": "https://example.com", "tcp": "db.internal:5432", "tls": "example.com:443", "dns": "example.com"}[kind]
		var out struct {
			ID string `json:"id"`
		}
		e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq("k"), "kind": kind, "target": target, "agent_selector": map[string]string{"zone": zone}}, 201, &out)
		if !e.assignedAgents(out.ID)[bare] {
			t.Fatalf("a %s check must still reach an agent that reported no protocol minor", kind)
		}
	}
	var out struct {
		ID string `json:"id"`
	}
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq("k"), "kind": "icmp", "target": "db.internal", "agent_selector": map[string]string{"zone": zone}}, 201, &out)
	if e.assignedAgents(out.ID)[bare] {
		t.Fatal("but a newer kind must not")
	}
}

func TestLibP2PChecksValidateAndOnlyReachAgentsThatSpeakProtocolThree(t *testing.T) {
	e := newEnv(t)
	mk := func(want int, target string, extra map[string]any, out any) {
		body := map[string]any{"service_id": e.svc, "name": uniq("p2p"), "kind": "libp2p", "target": target}
		for k, v := range extra {
			body[k] = v
		}
		e.call("POST", "/api/v1/checks", e.token, body, want, out)
	}
	// A hostname with a _dnsaddr record, or a multiaddr.
	mk(201, "bootstrap.example.org", nil, nil)
	mk(201, "/dnsaddr/bootstrap.example.org", map[string]any{"config": map[string]any{"min_up": 2, "min_peers": 3}}, nil)
	mk(201, "/ip4/203.0.113.7/tcp/2121/p2p/12D3KooWD2o1AnFuqdc2vjzPWKXFrdzPzf1XYwD9T7SmkGCVBfue", nil, nil)
	mk(400, "", nil, nil)
	mk(400, "two words", nil, nil)
	mk(400, "/not/a/multiaddr", nil, nil)
	mk(400, "/ip4/203.0.113.7/tcp/2121", map[string]any{"config": map[string]any{"keyword": "x"}}, nil)
	mk(400, "bootstrap.example.org", map[string]any{"config": map[string]any{"min_up": 0}}, nil)

	zone := uniq("z")
	old := e.enrolAgentAt(map[string]string{"zone": zone}, 2)
	fresh := e.enrolAgentAt(map[string]string{"zone": zone}, 3)
	var resp struct {
		ID       string `json:"id"`
		Matching int    `json:"matching_agents"`
		Upgrade  int    `json:"agents_needing_upgrade"`
	}
	mk(201, "peers.example.org", map[string]any{"agent_selector": map[string]string{"zone": zone}}, &resp)
	if got := e.assignedAgents(resp.ID); got[old] || !got[fresh] || len(got) != 1 {
		t.Fatalf("a libp2p check must reach only agents on protocol 3: %v", got)
	}
	if resp.Matching != 1 || resp.Upgrade != 1 {
		t.Fatalf("%+v", resp)
	}
}
