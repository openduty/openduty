package agentsrv_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/libp2p/go-libp2p"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/agent"
	"github.com/openduty/openduty/internal/agentpb"
	"github.com/openduty/openduty/internal/agentsrv"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/db"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/investigate"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type env struct {
	t      *testing.T
	store  *tenancy.Store
	owner  *pgx.Conn
	org    string
	svc    string
	addr   string
	engine *incident.Engine
}

func setup(t *testing.T) *env {
	t.Helper()
	ou, au := os.Getenv("OPENDUTY_TEST_OWNER_URL"), os.Getenv("OPENDUTY_TEST_APP_URL")
	if ou == "" || au == "" {
		t.Skip("integration env not set")
	}
	ctx := context.Background()
	oc, err := pgx.Connect(ctx, ou)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { oc.Close(ctx) })
	if _, err := db.Migrate(ctx, oc); err != nil {
		t.Fatal(err)
	}
	oc.Exec(ctx, `SELECT ensure_check_result_partitions((now() AT TIME ZONE 'UTC')::date - 1, 4)`)
	pool, err := pgxpool.New(ctx, au)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := tenancy.NewStore(pool)
	slug := fmt.Sprintf("e2e-%d", time.Now().UnixNano())
	org, _ := st.CreateOrg(ctx, "E2E", slug)
	user, err := st.Register(ctx, org, slug+"@x.test", "U", "correct-horse-1")
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, store: st, owner: oc, org: org, engine: &incident.Engine{}}
	if err := st.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		var pol string
		if err := tx.QueryRow(ctx, `INSERT INTO escalation_policy (org_id, name) VALUES ($1::uuid,'p') RETURNING id::text`, org).Scan(&pol); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO escalation_step (org_id, policy_id, step_index, target_kind, target_id) VALUES ($1::uuid,$2::uuid,0,'user',$3::uuid)`, org, pol, user); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO service (org_id, name, slug, escalation_policy_id) VALUES ($1::uuid,'web','web',$2::uuid) RETURNING id::text`, org, pol).Scan(&e.svc)
	}); err != nil {
		t.Fatal(err)
	}
	e.serve()
	return e
}

func (e *env) claimPool() *pgxpool.Pool {
	e.t.Helper()
	cu := os.Getenv("OPENDUTY_TEST_CLAIM_URL")
	if cu == "" {
		e.t.Skip("claim url not set")
	}
	p, err := pgxpool.New(context.Background(), cu)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(p.Close)
	return p
}

func (e *env) serve() {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		e.t.Fatal(err)
	}
	gs := grpc.NewServer()
	agentpb.RegisterAgentServer(gs, &agentsrv.Server{Store: e.store, Raiser: e.engine.Raiser(), PollEvery: 200 * time.Millisecond})
	go gs.Serve(lis)
	e.t.Cleanup(gs.Stop)
	e.addr = lis.Addr().String()
}

func (e *env) conn() *grpc.ClientConn {
	c, err := grpc.NewClient(e.addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { c.Close() })
	return c
}

func (e *env) enrolmentToken(labels string) string {
	tok := agentsrv.NewEnrolmentToken()
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO agent_enrolment (org_id, token_hash, labels, expires_at) VALUES ($1::uuid,$2,$3::jsonb, now() + interval '1 hour')`,
			e.org, agentsrv.HashEnrolmentToken(tok), labels)
		return err
	})
	return tok
}

func (e *env) tx(fn func(ctx context.Context, tx tenancy.TenantTx) error) {
	e.t.Helper()
	ctx := context.Background()
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error { return fn(ctx, tx) }); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) addCheck(name, kind, target, cfg string, cq int) string {
	var id string
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO check_def (org_id, service_id, name, kind, target, interval_seconds, timeout_seconds, config_json, confirm_quorum)
		    VALUES ($1::uuid,$2::uuid,$3,$4,$5,60,10,$6::jsonb,$7) RETURNING id::text`, e.org, e.svc, name, kind, target, cfg, cq).Scan(&id); err != nil {
			return err
		}
		return checks.Reconcile(ctx, tx)
	})
	return id
}

type running struct {
	ag     *agent.Agent
	cancel context.CancelFunc
	done   chan error
	state  *agent.State
	buf    *agent.Buffer
}

