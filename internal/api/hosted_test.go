package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/agentsrv"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/hosted"
	"github.com/openduty/openduty/internal/tenancy"
)

const (
	tokWest = "west-location-token"
	tokEast = "east-location-token"
)

func (e *env) withHosted() {
	e.t.Helper()
	cat, err := hosted.Parse("eu-west|Frankfurt|" + hosted.HashToken(tokWest) + ";us-east|Virginia|" + hosted.HashToken(tokEast))
	if err != nil {
		e.t.Fatal(err)
	}
	e.s.Hosted = cat
}

type hostedList struct {
	Locations []struct {
		Slug      string `json:"slug"`
		Name      string `json:"name"`
		Enabled   bool   `json:"enabled"`
		Connected bool   `json:"connected"`
	}
	MaxEnabled int `json:"max_enabled"`
}

func (l hostedList) enabled() []string {
	var out []string
	for _, x := range l.Locations {
		if x.Enabled {
			out = append(out, x.Slug)
		}
	}
	return out
}

type tenantsResp struct {
	Location string
	Tenants  []string
}

func TestEnablingHostedLocations(t *testing.T) {
	e := newEnv(t)
	e.withHosted()
	var l hostedList
	e.call("GET", "/api/v1/hosted/locations", e.token, nil, 200, &l)
	if len(l.Locations) != 2 || len(l.enabled()) != 0 || l.Locations[0].Name != "Frankfurt" || l.MaxEnabled != 5 {
		t.Fatalf("%+v", l)
	}

	e.call("PUT", "/api/v1/hosted/locations/eu-west", e.token, map[string]any{"enabled": true}, 200, nil)
	e.call("PUT", "/api/v1/hosted/locations/eu-west", e.token, map[string]any{"enabled": true}, 200, nil) // idempotent
	e.call("GET", "/api/v1/hosted/locations", e.token, nil, 200, &l)
	if got := l.enabled(); len(got) != 1 || got[0] != "eu-west" || l.Locations[0].Connected {
		t.Fatalf("%+v", l)
	}

	e.call("PUT", "/api/v1/hosted/locations/mars", e.token, map[string]any{"enabled": true}, 404, nil)
	e.call("PUT", "/api/v1/hosted/locations/eu-west", e.token, map[string]any{}, 400, nil)
	e.call("PUT", "/api/v1/hosted/locations/eu-west", "", map[string]any{"enabled": true}, 401, nil)

	// Anyone can look; only managers can change.
	_, _, viewer := e.newMember("viewer")
	e.call("GET", "/api/v1/hosted/locations", viewer, nil, 200, nil)
	e.call("PUT", "/api/v1/hosted/locations/us-east", viewer, map[string]any{"enabled": true}, 403, nil)
	_, _, responder := e.newMember("responder")
	e.call("PUT", "/api/v1/hosted/locations/us-east", responder, map[string]any{"enabled": true}, 403, nil)

	// Another organization's choice is its own.
	other := newEnv(t)
	other.withHosted()
	other.call("GET", "/api/v1/hosted/locations", other.token, nil, 200, &l)
	if len(l.enabled()) != 0 {
		t.Fatalf("another organization's setting is visible: %+v", l)
	}

	// An instance that offers none.
	bare := newEnv(t)
	bare.call("GET", "/api/v1/hosted/locations", bare.token, nil, 200, &l)
	if len(l.Locations) != 0 {
		t.Fatalf("%+v", l)
	}
	bare.call("PUT", "/api/v1/hosted/locations/eu-west", bare.token, map[string]any{"enabled": true}, 404, nil)
}

func TestTheOperatorSeesOnlyItsOwnLocationAndOnlyWithItsToken(t *testing.T) {
	e := newEnv(t)
	e.withHosted()
	other := newEnv(t)
	other.s.Hosted = e.s.Hosted
	e.call("PUT", "/api/v1/hosted/locations/eu-west", e.token, map[string]any{"enabled": true}, 200, nil)
	e.call("PUT", "/api/v1/hosted/locations/us-east", e.token, map[string]any{"enabled": true}, 200, nil)
	other.call("PUT", "/api/v1/hosted/locations/us-east", other.token, map[string]any{"enabled": true}, 200, nil)

	for _, tok := range []string{"", "nope", tokWest + "x", hosted.HashToken(tokWest), e.token} {
		e.call("GET", "/hosted/v1/tenants", tok, nil, 401, nil)
		e.call("POST", "/hosted/v1/tenants/"+e.org+"/enrolment", tok, nil, 401, nil)
	}
	var west, east tenantsResp
	e.call("GET", "/hosted/v1/tenants", tokWest, nil, 200, &west)
	e.call("GET", "/hosted/v1/tenants", tokEast, nil, 200, &east)
	has := func(r tenantsResp, org string) bool {
		for _, o := range r.Tenants {
			if o == org {
				return true
			}
		}
		return false
	}
	if west.Location != "eu-west" || !has(west, e.org) || has(west, other.org) {
		t.Fatalf("west: %+v", west)
	}
	if east.Location != "us-east" || !has(east, e.org) || !has(east, other.org) {
		t.Fatalf("east: %+v", east)
	}
}

