package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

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
		got := hostedCheckProblem(c.kind, c.target, c.cfg, c.interval, c.sel, c.enabled)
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