// startAgent enrols (if needed) and runs an agent with fast test intervals.
func (e *env) startAgent(dir, labels string, now func() time.Time, prefill func(*agent.Buffer)) *running {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	st, err := agent.LoadState(dir)
	if err != nil {
		e.t.Fatal(err)
	}
	conn := e.conn()
	if st.Session == "" {
		if err := agent.Enroll(ctx, conn, st, e.enrolmentToken(labels), "t", "test"); err != nil {
			e.t.Fatal(err)
		}
	}
	buf, _ := agent.OpenBuffer(dir, 20000)
	if prefill != nil {
		prefill(buf)
	}
	ag := &agent.Agent{Conn: conn, State: st, Buffer: buf, Now: now, FlushEvery: 100 * time.Millisecond, IntervalOverride: 150 * time.Millisecond, Version: "test"}
	r := &running{ag: ag, cancel: cancel, done: make(chan error, 1), state: st, buf: buf}
	go func() { r.done <- ag.Run(ctx) }()
	e.t.Cleanup(cancel)
	return r
}

func eventually(t *testing.T, d time.Duration, what string, f func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if f() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (e *env) q(sql string, args ...any) (n int) {
	e.t.Helper()
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error { return tx.QueryRow(ctx, sql, args...).Scan(&n) })
	return
}

func (e *env) openIncidents() int {
	return e.q(`SELECT count(*) FROM incident WHERE state IN ('triggered','acknowledged')`)
}

// ---- tests ----

