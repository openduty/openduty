package agentsrv_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/agent"
	"github.com/openduty/openduty/internal/api"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/hosted"
	"github.com/openduty/openduty/internal/tenancy"
)

// hostedLoc is the location slug of the running test. The database outlives a run, and a location serves every
// organization that ever enabled it, so each run uses a location of its own.
var hostedLoc string

func (e *env) addHostedCheck(name, target string) string {
	var id string
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO check_def (org_id, service_id, name, kind, target, interval_seconds, timeout_seconds, agent_selector_json, confirm_quorum)
		    VALUES ($1::uuid,$2::uuid,$3,'http',$4,60,10,jsonb_build_object('hosted_location', $5::text),1) RETURNING id::text`, e.org, e.svc, name, target, hostedLoc).Scan(&id); err != nil {
			return err
		}
		return checks.Reconcile(ctx, tx)
	})
	return id
}

func (e *env) enableHosted(on bool) {
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		if on {
			_, err := tx.Exec(ctx, `INSERT INTO hosted_enable (org_id, location) VALUES ($1::uuid,$2) ON CONFLICT DO NOTHING`, e.org, hostedLoc)
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM hosted_enable WHERE location = $1`, hostedLoc); err != nil {
			return err
		}
		// The agents are deliberately left active here: the location must stop serving because core stops listing
		// the organization, not because its identity happened to die.
		return checks.Reconcile(ctx, tx)
	})
}

// oq counts rows as the table owner, who is not held to one organization: the way to check that something is
// NOT in another organization's rows, which a tenant's own view would hide whatever was there.
func (e *env) oq(sql string, args ...any) (n int) {
	e.t.Helper()
	if err := e.owner.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return
}