func (e *env) hostedAgents(org string) (active, revoked int) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		if err := c.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE state='active'), count(*) FILTER (WHERE state='revoked') FROM agent WHERE org_id = $1::uuid AND labels ? 'hosted_location'`, org).Scan(&active, &revoked); err != nil {
			e.t.Fatal(err)
		}
	})
	return
}

type enrolResp struct {
	Token string `json:"enrolment_token"`
	Name  string
}

// enrolHosted does what the location's agent does: ask for an enrolment, then enrol with it.
func (e *env) enrolHosted(loc, tok, org string) (agentID string) {
	e.t.Helper()
	var r enrolResp
	e.call("POST", "/hosted/v1/tenants/"+org+"/enrolment", tok, nil, 201, &r)
	if !strings.HasPrefix(r.Token, "odenr_") || r.Name != "hosted-"+loc {
		e.t.Fatalf("%+v", r)
	}
	id, gotOrg, err := e.store.AgentEnrol(context.Background(), agentsrv.HashEnrolmentToken(r.Token), r.Name, agentsrv.HashEnrolmentToken(uniq("sess")), "test", 3)
	if err != nil || gotOrg != org {
		e.t.Fatalf("enrol: %v (org %s)", err, gotOrg)
	}
	return id
}

func TestAHostedAgentEnrolsOnlyForOrganizationsThatEnabledItsLocation(t *testing.T) {
	e := newEnv(t)
	e.withHosted()
	// Not enabled: no enrolment, and nothing is created.
	e.call("POST", "/hosted/v1/tenants/"+e.org+"/enrolment", tokWest, nil, 404, nil)
	e.call("POST", "/hosted/v1/tenants/not-a-uuid/enrolment", tokWest, nil, 400, nil)
	e.call("POST", "/hosted/v1/tenants/00000000-0000-0000-0000-000000000000/enrolment", tokWest, nil, 404, nil)

	e.call("PUT", "/api/v1/hosted/locations/eu-west", e.token, map[string]any{"enabled": true}, 200, nil)
	// Enabled for one location is not enabled for another.
	e.call("POST", "/hosted/v1/tenants/"+e.org+"/enrolment", tokEast, nil, 404, nil)

	id1 := e.enrolHosted("eu-west", tokWest, e.org)
	if a, r := e.hostedAgents(e.org); a != 1 || r != 0 {
		t.Fatalf("active %d revoked %d", a, r)
	}
	// Its labels are what the check selectors use, and the customer sees it among their agents.
	var labels string
	e.ownerExec(func(c *pgx.Conn) {
		if err := c.QueryRow(context.Background(), `SELECT labels::text FROM agent WHERE id = $1::uuid`, id1).Scan(&labels); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(labels, `"hosted": "true"`) || !strings.Contains(labels, `"hosted_location": "eu-west"`) {
		t.Fatalf("%s", labels)
	}

	// A hosted check is assigned to that agent.
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": "site", "kind": "http", "target": "https://example.com",
		"interval_seconds": 60, "agent_selector": map[string]string{"hosted_location": "eu-west"}}, 201, nil)
	assignedTo := func(agent string) (n int) {
		e.ownerExec(func(c *pgx.Conn) {
			if err := c.QueryRow(context.Background(), `SELECT count(*) FROM agent_assignment WHERE agent_id = $1::uuid`, agent).Scan(&n); err != nil {
				t.Fatal(err)
			}
		})
		return
	}
	_ = e.store.InTenant(context.Background(), e.org, "", func(tx tenancy.TenantTx) error { return checks.Reconcile(context.Background(), tx) })
	if assignedTo(id1) != 1 {
		t.Fatal("the hosted check was not assigned to the hosted agent")
	}

	// A second enrolment (the agent lost its state) revokes the first: nothing stale can still connect.
	id2 := e.enrolHosted("eu-west", tokWest, e.org)
	if assignedTo(id1) != 0 {
		t.Fatal("the replaced agent kept its assignments")
	}
	if a, r := e.hostedAgents(e.org); a != 1 || r != 1 || id1 == id2 {
		t.Fatalf("active %d revoked %d", a, r)
	}
	if ok, _ := e.store.AgentActive(context.Background(), id1); ok {
		t.Fatal("the replaced agent is still active")
	}
	if ok, _ := e.store.AgentActive(context.Background(), id2); !ok {
		t.Fatal("the new agent is not active")
	}

	// An enrolment is single use.
	var r enrolResp
	e.call("POST", "/hosted/v1/tenants/"+e.org+"/enrolment", tokWest, nil, 201, &r)
	if _, _, err := e.store.AgentEnrol(context.Background(), agentsrv.HashEnrolmentToken(r.Token), r.Name, agentsrv.HashEnrolmentToken(uniq("s1")), "t", 3); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.store.AgentEnrol(context.Background(), agentsrv.HashEnrolmentToken(r.Token), r.Name, agentsrv.HashEnrolmentToken(uniq("s2")), "t", 3); err == nil {
		t.Fatal("an enrolment token worked twice")
	}

	// Asking again before enrolling replaces the unused enrolment rather than piling them up.
	var a, b enrolResp
	e.call("POST", "/hosted/v1/tenants/"+e.org+"/enrolment", tokWest, nil, 201, &a)
	e.call("POST", "/hosted/v1/tenants/"+e.org+"/enrolment", tokWest, nil, 201, &b)
	if _, _, err := e.store.AgentEnrol(context.Background(), agentsrv.HashEnrolmentToken(a.Token), a.Name, agentsrv.HashEnrolmentToken(uniq("s3")), "t", 3); err == nil {
		t.Fatal("a superseded enrolment still worked")
	}
	if _, _, err := e.store.AgentEnrol(context.Background(), agentsrv.HashEnrolmentToken(b.Token), b.Name, agentsrv.HashEnrolmentToken(uniq("s4")), "t", 3); err != nil {
		t.Fatal(err)
	}
}

func TestCustomersCannotGiveTheirOwnAgentsAHostedLabel(t *testing.T) {
	e := newEnv(t)
	for _, k := range []string{"hosted", "hosted_location"} {
		e.call("POST", "/api/v1/agents/enrolments", e.token, map[string]any{"labels": map[string]string{k: "eu-west"}}, 400, nil)
	}
	e.call("POST", "/api/v1/agents/enrolments", e.token, map[string]any{"labels": map[string]string{"location": "dc1", "env": "prod"}}, 201, nil)
}

func TestDisablingALocationStopsItsAgentAndSaysWhatDependedOnIt(t *testing.T) {
	e := newEnv(t)
	e.withHosted()
	e.call("PUT", "/api/v1/hosted/locations/eu-west", e.token, map[string]any{"enabled": true}, 200, nil)
	agent := e.enrolHosted("eu-west", tokWest, e.org)

	var chk struct{ ID string }
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": "site", "kind": "http", "target": "https://example.com",
		"agent_selector": map[string]string{"hosted_location": "eu-west"}}, 201, &chk)
	assigned := func() int {
		n := 0
		_ = e.store.InTenant(context.Background(), e.org, "", func(tx tenancy.TenantTx) error {
			if err := checks.Reconcile(context.Background(), tx); err != nil {
				return err
			}
			return tx.QueryRow(context.Background(), `SELECT count(*) FROM agent_assignment WHERE agent_id = $1::uuid`, agent).Scan(&n)
		})
		return n
	}
	if assigned() != 1 {
		t.Fatalf("the check was not assigned to the hosted agent")
	}

	var out struct {
		Enabled     bool
		ChecksUsing int `json:"checks_using"`
	}
	e.call("PUT", "/api/v1/hosted/locations/eu-west", e.token, map[string]any{"enabled": false}, 200, &out)
	if out.Enabled || out.ChecksUsing != 1 {
		t.Fatalf("%+v", out)
	}
	if ok, _ := e.store.AgentActive(context.Background(), agent); ok {
		t.Fatal("the hosted agent can still connect after the location was turned off")
	}
	if assigned() != 0 {
		t.Fatal("the check is still assigned to the revoked agent")
	}
	var west tenantsResp
	e.call("GET", "/hosted/v1/tenants", tokWest, nil, 200, &west)
	for _, o := range west.Tenants {
		if o == e.org {
			t.Fatal("the operator is still told to serve this organization")
		}
	}
	e.call("POST", "/hosted/v1/tenants/"+e.org+"/enrolment", tokWest, nil, 404, nil)
}

func TestAnOrganizationCanUseAtMostFiveHostedLocations(t *testing.T) {
	e := newEnv(t)
	var parts []string
	for _, s := range []string{"aa-1", "bb-2", "cc-3", "dd-4", "ee-5", "ff-6"} {
		parts = append(parts, s+"|"+s+"|"+hosted.HashToken("t-"+s))
	}
	cat, err := hosted.Parse(strings.Join(parts, ";"))
	if err != nil {
		t.Fatal(err)
	}
	e.s.Hosted = cat
	for _, s := range []string{"aa-1", "bb-2", "cc-3", "dd-4", "ee-5"} {
		e.call("PUT", "/api/v1/hosted/locations/"+s, e.token, map[string]any{"enabled": true}, 200, nil)
	}
	e.call("PUT", "/api/v1/hosted/locations/ff-6", e.token, map[string]any{"enabled": true}, 409, nil)
	e.call("PUT", "/api/v1/hosted/locations/aa-1", e.token, map[string]any{"enabled": true}, 200, nil) // already on: fine
	e.call("PUT", "/api/v1/hosted/locations/ee-5", e.token, map[string]any{"enabled": false}, 200, nil)
	e.call("PUT", "/api/v1/hosted/locations/ff-6", e.token, map[string]any{"enabled": true}, 200, nil)
}

func TestHostedChecksAreHeldToWhatAHostedLocationCanDo(t *testing.T) {
	on := map[string]bool{"eu-west": true}
	hostedSel := map[string]string{"hosted_location": "eu-west"}
	for name, c := range map[string]struct {
		kind, target string
		cfg          map[string]any
		interval     int
		sel          map[string]string
		enabled      map[string]bool
		bad          string // "" = allowed; otherwise a fragment of the reason
	}{
		"public site":            {"http", "https://example.com/health", nil, 60, hostedSel, on, ""},
		"all hosted locations":   {"tcp", "example.com:443", nil, 60, map[string]string{"hosted": "true"}, on, ""},
		"public ip":              {"tcp", "8.8.8.8:53", nil, 300, hostedSel, on, ""},
		"icmp":                   {"icmp", "example.com", nil, 60, hostedSel, on, ""},
		"dns without resolvers":  {"dns", "example.com", map[string]any{"record": "A"}, 60, hostedSel, on, ""},
		"location not enabled":   {"http", "https://example.com", nil, 60, map[string]string{"hosted_location": "us-east"}, on, "turn the hosted location"},
		"none enabled":           {"http", "https://example.com", nil, 60, map[string]string{"hosted": "true"}, nil, "at least one hosted location"},
		"hosted must be true":    {"http", "https://example.com", nil, 60, map[string]string{"hosted": "yes"}, on, `"true"`},
		"mixed with other label": {"http", "https://example.com", nil, 60, map[string]string{"hosted_location": "eu-west", "env": "prod"}, on, "other labels"},
		"host kind":              {"host", "cpu", nil, 60, hostedSel, on, "cannot run from hosted"},
		"libp2p kind":            {"libp2p", "example.org", nil, 60, hostedSel, on, "cannot run from hosted"},
		"custom resolvers":       {"dns", "example.com", map[string]any{"resolvers": []any{"10.0.0.2"}}, 60, hostedSel, on, "resolvers"},
		"too frequent":           {"http", "https://example.com", nil, 30, hostedSel, on, "every 60 seconds"},
		"loopback":               {"http", "http://127.0.0.1:8080/", nil, 60, hostedSel, on, "public"},
		"metadata address":       {"http", "http://169.254.169.254/latest/meta-data", nil, 60, hostedSel, on, "public"},
		"private range":          {"tcp", "10.0.0.5:5432", nil, 60, hostedSel, on, "public"},
		"v6 loopback":            {"tcp", "[::1]:22", nil, 60, hostedSel, on, "public"},
		"localhost":              {"http", "http://localhost/", nil, 60, hostedSel, on, "public"},
		"internal name":          {"http", "http://db.internal/", nil, 60, hostedSel, on, "public"},
		"single label":           {"http", "http://intranet/", nil, 60, hostedSel, on, "public"},
		"bad tcp target":         {"tcp", "example.com", nil, 60, hostedSel, on, "host:port"},
	} {
		got := hostedCheckProblem(c.kind, c.target, c.cfg, c.interval, c.sel, c.enabled, nil, false)
		if (c.bad == "") != (got == "") || (c.bad != "" && !strings.Contains(got, c.bad)) {
			t.Errorf("%s: %q, want %q", name, got, c.bad)
		}
	}
}

func TestCreatingChecksForHostedLocations(t *testing.T) {
	e := newEnv(t)
	e.withHosted()
	mk := func(name string, over map[string]any, want int) {
		body := map[string]any{"service_id": e.svc, "name": name, "kind": "http", "target": "https://example.com", "interval_seconds": 60,
			"agent_selector": map[string]string{"hosted_location": "eu-west"}}
		for k, v := range over {
			body[k] = v
		}
		e.call("POST", "/api/v1/checks", e.token, body, want, nil)
	}
	mk("not yet", nil, 400) // the location is not on
	e.call("PUT", "/api/v1/hosted/locations/eu-west", e.token, map[string]any{"enabled": true}, 200, nil)
	mk("site", nil, 201)
	mk("private", map[string]any{"target": "http://10.0.0.1/"}, 400)
	mk("private by name", map[string]any{"target": "http://db.internal/"}, 400)
	mk("too fast", map[string]any{"interval_seconds": 30}, 400)
	mk("host", map[string]any{"kind": "host", "target": "cpu"}, 400)
	// The same private target is fine on the customer's own agents: the limit is the hosted pool's.
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": "own", "kind": "http", "target": "http://10.0.0.1/", "interval_seconds": 60}, 201, nil)
}

func TestAnOrganizationCanHaveAtMost25HostedChecks(t *testing.T) {
	e := newEnv(t)
	e.withHosted()
	e.call("PUT", "/api/v1/hosted/locations/eu-west", e.token, map[string]any{"enabled": true}, 200, nil)
	for i := 0; i < 25; i++ {
		e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": fmt.Sprint("c", i), "kind": "http", "target": "https://example.com",
			"interval_seconds": 60, "agent_selector": map[string]string{"hosted_location": "eu-west"}}, 201, nil)
	}
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": "c26", "kind": "http", "target": "https://example.com",
		"interval_seconds": 60, "agent_selector": map[string]string{"hosted": "true"}}, 409, nil)
	// Checks on the customer's own agents are not counted.
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": "mine", "kind": "http", "target": "https://example.com", "interval_seconds": 60}, 201, nil)
}

// ---- domain ownership ----

type domainResp struct {
	Domain      string
	Verified    bool
	Message     string
	RecordType  string `json:"record_type"`
	RecordName  string `json:"record_name"`
	RecordValue string `json:"record_value"`
}

func (e *env) withDomainRules(dns map[string][]string) {
	e.withHosted()
	e.s.HostedVerify = true
	e.s.LookupTXT = func(_ context.Context, name string) ([]string, error) { return dns[name], nil }
}

func TestCleanDomain(t *testing.T) {
	for in, want := range map[string]string{"example.com": "example.com", " Example.COM. ": "example.com", "a.b.example.co.uk": "a.b.example.co.uk", "xn--p1ai.xn--p1ai": "xn--p1ai.xn--p1ai"} {
		if got, err := cleanDomain(in); err != nil || got != want {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "com", "localhost", "8.8.8.8", "1.2.3.4.5", "[::1]", "db.internal", "x.local", "-a.com", "a-.com", "a..com", "a b.com", "a_b.com", "exa$mple.com", strings.Repeat("a", 64) + ".com", strings.Repeat("a.", 130) + "com", "http://example.com", "example.com/x"} {
		if got, err := cleanDomain(in); err == nil {
			t.Errorf("%q accepted as %q", in, got)
		}
	}
}

func TestCoveredBy(t *testing.T) {
	v := map[string]bool{"example.com": true, "api.shop.org": true}
	for host, want := range map[string]bool{
		"example.com": true, "www.example.com": true, "a.b.example.com": true, "EXAMPLE.com.": true,
		"notexample.com": false, "example.com.evil.net": false, "com": false, "shop.org": false, "api.shop.org": true, "x.api.shop.org": true, "other.shop.org": false, "": false,
	} {
		if got := coveredBy(host, v); got != want {
			t.Errorf("%q: %v, want %v", host, got, want)
		}
	}
}

func TestVerifyingADomainNeedsItsTXTRecord(t *testing.T) {
	e := newEnv(t)
	dom := fmt.Sprintf("site%d.example.com", uniqN())
	dns := map[string][]string{}
	e.withDomainRules(dns)

	var d domainResp
	e.call("POST", "/api/v1/hosted/domains", e.token, map[string]any{"domain": strings.ToUpper(dom) + "."}, 201, &d)
	if d.Domain != dom || d.Verified || d.RecordType != "TXT" || d.RecordName != "_openduty-verify."+dom || !strings.HasPrefix(d.RecordValue, "openduty-verify=") || len(d.RecordValue) != len("openduty-verify=")+32 {
		t.Fatalf("%+v", d)
	}
	var again domainResp
	e.call("POST", "/api/v1/hosted/domains", e.token, map[string]any{"domain": dom}, 200, &again) // idempotent, same token
	if again.RecordValue != d.RecordValue {
		t.Fatalf("the token changed: %s then %s", d.RecordValue, again.RecordValue)
	}

	var v domainResp
	e.call("POST", "/api/v1/hosted/domains/"+dom+"/verify", e.token, nil, 200, &v)
	if v.Verified || !strings.Contains(v.Message, "not found") {
		t.Fatalf("verified without a record: %+v", v)
	}
	dns[d.RecordName] = []string{"openduty-verify=" + strings.Repeat("0", 32), "unrelated"}
	e.call("POST", "/api/v1/hosted/domains/"+dom+"/verify", e.token, nil, 200, &v)
	if v.Verified || !strings.Contains(v.Message, "does not contain") {
		t.Fatalf("verified with the wrong value: %+v", v)
	}
	dns[d.RecordName] = []string{d.RecordValue + "x"}
	e.call("POST", "/api/v1/hosted/domains/"+dom+"/verify", e.token, nil, 200, &v)
	if v.Verified {
		t.Fatal("a value that merely starts with the right one was accepted")
	}
	// The record on the bare name (not under _openduty-verify) proves nothing.
	dns = map[string][]string{dom: {d.RecordValue}}
	e.s.LookupTXT = func(_ context.Context, name string) ([]string, error) { return dns[name], nil }
	e.call("POST", "/api/v1/hosted/domains/"+dom+"/verify", e.token, nil, 200, &v)
	if v.Verified {
		t.Fatal("the record on the wrong name was accepted")
	}
	dns = map[string][]string{d.RecordName: {"something", d.RecordValue}}
	e.call("POST", "/api/v1/hosted/domains/"+dom+"/verify", e.token, nil, 200, &v)
	if !v.Verified {
		t.Fatalf("%+v", v)
	}

	var list struct {
		Domains  []domainResp
		Required bool
	}
	e.call("GET", "/api/v1/hosted/domains", e.token, nil, 200, &list)
	if !list.Required || len(list.Domains) != 1 || !list.Domains[0].Verified {
		t.Fatalf("%+v", list)
	}
	e.call("POST", "/api/v1/hosted/domains/"+dom+"/verify", e.token, nil, 200, &v) // still fine once verified
	if !v.Verified {
		t.Fatal("a verified domain stopped verifying")
	}

	e.call("POST", "/api/v1/hosted/domains/never-added-"+dom+"/verify", e.token, nil, 404, nil)
	e.call("POST", "/api/v1/hosted/domains", e.token, map[string]any{"domain": "8.8.8.8"}, 400, nil)
	e.call("POST", "/api/v1/hosted/domains", e.token, map[string]any{"domain": "db.internal"}, 400, nil)
	e.call("POST", "/api/v1/hosted/domains", e.token, map[string]any{}, 400, nil)

	// Roles: anyone reads, only managers change.
	_, _, viewer := e.newMember("viewer")
	e.call("GET", "/api/v1/hosted/domains", viewer, nil, 200, nil)
	e.call("POST", "/api/v1/hosted/domains", viewer, map[string]any{"domain": "other-" + dom}, 403, nil)
	e.call("POST", "/api/v1/hosted/domains/"+dom+"/verify", viewer, nil, 403, nil)
	e.call("DELETE", "/api/v1/hosted/domains/"+dom, viewer, nil, 403, nil)
	e.call("GET", "/api/v1/hosted/domains", "", nil, 401, nil)
}

func TestAnotherOrganizationCannotUseMyVerifiedDomain(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	dom := fmt.Sprintf("mine%d.example.com", uniqN())
	dns := map[string][]string{}
	a.withDomainRules(dns)
	b.withDomainRules(dns)
	var d domainResp
	a.call("POST", "/api/v1/hosted/domains", a.token, map[string]any{"domain": dom}, 201, &d)
	dns[d.RecordName] = []string{d.RecordValue}
	a.call("POST", "/api/v1/hosted/domains/"+dom+"/verify", a.token, nil, 200, &d)

	// B sees nothing of A's, gets its own token, and A's record does not verify B's claim.
	var list struct{ Domains []domainResp }
	b.call("GET", "/api/v1/hosted/domains", b.token, nil, 200, &list)
	if len(list.Domains) != 0 {
		t.Fatalf("%+v", list)
	}
	var bd domainResp
	b.call("POST", "/api/v1/hosted/domains", b.token, map[string]any{"domain": dom}, 201, &bd)
	if bd.RecordValue == d.RecordValue {
		t.Fatal("two organizations were given the same token")
	}
	var v domainResp
	b.call("POST", "/api/v1/hosted/domains/"+dom+"/verify", b.token, nil, 200, &v)
	if v.Verified {
		t.Fatal("an organization verified a domain using another organization's record")
	}
	b.call("PUT", "/api/v1/hosted/locations/eu-west", b.token, map[string]any{"enabled": true}, 200, nil)
	b.call("POST", "/api/v1/checks", b.token, map[string]any{"service_id": b.svc, "name": "x", "kind": "http", "target": "https://" + dom, "interval_seconds": 60,
		"agent_selector": map[string]string{"hosted_location": "eu-west"}}, 400, nil)
}

func TestHostedChecksNeedAVerifiedDomain(t *testing.T) {
	e := newEnv(t)
	dom := fmt.Sprintf("shop%d.example.com", uniqN())
	dns := map[string][]string{}
	e.withDomainRules(dns)
	e.call("PUT", "/api/v1/hosted/locations/eu-west", e.token, map[string]any{"enabled": true}, 200, nil)
	mk := func(kind, target string, want int) {
		every := 60
		if kind == "domain" {
			every = 3600
		}
		e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq("c"), "kind": kind, "target": target, "interval_seconds": every,
			"agent_selector": map[string]string{"hosted_location": "eu-west"}}, want, nil)
	}
	mk("http", "https://"+dom+"/", 400) // not added
	var d domainResp
	e.call("POST", "/api/v1/hosted/domains", e.token, map[string]any{"domain": dom}, 201, &d)
	mk("http", "https://"+dom+"/", 400) // added but not verified
	dns[d.RecordName] = []string{d.RecordValue}
	e.call("POST", "/api/v1/hosted/domains/"+dom+"/verify", e.token, nil, 200, nil)

	mk("http", "https://"+dom+"/health", 201)
	mk("http", "https://www."+dom+"/", 201) // under the domain
	mk("tcp", dom+":443", 201)
	mk("tls", "api."+dom+":443", 201)
	mk("icmp", dom, 201)
	mk("domain", dom, 201)
	mk("http", "https://other-"+dom+"/", 400)            // a different name
	mk("http", "https://"+dom+".evil.example.net/", 400) // looks similar
	mk("http", "https://not"+dom+"/", 400)               // suffix of the string, not of the name
	mk("tcp", "8.8.8.8:53", 400)                         // addresses cannot be verified
	mk("http", "http://127.0.0.1/", 400)

	// On the customer's own agents, none of this applies.
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": "own", "kind": "http", "target": "https://unverified.example.org", "interval_seconds": 60}, 201, nil)

	// A domain that hosted checks use cannot be removed; one that none use can.
	e.call("DELETE", "/api/v1/hosted/domains/"+dom, e.token, nil, 409, nil)
	other := fmt.Sprintf("spare%d.example.net", uniqN())
	e.call("POST", "/api/v1/hosted/domains", e.token, map[string]any{"domain": other}, 201, nil)
	e.call("DELETE", "/api/v1/hosted/domains/"+other, e.token, nil, 200, nil)
	e.call("DELETE", "/api/v1/hosted/domains/"+other, e.token, nil, 404, nil)

	// An operator that does not want verification (a self-hosted install) can switch it off.
	e.s.HostedVerify = false
	mk("http", "https://anything.example.org/", 201)
}

func TestAnOrganizationCanHaveAtMost20Domains(t *testing.T) {
	e := newEnv(t)
	e.withDomainRules(nil)
	base := uniqN()
	for i := 0; i < 20; i++ {
		e.call("POST", "/api/v1/hosted/domains", e.token, map[string]any{"domain": fmt.Sprintf("d%d-%d.example.com", i, base)}, 201, nil)
	}
	e.call("POST", "/api/v1/hosted/domains", e.token, map[string]any{"domain": fmt.Sprintf("d20-%d.example.com", base)}, 409, nil)
	e.call("POST", "/api/v1/hosted/domains", e.token, map[string]any{"domain": fmt.Sprintf("d0-%d.example.com", base)}, 200, nil) // already there
}

func TestHostedCheckProblemExplainsUnverifiedTargets(t *testing.T) {
	on := map[string]bool{"eu-west": true}
	sel := map[string]string{"hosted_location": "eu-west"}
	got := hostedCheckProblem("tcp", "8.8.8.8:53", nil, 60, sel, on, map[string]bool{"example.com": true}, true)
	if !strings.Contains(got, "IP addresses") {
		t.Fatalf("%q", got)
	}
	got = hostedCheckProblem("http", "https://other.example.org/", nil, 60, sel, on, map[string]bool{"example.com": true}, true)
	if !strings.Contains(got, "verify that you control other.example.org") {
		t.Fatalf("%q", got)
	}
	if got := hostedCheckProblem("http", "https://www.example.com/", nil, 60, sel, on, map[string]bool{"example.com": true}, true); got != "" {
		t.Fatalf("%q", got)
	}
}

func TestADomainCannotBeRemovedWhileASubdomainCheckUsesIt(t *testing.T) {
	e := newEnv(t)
	dom := fmt.Sprintf("under%d.example.com", uniqN())
	dns := map[string][]string{}
	e.withDomainRules(dns)
	e.call("PUT", "/api/v1/hosted/locations/eu-west", e.token, map[string]any{"enabled": true}, 200, nil)
	var d domainResp
	e.call("POST", "/api/v1/hosted/domains", e.token, map[string]any{"domain": dom}, 201, &d)
	dns[d.RecordName] = []string{d.RecordValue}
	e.call("POST", "/api/v1/hosted/domains/"+dom+"/verify", e.token, nil, 200, nil)
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": "sub", "kind": "http", "target": "https://www." + dom + "/", "interval_seconds": 60,
		"agent_selector": map[string]string{"hosted": "true"}}, 201, nil)
	e.call("DELETE", "/api/v1/hosted/domains/"+dom, e.token, nil, 409, nil)
}

// The operator can raise (or lower) every cap; the message and the number the UI is told follow it.
func TestTheOperatorCanSetTheHostedLimits(t *testing.T) {
	e := newEnv(t)
	e.withDomainRules(nil)
	e.s.HostedLimits = hosted.Limits{Locations: 1, Checks: 2, Domains: 1}

	e.call("PUT", "/api/v1/hosted/locations/eu-west", e.token, map[string]any{"enabled": true}, 200, nil)
	var cf conflictResp
	e.call("PUT", "/api/v1/hosted/locations/us-east", e.token, map[string]any{"enabled": true}, 409, &cf)
	if !strings.Contains(cf.Error, "at most 1 hosted locations") {
		t.Fatalf("%q", cf.Error)
	}
	var l hostedList
	e.call("GET", "/api/v1/hosted/locations", e.token, nil, 200, &l)
	if l.MaxEnabled != 1 {
		t.Fatalf("max_enabled %d", l.MaxEnabled)
	}

	mk := func(n string, want int) conflictResp {
		var c conflictResp
		e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq(n), "kind": "http", "target": "https://example.com",
			"interval_seconds": 60, "agent_selector": map[string]string{"hosted_location": "eu-west"}}, want, &c)
		return c
	}
	e.call("POST", "/api/v1/hosted/domains", e.token, map[string]any{"domain": "example.com"}, 201, nil)
	e.call("POST", "/api/v1/hosted/domains", e.token, map[string]any{"domain": "example.org"}, 409, &cf)
	if !strings.Contains(cf.Error, "at most 1 domains") {
		t.Fatalf("%q", cf.Error)
	}
	var d struct{ Max int }
	e.call("GET", "/api/v1/hosted/domains", e.token, nil, 200, &d)
	if d.Max != 1 {
		t.Fatalf("domains max %d", d.Max)
	}
	e.s.HostedVerify = false
	mk("a", 201)
	mk("b", 201)
	if c := mk("c", 409); !strings.Contains(c.Error, "at most 2 checks") {
		t.Fatalf("%q", c.Error)
	}

	// A raised cap lets a sixth location in.
	e2 := newEnv(t)
	var parts []string
	for i := 1; i <= 8; i++ {
		s := fmt.Sprintf("loc-%d", i)
		parts = append(parts, s+"|"+s+"|"+hosted.HashToken("t-"+s))
	}
	cat, err := hosted.Parse(strings.Join(parts, ";"))
	if err != nil {
		t.Fatal(err)
	}
	e2.s.Hosted = cat
	e2.s.HostedLimits = hosted.Limits{Locations: 8}
	for i := 1; i <= 8; i++ {
		e2.call("PUT", fmt.Sprintf("/api/v1/hosted/locations/loc-%d", i), e2.token, map[string]any{"enabled": true}, 200, nil)
	}
}

// With a locations file, adding a location needs no restart: the next request after the file changes sees it.
func TestLocationsFollowTheFileWithoutARestart(t *testing.T) {
	e := newEnv(t)
	path := filepath.Join(t.TempDir(), "locations")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		// Make the change visible even on a coarse file clock.
		_ = os.Chtimes(path, time.Now(), time.Now().Add(time.Duration(len(s))*time.Second))
	}
	write("# our locations\neu-west|Frankfurt|" + hosted.HashToken(tokWest) + "\n")
	src, err := hosted.NewSource(path)
	if err != nil {
		t.Fatal(err)
	}
	src.Every = time.Nanosecond
	var reported []error
	src.OnError = func(err error) { reported = append(reported, err) }
	e.s.HostedSource = src

	e.call("PUT", "/api/v1/hosted/locations/us-east", e.token, map[string]any{"enabled": true}, 404, nil)
	e.call("GET", "/hosted/v1/tenants", tokEast, nil, 401, nil)

	write("# our locations\neu-west|Frankfurt|" + hosted.HashToken(tokWest) + "\nus-east|Virginia|" + hosted.HashToken(tokEast) + "\n")
	e.call("PUT", "/api/v1/hosted/locations/us-east", e.token, map[string]any{"enabled": true}, 200, nil)
	e.call("GET", "/hosted/v1/tenants", tokEast, nil, 200, nil)

	// A broken edit changes nothing, is reported once, and a later good edit applies.
	write("us-east|Virginia|not-a-hash\n")
	e.call("GET", "/hosted/v1/tenants", tokEast, nil, 200, nil)
	e.call("GET", "/hosted/v1/tenants", tokEast, nil, 200, nil)
	if len(reported) != 1 {
		t.Fatalf("reported %d times: %v", len(reported), reported)
	}
	write("eu-west|Frankfurt|" + hosted.HashToken(tokWest) + "\n")
	e.call("GET", "/hosted/v1/tenants", tokEast, nil, 401, nil) // the removed location's token stops working
	e.call("GET", "/hosted/v1/tenants", tokWest, nil, 200, nil)
}

func TestHostedLocationResults(t *testing.T) {
	e := newEnv(t)
	e.withHosted()
	for _, slug := range []string{"eu-west", "us-east"} {
		e.call("PUT", "/api/v1/hosted/locations/"+slug, e.token, map[string]any{"enabled": true}, 200, nil)
	}
	west := e.enrolHosted("eu-west", tokWest, e.org)
	e.enrolHosted("us-east", tokEast, e.org)
	var c struct{ ID string }
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": "regional", "kind": "http", "target": "https://example.com", "agent_selector": map[string]string{"hosted": "true"}}, 201, &c)
	ctx := context.Background()
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		if err := checks.Reconcile(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO check_result(org_id,check_id,agent_id,ts,received_at,ok,latency_ms,replayed) VALUES
 ($1,$2,$3,now()-interval '2 minutes',now(),true,42,false),
 ($1,$2,$3,now()-interval '1 minute',now(),false,99,true)`, e.org, c.ID, west)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var h checks.History
	e.call("GET", "/api/v1/checks/"+c.ID+"/history", e.token, nil, 200, &h)
	l := h.Locations
	if len(l) != 2 || l[0].Name != "Frankfurt" || l[0].OK == nil || !*l[0].OK || l[0].LatencyMS == nil || *l[0].LatencyMS != 42 || l[1].Name != "Virginia" || l[1].OK != nil {
		t.Fatalf("locations: %+v", l)
	}
}