func TestEnrolThenChecksRunAndOutageBecomesIncidentThenRecovers(t *testing.T) {
	e := setup(t)
	var healthy atomic.Bool
	healthy.Store(true)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(503)
		}
	}))
	defer target.Close()
	c := e.addCheck("site", "http", target.URL, `{}`, 1)

	r := e.startAgent(t.TempDir(), `{"region":"eu"}`, nil, nil)
	eventually(t, 10*time.Second, "healthy results", func() bool {
		return e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid AND ok AND NOT replayed`, c) >= 2
	})
	if e.openIncidents() != 0 {
		t.Fatal("incident while healthy")
	}
	// The agent's labels come from the enrolment, and it was assigned the check without being told.
	if e.q(`SELECT count(*) FROM agent WHERE labels @> '{"region":"eu"}'`) != 1 {
		t.Fatal("labels not from enrolment")
	}

	healthy.Store(false)
	eventually(t, 10*time.Second, "outage incident", func() bool { return e.openIncidents() == 1 })
	if e.q(`SELECT count(*) FROM check_def WHERE id = $1::uuid AND state = 'down'`, c) != 1 {
		t.Fatal("check not down")
	}

	healthy.Store(true)
	eventually(t, 10*time.Second, "recovery resolves the incident", func() bool { return e.openIncidents() == 0 })
	if r.ag.Revoked() {
		t.Fatal("unexpectedly revoked")
	}
}

func TestEnrolmentTokenCannotBeReusedAndBadTokensAreRejected(t *testing.T) {
	e := setup(t)
	conn := e.conn()
	tok := e.enrolmentToken(`{}`)
	cl := agentpb.NewAgentClient(conn)
	if _, err := cl.Enroll(context.Background(), &agentpb.EnrollRequest{EnrolmentToken: tok, Name: "a"}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{tok, "odenr_nope", "garbage", ""} {
		_, err := cl.Enroll(context.Background(), &agentpb.EnrollRequest{EnrolmentToken: bad})
		if status.Code(err) != codes.Unauthenticated {
			t.Errorf("token %q: %v", bad, err)
		}
	}
	// Labels the agent claims for itself are ignored.
	tok2 := e.enrolmentToken(`{"region":"eu"}`)
	if _, err := cl.Enroll(context.Background(), &agentpb.EnrollRequest{EnrolmentToken: tok2, Name: "x", Labels: map[string]string{"region": "us", "admin": "1"}}); err != nil {
		t.Fatal(err)
	}
	if e.q(`SELECT count(*) FROM agent WHERE labels ? 'admin' OR labels @> '{"region":"us"}'`) != 0 {
		t.Fatal("agent set its own labels")
	}
	// A stream without a valid session is refused.
	s, err := cl.Connect(context.Background())
	if err == nil {
		_, err = s.Recv()
	}
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("anonymous stream: %v", err)
	}
}

func TestRevocationStopsAnOpenStreamAndBlocksReconnect(t *testing.T) {
	e := setup(t)
	e.addCheck("c", "tcp", "127.0.0.1:1", `{}`, 1)
	r := e.startAgent(t.TempDir(), `{}`, nil, nil)
	eventually(t, 10*time.Second, "agent streaming results", func() bool { return e.q(`SELECT count(*) FROM check_result`) >= 1 })
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE agent SET state = 'revoked'`)
		return err
	})
	select {
	case err := <-r.done:
		if err == nil || !strings.Contains(err.Error(), "revoked") {
			t.Fatalf("agent exit: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("open stream was not terminated after revocation")
	}
	// The old session no longer authenticates.
	_, tok, _, _ := r.state.Snapshot()
	s, err := agentpb.NewAgentClient(e.conn()).Connect(metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer "+tok))
	if err == nil {
		_, err = s.Recv()
	}
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("revoked session reconnected: %v", err)
	}
}

// The CI test required by the design: a skewed agent clock plus a stale failure
// buffer must never produce a live page.
func TestSkewedAgentClockWithStaleFailureBufferDoesNotPageButFreshFailureDoes(t *testing.T) {
	e := setup(t)
	c := e.addCheck("c", "tcp", "127.0.0.1:1", `{}`, 1) // port 1: always refused, a real failure
	skew := 90 * time.Minute
	agentNow := func() time.Time { return time.Now().Add(skew) } // agent clock 90 min ahead
	// 30 minutes of old failures buffered (in agent-clock time), NOT marked offline/replayed.
	dir := t.TempDir()
	// Pre-seed the buffer with correct check ids: we need the check id before enrolment/assignment.
	seed := func(b *agent.Buffer) {
		for i := 0; i < 8; i++ {
			ts := agentNow().Add(-30*time.Minute + time.Duration(i)*time.Minute).UnixMilli()
			if err := b.Add(agent.Entry{CheckID: c, TSMillis: ts, OK: false, LatencyMS: 5, Error: "connection refused", Offline: false}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// A normally-running agent would also run the (failing) check live; to isolate the buffer we
	// point the check at a healthy target first, so only the stale buffer is "failing".
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ok.Close()
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE check_def SET kind = 'http', target = $2 WHERE id = $1::uuid`, c, ok.URL)
		return err
	})
	e.startAgent(dir, `{}`, agentNow, seed)

	// The stale results arrive (stored as history)...
	eventually(t, 15*time.Second, "stale buffer ingested", func() bool {
		return e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid AND replayed AND NOT ok`, c) >= 8
	})
	// ...and none of them is live: no page, and the live state is healthy.
	if n := e.openIncidents(); n != 0 {
		t.Fatalf("stale buffer paged: %d incidents", n)
	}
	if n := e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid AND NOT replayed AND NOT ok`, c); n != 0 {
		t.Fatalf("stale failures stored as live: %d", n)
	}
	// Their stored timestamps were corrected to server time (about 30 minutes ago, not 90 minutes in the future).
	if e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid AND replayed AND ts < now() - interval '20 minutes' AND ts > now() - interval '40 minutes'`, c) < 8 {
		t.Fatal("skew was not corrected on stored timestamps")
	}
	// A genuinely fresh failure from the same skewed agent does page.
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE check_def SET kind = 'tcp', target = '127.0.0.1:1', version = version + 1 WHERE id = $1::uuid`, c)
		return err
	})
	eventually(t, 15*time.Second, "fresh failure pages", func() bool { return e.openIncidents() == 1 })
}

func TestBufferOverflowDropsOldestAndReportsAnExplicitGap(t *testing.T) {
	e := setup(t)
	dir := t.TempDir()
	buf, _ := agent.OpenBuffer(dir, 5)
	for i := 0; i < 12; i++ {
		if err := buf.Add(agent.Entry{CheckID: "00000000-0000-0000-0000-000000000001", TSMillis: time.Now().Add(-time.Hour).UnixMilli() + int64(i), OK: true, Offline: true}); err != nil {
			t.Fatal(err)
		}
	}
	if buf.Len() != 5 {
		t.Fatalf("buffer holds %d, want 5", buf.Len())
	}
	// Reopening from disk keeps the bound and the gap.
	buf2, _ := agent.OpenBuffer(dir, 5)
	if buf2.Len() != 5 {
		t.Fatalf("after reload: %d", buf2.Len())
	}
	_, gap := buf2.Peek(10)
	if gap == nil || gap.Dropped != 7 {
		t.Fatalf("gap %+v", gap)
	}
	e.addCheck("c", "tcp", "127.0.0.1:1", `{}`, 1)
	e.startAgent(dir, `{}`, nil, nil)
	eventually(t, 10*time.Second, "gap reported", func() bool { return e.q(`SELECT coalesce(sum(dropped),0) FROM check_gap`) == 7 })
}

func TestStaleAgentRaisesItsOwnIncidentAndItsChecksAreNotCountedAsFailures(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	c := e.addCheck("c", "tcp", "127.0.0.1:1", `{}`, 1)
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		var pol string
		tx.QueryRow(ctx, `SELECT escalation_policy_id::text FROM service WHERE id = $1::uuid`, e.svc).Scan(&pol)
		var fb string
		if err := tx.QueryRow(ctx, `INSERT INTO service (org_id, name, slug, escalation_policy_id) VALUES ($1::uuid,'fb','fb',$2::uuid) RETURNING id::text`, e.org, pol).Scan(&fb); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE org SET fallback_service_id = $2::uuid WHERE id = $1::uuid`, e.org, fb)
		return err
	})
	// An agent enrolled long ago that never reported again.
	conn := e.conn()
	tok := e.enrolmentToken(`{}`)
	if _, err := agentpb.NewAgentClient(conn).Enroll(ctx, &agentpb.EnrollRequest{EnrolmentToken: tok, Name: "ghost"}); err != nil {
		t.Fatal(err)
	}
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		if err := checks.Reconcile(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent SET last_seen_at = now() - interval '30 minutes'`)
		return err
	})
	// Run the liveness job's handler body once.
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		return runLiveness(ctx, tx, e.engine)
	})
	if n := e.q(`SELECT count(*) FROM incident WHERE title LIKE 'Agent ghost%' AND state = 'triggered'`); n != 1 {
		t.Fatalf("stale agent incident: %d", n)
	}
	// Its (absent) results are not failures: evaluating the check raises nothing.
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		_, err := checks.Evaluate(ctx, tx, e.engine.Raiser(), c)
		return err
	})
	if n := e.q(`SELECT count(*) FROM incident WHERE title LIKE '%is down%'`); n != 0 {
		t.Fatalf("a silent agent was counted as a failing vantage point: %d", n)
	}
}

func TestAgentSpreadEvidenceShowsWhichVantagePointsFail(t *testing.T) {
	e := setup(t)
	e.engine.Enrich = investigate.NewEnricher([]investigate.Investigator{investigate.AgentSpread{}})
	ctx := context.Background()
	c := e.addCheck("spread", "tcp", "127.0.0.1:1", `{}`, 2)
	// Two agents enrol; one fails, one passes, then the check is confirmed down by both failing is
	// not needed: we use a partial incident, which is exactly the case spread explains.
	conn := e.conn()
	var ag [2]string
	for i := range ag {
		resp, err := agentpb.NewAgentClient(conn).Enroll(ctx, &agentpb.EnrollRequest{EnrolmentToken: e.enrolmentToken(`{}`), Name: fmt.Sprintf("vp-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		ag[i] = resp.AgentId
	}
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		for i, a := range ag {
			if _, err := tx.Exec(ctx, `INSERT INTO check_agent_state (org_id, check_id, agent_id, ok, last_result_at) VALUES ($1::uuid,$2::uuid,$3::uuid,$4,now())`, e.org, c, a, i == 1); err != nil {
				return err
			}
			if i == 0 {
				if _, err := tx.Exec(ctx, `INSERT INTO check_result (org_id, check_id, agent_id, ts, received_at, ok, error) VALUES ($1::uuid,$2::uuid,$3::uuid,now(),now(),false,'connection refused')`, e.org, c, a); err != nil {
					return err
				}
			}
		}
		_, err := checks.Evaluate(ctx, tx, e.engine.Raiser(), c)
		return err
	})
	var body string
	eventually(t, 10*time.Second, "evidence written", func() bool {
		return func() bool {
			var n int
			e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
				return tx.QueryRow(ctx, `SELECT count(*) FROM incident`).Scan(&n)
			})
			return n == 1
		}()
	})
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE timer SET due_at = now() - interval '1s' WHERE kind = 'enrich'`)
		return err
	})
	// Run the enrichment timer inline.
	h := e.engine.Handlers()
	tw := &timerq.Worker{ID: "t", Store: e.store, ClaimPool: e.claimPool(), Handlers: h}
	for i := 0; i < 10; i++ {
		if n, _ := tw.RunOnce(ctx); n == 0 {
			break
		}
	}
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT coalesce(body_json::text,'') FROM evidence WHERE investigator = 'agent_spread' LIMIT 1`).Scan(&body)
	})
	if !strings.Contains(body, "failing from vp-0") || !strings.Contains(body, "passing from vp-1") || !strings.Contains(body, "connection refused") {
		t.Fatalf("spread evidence: %s", body)
	}
}

func TestUpgradedAgentPicksUpChecksOfNewKindsWhenItReconnects(t *testing.T) {
	e := setup(t)
	// A fake Redis that answers PING.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); buf := make([]byte, 64); c.Read(buf); fmt.Fprint(c, "+PONG\r\n") }()
		}
	}()

	dir := t.TempDir()
	r := e.startAgent(dir, `{}`, nil, nil)
	r.cancel()
	<-r.done
	// Pretend this agent registered before it was upgraded: core last saw minor 1.
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE agent SET protocol_minor = 1`)
		return err
	})
	c := e.addCheck("cache", "redis", l.Addr().String(), `{}`, 1)
	if n := e.q(`SELECT count(*) FROM agent_assignment WHERE check_id = $1::uuid`, c); n != 0 {
		t.Fatalf("a minor-1 agent must not be assigned a redis check, has %d", n)
	}
	// The upgraded binary (it speaks the current minor) reconnects with the same identity.
	e.startAgent(dir, `{}`, nil, nil)
	eventually(t, 10*time.Second, "the reconnected agent is assigned and runs the new kind", func() bool {
		return e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid AND ok AND NOT replayed`, c) >= 1
	})
	if got := e.q(`SELECT protocol_minor FROM agent LIMIT 1`); got != agentsrv.CurrentMinor {
		t.Fatalf("core should now record minor %d, has %d", agentsrv.CurrentMinor, got)
	}
}

func TestHostDiskCheckRunsOnARealAgentAndBreachBecomesAnIncident(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("disk checks need Linux or macOS")
	}
	e := setup(t)
	// The harness's agent is enrolled with an empty selector match; label it so the
	// check can name it, like a real host check does.
	r := e.startAgent(t.TempDir(), `{"host":"box1"}`, nil, nil)
	_ = r
	cfgOK := `{"max_percent": 100}`
	okCheck := e.addHostCheck("disk fine", "disk:"+t.TempDir(), cfgOK, `{"host":"box1"}`)
	badCheck := e.addHostCheck("disk tiny limit", "disk:"+t.TempDir(), `{"max_percent": 1}`, `{"host":"box1"}`)

	eventually(t, 15*time.Second, "the in-limit check reports OK with a reading", func() bool {
		return e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid AND ok AND NOT replayed AND detail_json ? 'percent'`, okCheck) >= 1
	})
	eventually(t, 15*time.Second, "the over-limit check is down and has opened an incident", func() bool {
		return e.q(`SELECT count(*) FROM check_def WHERE id = $1::uuid AND state = 'down'`, badCheck) == 1 && e.openIncidents() == 1
	})
	if e.q(`SELECT count(*) FROM check_def WHERE id = $1::uuid AND state = 'down'`, okCheck) != 0 {
		t.Fatal("the in-limit check must stay healthy")
	}
	var msg string
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT error FROM check_result WHERE check_id = $1::uuid AND NOT ok ORDER BY ts DESC LIMIT 1`, badCheck).Scan(&msg)
	})
	if !strings.Contains(msg, "above the 1% limit") {
		t.Fatalf("the failure should say what was measured: %q", msg)
	}
}

func (e *env) addHostCheck(name, target, cfg, selector string) string {
	var id string
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO check_def (org_id, service_id, name, kind, target, interval_seconds, timeout_seconds, config_json, agent_selector_json, confirm_quorum)
		    VALUES ($1::uuid,$2::uuid,$3,'host',$4,60,10,$5::jsonb,$6::jsonb,1) RETURNING id::text`, e.org, e.svc, name, target, cfg, selector).Scan(&id); err != nil {
			return err
		}
		return checks.Reconcile(ctx, tx)
	})
	return id
}