// One operator process serves several organizations, each through an agent of its own, and every probe is
// public-only: pointed at a private address they all fail, and say why.
func TestAHostedLocationServesEachOrganizationSeparately(t *testing.T) {
	a, b, c := setup(t), setup(t), setup(t)
	const token = "hosted-operator-token"
	hostedLoc = fmt.Sprintf("hl-%d", time.Now().UnixNano()%1e12)
	cat, err := hosted.Parse(hostedLoc + "|Frankfurt|" + hosted.HashToken(token))
	if err != nil {
		t.Fatal(err)
	}
	srv := &api.Server{Store: a.store, Engine: a.engine, Signer: ackurl.Signer{Secret: []byte("s")}, BaseURL: "https://od.test", Hosted: cat}
	core := httptest.NewServer(srv.Handler())
	defer core.Close()

	// A target on this machine: exactly what a hosted agent must refuse to touch.
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a hosted agent reached an internal address (%s)", r.URL)
	}))
	defer internal.Close()

	a.enableHosted(true)
	b.enableHosted(true)
	ca := a.addHostedCheck("site-a", internal.URL)
	cb := b.addHostedCheck("site-b", internal.URL)
	cc := c.addHostedCheck("site-c", internal.URL) // organization C never turned the location on

	dir := t.TempDir()
	h := &agent.Hosted{API: core.URL, Token: token, Location: hostedLoc, Conn: a.conn(), Dir: dir, Version: "test",
		SyncEvery: 200 * time.Millisecond, IntervalOverride: 100 * time.Millisecond, FlushEvery: 100 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = h.Run(ctx) }()
	defer func() { cancel(); <-done }()

	results := func(e *env, id string) int {
		return e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid`, id)
	}
	eventually(t, 20*time.Second, "results for both organizations", func() bool { return results(a, ca) >= 3 && results(b, cb) >= 3 })

	if got := results(c, cc); got != 0 {
		t.Fatalf("an organization that never enabled the location got %d results", got)
	}
	served := h.Serving()
	sort.Strings(served)
	want := []string{a.org, b.org}
	sort.Strings(want)
	if strings.Join(served, ",") != strings.Join(want, ",") {
		t.Fatalf("serving %v, want %v", served, want)
	}

	// Every result: a failure, for the right reason, written by that organization's own hosted agent.
	for _, x := range []struct {
		e  *env
		id string
	}{{a, ca}, {b, cb}} {
		if n := x.e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid AND ok`, x.id); n != 0 {
			t.Fatalf("%d probes of an internal address succeeded", n)
		}
		if n := x.e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid AND error NOT LIKE '%not a public%'`, x.id); n != 0 {
			t.Fatalf("%d failures for another reason", n)
		}
		if n := x.e.oq(`SELECT count(*) FROM check_result r JOIN agent g ON g.id = r.agent_id AND g.org_id = r.org_id
		               WHERE r.check_id = $1::uuid AND r.org_id = $2::uuid AND g.labels->>'hosted_location' = $3 AND g.state = 'active'`, x.id, x.e.org, hostedLoc); n == 0 {
			t.Fatal("results were not written by this organization's hosted agent")
		}
		if n := x.e.oq(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid AND org_id <> $2::uuid`, x.id, x.e.org); n != 0 {
			t.Fatalf("%d results filed under another organization", n)
		}
	}
	if n := a.q(`SELECT count(*) FROM agent WHERE org_id = $1::uuid AND labels ? 'hosted_location'`, a.org); n != 1 {
		t.Fatalf("%d hosted agents for one organization", n)
	}
	// One state directory per organization, and none for the one that is not served.
	for _, o := range []string{a.org, b.org} {
		if _, err := os.Stat(filepath.Join(dir, o, "agent.json")); err != nil {
			t.Fatalf("no state for %s: %v", o, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, c.org)); err == nil {
		t.Fatal("state exists for an organization that was never served")
	}

	// B turns the location off: its agent stops and its state is deleted; A carries on.
	b.enableHosted(false)
	before := results(a, ca)
	eventually(t, 20*time.Second, "B to stop being served", func() bool {
		for _, o := range h.Serving() {
			if o == b.org {
				return false
			}
		}
		_, err := os.Stat(filepath.Join(dir, b.org))
		return err != nil
	})
	eventually(t, 20*time.Second, "A to keep producing results", func() bool { return results(a, ca) > before+2 })
	frozen := results(b, cb)
	time.Sleep(600 * time.Millisecond)
	if results(b, cb) != frozen {
		t.Fatal("results kept arriving for an organization that turned the location off")
	}

	// B turns it back on: it is served again, through a fresh identity, and the old one is revoked.
	b.enableHosted(true)
	eventually(t, 20*time.Second, "B to be served again", func() bool { return results(b, cb) > frozen+2 })
	if n := b.q(`SELECT count(*) FROM agent WHERE org_id = $1::uuid AND labels ? 'hosted_location' AND state = 'active'`, b.org); n != 1 {
		t.Fatalf("%d active hosted agents for B", n)
	}

	// Restarting the location keeps every identity: it does not enrol again.
	agentsBefore := a.q(`SELECT count(*) FROM agent WHERE org_id = $1::uuid AND labels ? 'hosted_location'`, a.org)
	cancel()
	<-done
	h2 := &agent.Hosted{API: core.URL, Token: token, Location: hostedLoc, Conn: a.conn(), Dir: dir, Version: "test",
		SyncEvery: 200 * time.Millisecond, IntervalOverride: 100 * time.Millisecond, FlushEvery: 100 * time.Millisecond}
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	go func() { defer close(done2); _ = h2.Run(ctx2) }()
	defer func() { cancel2(); <-done2 }()
	resumed := results(a, ca)
	eventually(t, 20*time.Second, "A to carry on after a restart", func() bool { return results(a, ca) > resumed+2 })
	if n := a.q(`SELECT count(*) FROM agent WHERE org_id = $1::uuid AND labels ? 'hosted_location'`, a.org); n != agentsBefore {
		t.Fatalf("a restart enrolled again: %d agents, was %d", n, agentsBefore)
	}
}