// A real agent runs the libp2p kind: it dials a real peer and reports its identify result, and
// a peer that goes away makes the same check fail.
func TestAgentRunsLibP2PPeerChecks(t *testing.T) {
	e := setup(t)
	peer, err := libp2p.New(libp2p.ListenAddrStrings("/ip4/127.0.0.1/tcp/0"), libp2p.DisableRelay())
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	var target string
	for _, a := range peer.Addrs() {
		if strings.HasPrefix(a.String(), "/ip4/127.0.0.1/tcp/") {
			target = a.String() + "/p2p/" + peer.ID().String()
		}
	}
	if target == "" {
		t.Fatal("no address")
	}
	e.startAgent(t.TempDir(), `{}`, nil, nil)
	c := e.addCheck("peer", "libp2p", target, `{}`, 1)
	eventually(t, 15*time.Second, "the agent reports the peer reachable", func() bool {
		return e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid AND ok AND NOT replayed`, c) >= 1
	})
	peer.Close()
	eventually(t, 30*time.Second, "the agent reports the peer gone", func() bool {
		return e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid AND NOT ok`, c) >= 1
	})
}

// A journey whose login succeeds and whose second step then fails, from two locations: each location reports
// one result naming the failed step, the quorum confirms the outage and opens one incident, recovery resolves
// it, and the token the login handed out never reaches stored results or the incident.
func TestJourneyLoginThenFailingStepGoesThroughQuorumPagingAndRecovery(t *testing.T) {
	e := setup(t)
	const token = "tok-journey-e2e-7731-very-secret"
	var profileOK atomic.Bool
	profileOK.Store(true)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			w.Write([]byte(`{"token":"` + token + `"}`))
		case "/me":
			if r.Header.Get("Authorization") != "Bearer "+token {
				w.WriteHeader(401)
				return
			}
			if !profileOK.Load() {
				w.WriteHeader(500)
				w.Write([]byte("broken for " + token))
			}
		}
	}))
	defer site.Close()
	cfg := `{"steps":[{"name":"login","method":"POST","url":"/login","extract":{"t":"json:$.token"}},
	         {"name":"profile","url":"/me","headers":{"Authorization":"Bearer {{var.t}}"}}]}`
	c := e.addCheck("shop journey", "journey", site.URL, cfg, 2)

	e.startAgent(t.TempDir(), `{"region":"eu"}`, nil, nil)
	e.startAgent(t.TempDir(), `{"region":"us"}`, nil, nil)
	eventually(t, 15*time.Second, "both locations report a passing journey", func() bool {
		return e.q(`SELECT count(DISTINCT agent_id) FROM check_result WHERE check_id = $1::uuid AND ok AND NOT replayed`, c) == 2
	})
	if e.openIncidents() != 0 {
		t.Fatal("incident while healthy")
	}

	profileOK.Store(false)
	eventually(t, 15*time.Second, "the failing second step opens one incident", func() bool { return e.openIncidents() == 1 })
	eventually(t, 15*time.Second, "both locations report the failed step", func() bool {
		return e.q(`SELECT count(DISTINCT agent_id) FROM check_result WHERE check_id = $1::uuid AND NOT ok AND NOT replayed AND error LIKE 'step 2 (profile): unexpected status 500%'`, c) == 2
	})
	var detail string
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT detail_json::text FROM check_result WHERE check_id = $1::uuid AND NOT ok ORDER BY ts DESC LIMIT 1`, c).Scan(&detail)
	})
	var d struct {
		FailedStep int `json:"failed_step"`
		Steps      []struct {
			Name   string
			Status int
			MS     *int `json:"ms"`
			OK     bool
		}
	}
	if err := json.Unmarshal([]byte(detail), &d); err != nil || d.FailedStep != 2 || len(d.Steps) != 2 ||
		d.Steps[0].Name != "login" || !d.Steps[0].OK || d.Steps[0].Status != 200 || d.Steps[1].OK || d.Steps[1].Status != 500 || d.Steps[1].MS == nil {
		t.Fatalf("per-step detail %s (%v)", detail, err)
	}
	// Nothing the login extracted is stored anywhere results, incidents or the timeline are kept.
	for _, q := range []string{
		`SELECT count(*) FROM check_result WHERE error LIKE '%' || $1 || '%' OR detail_json::text LIKE '%' || $1 || '%'`,
		`SELECT count(*) FROM incident WHERE title LIKE '%' || $1 || '%'`,
		`SELECT count(*) FROM incident_event WHERE detail_json::text LIKE '%' || $1 || '%'`,
		`SELECT count(*) FROM alert WHERE payload_json::text LIKE '%' || $1 || '%'`,
	} {
		if n := e.q(q, token); n != 0 {
			t.Fatalf("the extracted token was stored: %s", q)
		}
	}

	profileOK.Store(true)
	eventually(t, 15*time.Second, "recovery resolves the incident", func() bool { return e.openIncidents() == 0 })
}
