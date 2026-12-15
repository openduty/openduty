package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/db"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/notify"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

type fake struct{ got []notify.Delivery }

func (f *fake) Kind() string { return "sms" }
func (f *fake) Send(_ context.Context, d notify.Delivery) (string, error) {
	f.got = append(f.got, d)
	return "r", nil
}

type env struct {
	t      *testing.T
	srv    *httptest.Server
	s      *Server
	store  *tenancy.Store
	claim  *pgxpool.Pool
	org    string
	user   string
	token  string // session token of the org owner
	svc    string
	svcTok string
	policy string
	email  string
	fake   *fake
	// orgHeader makes call() send X-OpenDuty-Org (for multi-org users).
	orgHeader bool
}

func uniq(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

func uniqN() int64 { return time.Now().UnixNano() }

func newEnv(t *testing.T) *env {
	t.Helper()
	ownerURL, appURL, claimURL := os.Getenv("OPENDUTY_TEST_OWNER_URL"), os.Getenv("OPENDUTY_TEST_APP_URL"), os.Getenv("OPENDUTY_TEST_CLAIM_URL")
	if ownerURL == "" || appURL == "" || claimURL == "" {
		t.Skip("integration env not set")
	}
	ctx := context.Background()
	oc, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer oc.Close(ctx)
	if _, err := db.Migrate(ctx, oc); err != nil {
		t.Fatal(err)
	}
	// This package drives the real timer and notification workers, which claim
	// across orgs, so start from empty queues.
	for _, q := range []string{`DELETE FROM timer`, `DELETE FROM notification`} {
		if _, err := oc.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	mk := func(u string) *pgxpool.Pool {
		p, err := pgxpool.New(ctx, u)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	e := &env{t: t, store: tenancy.NewStore(mk(appURL)), claim: mk(claimURL), fake: &fake{}}
	// All unrelated fixture logins share a loopback address. Budget tests set
	// their own limits, including a low client ceiling.
	e.store.SetBudgets(tenancy.Budgets{LoginClient: 10000})
	e.s = &Server{Store: e.store, Engine: &incident.Engine{}, Signer: ackurl.Signer{Secret: []byte("test-secret")},
		BaseURL: "https://od.test", SlackSecret: "slack-secret", TelegramSecret: "tg-secret"}
	e.s.Secrets, _ = checks.BoxFromEnv("", "test-secret")
	e.srv = httptest.NewServer(e.s.Handler())
	t.Cleanup(e.srv.Close)

	e.org, err = e.store.CreateOrg(ctx, "API", uniq("api"))
	if err != nil {
		t.Fatal(err)
	}
	e.email = uniq("owner") + "@x.test"
	e.user, err = e.store.Register(ctx, e.org, e.email, "Owner", "correct-horse-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.InUser(ctx, e.user, func(tx tenancy.UserTx) error {
		var cm string
		if err := tx.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address) VALUES ($1,'sms','+15550001') RETURNING id::text`, e.user).Scan(&cm); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO notification_rule (user_id, org_id, delay_seconds, contact_method_id) VALUES ($1,NULL,0,$2)`, e.user, cm)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var login struct{ Token string }
	e.call("POST", "/api/v1/auth/login", "", map[string]any{"email": e.email, "password": "correct-horse-1"}, 200, &login)
	e.token = login.Token
	var pol struct{ ID string }
	e.call("POST", "/api/v1/escalation-policies", e.token, map[string]any{"name": "default", "steps": []map[string]any{
		{"delay_seconds": 0, "target_kind": "user", "target_id": e.user},
		{"delay_seconds": 600, "target_kind": "user", "target_id": e.user},
	}}, 201, &pol)
	e.policy = pol.ID
	var svc struct {
		ID, IngestToken string `json:"-"`
		ID_             string `json:"id"`
		Tok             string `json:"ingest_token"`
	}
	e.call("POST", "/api/v1/services", e.token, map[string]any{"name": "web", "slug": "web", "escalation_policy_id": pol.ID}, 201, &svc)
	e.svc, e.svcTok = svc.ID_, svc.Tok
	return e
}

// call performs a request, asserts the status, and decodes JSON into out.
func (e *env) call(method, path, bearerTok string, body any, wantStatus int, out any) []byte {
	e.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	if e.orgHeader && bearerTok != "" {
		req.Header.Set("X-OpenDuty-Org", e.org) // users who belong to more than one org must say which
	}
	if bearerTok != "" {
		req.Header.Set("Authorization", "Bearer "+bearerTok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus {
		e.t.Fatalf("%s %s: status %d want %d: %s", method, path, resp.StatusCode, wantStatus, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			e.t.Fatalf("decode %s: %v", b, err)
		}
	}
	return b
}

// makeMember creates a user with the given role in the env's org and returns a session token for them.
func (e *env) makeMember(role string) string {
	e.t.Helper()
	ctx := context.Background()
	email := uniq(role) + "@x.test"
	uid, err := e.store.Register(ctx, "", email, role, "correct-horse-1")
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1,$2,$3)`, uid, e.org, role)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	var l struct{ Token string }
	e.call("POST", "/api/v1/auth/login", "", map[string]any{"email": email, "password": "correct-horse-1"}, 200, &l)
	return l.Token
}

func (e *env) incidentState(id string) (st string) {
	e.t.Helper()
	var r struct {
		Incident struct{ State string }
	}
	e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, &r)
	return r.Incident.State
}

func (e *env) enqueue(body map[string]any, want int) (out struct {
	Status, Message, DedupKey string   `json:"-"`
	DK                        string   `json:"dedup_key"`
	St                        string   `json:"status"`
	Errors                    []string `json:"errors"`
}) {
	e.t.Helper()
	e.call("POST", "/v2/enqueue", "", body, want, &out)
	return
}

func trigger(key string, dedup string) map[string]any {
	m := map[string]any{"routing_key": key, "event_action": "trigger",
		"payload": map[string]any{"summary": "db down", "source": "db1", "severity": "critical"}}
	if dedup != "" {
		m["dedup_key"] = dedup
	}
	return m
}

func TestEventsV2TriggerReturnsGeneratedDedupKeyAndDedups(t *testing.T) {
	e := newEnv(t)
	r1 := e.enqueue(trigger(e.svcTok, ""), 202)
	if r1.St != "success" || r1.DK == "" {
		t.Fatalf("%+v", r1)
	}
	r2 := e.enqueue(trigger(e.svcTok, r1.DK), 202)
	if r2.DK != r1.DK {
		t.Fatalf("dedup key changed: %q vs %q", r1.DK, r2.DK)
	}
	var list struct{ Incidents []struct{ ID string } }
	e.call("GET", "/api/v1/incidents?state=triggered", e.token, nil, 200, &list)
	if len(list.Incidents) != 1 {
		t.Fatalf("%d incidents for one dedup key", len(list.Incidents))
	}
	// Resolve with the returned key.
	ack := map[string]any{"routing_key": e.svcTok, "event_action": "resolve", "dedup_key": r1.DK}
	e.enqueue(ack, 202)
	if st := e.incidentState(list.Incidents[0].ID); st != "resolved" {
		t.Fatalf("state %s", st)
	}
}

func TestEventsV2Validation(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		name string
		body map[string]any
	}{
		{"no routing key", map[string]any{"event_action": "trigger"}},
		{"bad action", map[string]any{"routing_key": e.svcTok, "event_action": "explode"}},
		{"trigger without summary", map[string]any{"routing_key": e.svcTok, "event_action": "trigger", "payload": map[string]any{"source": "s", "severity": "critical"}}},
		{"bad severity", map[string]any{"routing_key": e.svcTok, "event_action": "trigger", "payload": map[string]any{"summary": "x", "source": "s", "severity": "dire"}}},
		{"resolve without dedup_key", map[string]any{"routing_key": e.svcTok, "event_action": "resolve"}},
		{"unknown routing key", trigger("odk_nope", "k")},
	}
	for _, c := range cases {
		out := e.enqueue(c.body, 400)
		if out.St != "invalid event" {
			t.Errorf("%s: %+v", c.name, out)
		}
	}
	// Oversized body.
	e.s.MaxBody = 1024
	e.call("POST", "/v2/enqueue", "", []byte(`{"routing_key":"`+strings.Repeat("x", 4096)+`"}`), 413, nil)
	e.s.MaxBody = 0
	e.call("POST", "/v2/enqueue", "", []byte(`not json`), 400, nil)
}

func TestOrgComesFromTheTokenNotThePayload(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	body := trigger(a.svcTok, "shared-key")
	body["org_id"] = b.org // a payload cannot assert a tenant
	body["service_id"] = b.svc
	a.enqueue(body, 202)
	var la, lb struct{ Incidents []struct{ ID string } }
	a.call("GET", "/api/v1/incidents", a.token, nil, 200, &la)
	b.call("GET", "/api/v1/incidents", b.token, nil, 200, &lb)
	if len(la.Incidents) != 1 || len(lb.Incidents) != 0 {
		t.Fatalf("a=%d b=%d (payload must not choose the tenant)", len(la.Incidents), len(lb.Incidents))
	}
}

func TestNativeIngestAuthAndValidation(t *testing.T) {
	e := newEnv(t)
	e.call("POST", "/api/v1/alerts", "", map[string]any{"summary": "x"}, 401, nil)
	e.call("POST", "/api/v1/alerts", "odk_wrong", map[string]any{"summary": "x"}, 401, nil)
	e.call("POST", "/api/v1/alerts", e.svcTok, map[string]any{}, 400, nil)
	e.call("POST", "/api/v1/alerts", e.svcTok, map[string]any{"action": "resolve"}, 400, nil) // resolve needs a key
	var ok struct {
		Status, DedupKey string `json:"-"`
		DK               string `json:"dedup_key"`
		St               string `json:"status"`
	}
	e.call("POST", "/api/v1/alerts", e.svcTok, map[string]any{"summary": "disk full", "severity": "warning"}, 202, &ok)
	if ok.St != "triggered" || ok.DK == "" {
		t.Fatalf("%+v", ok)
	}
}

func TestAlertmanagerFanOutFiringAndResolved(t *testing.T) {
	e := newEnv(t)
	wh := func(status1 string) map[string]any {
		return map[string]any{"status": "firing", "alerts": []map[string]any{
			{"status": status1, "fingerprint": "fp-1", "labels": map[string]string{"alertname": "HighLatency", "severity": "critical"}, "annotations": map[string]string{"summary": "p99 > 2s"}},
			{"status": "firing", "fingerprint": "fp-2", "labels": map[string]string{"alertname": "DiskFull", "severity": "warning"}},
		}}
	}
	var out struct{ Alerts int }
	e.call("POST", "/api/v1/alertmanager?token="+url.QueryEscape(e.svcTok), "", wh("firing"), 200, &out)
	if out.Alerts != 2 {
		t.Fatalf("%+v", out)
	}
	var list struct {
		Incidents []struct{ ID, Title, Urgency, State string }
	}
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &list)
	if len(list.Incidents) != 2 {
		t.Fatalf("%+v", list)
	}
	urg := map[string]string{}
	for _, i := range list.Incidents {
		urg[i.Title] = i.Urgency
	}
	if urg["p99 > 2s"] != "high" || urg["DiskFull"] != "low" {
		t.Fatalf("urgency mapping: %v", urg)
	}
	// Same fingerprint resolves its incident only.
	e.call("POST", "/api/v1/alertmanager", e.svcTok, wh("resolved"), 200, nil)
	var open struct{ Incidents []struct{ Title string } }
	e.call("GET", "/api/v1/incidents?state=triggered", e.token, nil, 200, &open)
	if len(open.Incidents) != 1 || open.Incidents[0].Title != "DiskFull" {
		t.Fatalf("after resolve: %+v", open)
	}
	e.call("POST", "/api/v1/alertmanager", "bad", wh("firing"), 401, nil)
}

func TestAckLinkGetDoesNotActPostDoes(t *testing.T) {
	e := newEnv(t)
	r := e.enqueue(trigger(e.svcTok, "linkkey"), 202)
	var list struct{ Incidents []struct{ ID string } }
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &list)
	id := list.Incidents[0].ID
	tok := e.s.Signer.Sign(ackurl.Claims{OrgID: e.org, IncidentID: id, UserID: e.user, Action: ackurl.Ack, Expires: time.Now().Add(time.Hour)})
	// A mail scanner GETs the link: nothing must change.
	body := e.call("GET", "/a/"+tok, "", nil, 200, nil)
	if !strings.Contains(string(body), "<form") || e.incidentState(id) != "triggered" {
		t.Fatalf("GET acted or lacks confirm form (state %s)", e.incidentState(id))
	}
	e.call("POST", "/a/"+tok, "", nil, 200, nil)
	if st := e.incidentState(id); st != "acknowledged" {
		t.Fatalf("state %s", st)
	}
	_ = r
	// Expired and tampered tokens.
	old := e.s.Signer.Sign(ackurl.Claims{OrgID: e.org, IncidentID: id, UserID: e.user, Action: ackurl.Resolve, Expires: time.Now().Add(-time.Minute)})
	e.call("POST", "/a/"+old, "", nil, 410, nil)
	e.call("POST", "/a/"+tok+"x", "", nil, 400, nil)
	if e.incidentState(id) != "acknowledged" {
		t.Fatal("rejected token changed state")
	}
}

func TestActionLinkRespectsRoleOfTheUser(t *testing.T) {
	e := newEnv(t)
	e.enqueue(trigger(e.svcTok, "viewerkey"), 202)
	var list struct{ Incidents []struct{ ID string } }
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &list)
	// A viewer's link may not acknowledge.
	ctx := context.Background()
	viewer, _ := e.store.CreateUser(ctx, uniq("v")+"@x.test", "V", "UTC")
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1,$2,'viewer')`, viewer, e.org)
		return err
	})
	tok := e.s.Signer.Sign(ackurl.Claims{OrgID: e.org, IncidentID: list.Incidents[0].ID, UserID: viewer, Action: ackurl.Ack, Expires: time.Now().Add(time.Hour)})
	e.call("POST", "/a/"+tok, "", nil, 403, nil)
	if e.incidentState(list.Incidents[0].ID) != "triggered" {
		t.Fatal("viewer acknowledged an incident")
	}
}

var slackSeq atomic.Int64

// slackSign posts a form to the Slack endpoint, signed with secret at time ts. Every request carries a
// unique trigger_id, as Slack's do, so two otherwise identical requests are not mistaken for a replay.
func slackSign(e *env, secret string, form url.Values, ts time.Time) (*http.Response, error) {
	form.Set("trigger_id", fmt.Sprint("trig-", slackSeq.Add(1)))
	body := form.Encode()
	req, _ := http.NewRequest("POST", e.srv.URL+"/webhooks/slack", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tsS := fmt.Sprint(ts.Unix())
	req.Header.Set("X-Slack-Request-Timestamp", tsS)
	req.Header.Set("X-Slack-Signature", "v0="+hmacHex(secret, "v0:"+tsS+":"+body))
	return http.DefaultClient.Do(req)
}

func slackReq(e *env, secret, tok, actionID string, ts time.Time) (*http.Response, error) {
	return slackButtonAs(e, secret, "T1", "U1", "alex", tok, actionID, ts)
}

func slackButtonAs(e *env, secret, team, user, name, tok, actionID string, ts time.Time) (*http.Response, error) {
	return slackButtonWith(e, secret, team, user, name, tok, actionID, ts, nil)
}

// slackButtonWith is slackButtonAs plus extra top-level payload fields (response_url, ...).
func slackButtonWith(e *env, secret, team, user, name, tok, actionID string, ts time.Time, extra map[string]any) (*http.Response, error) {
	p := map[string]any{"type": "block_actions", "team": map[string]string{"id": team},
		"user":    map[string]string{"id": user, "username": name, "team_id": team},
		"actions": []map[string]string{{"action_id": actionID, "value": tok}}, "nonce": slackSeq.Add(1)}
	for k, v := range extra {
		p[k] = v
	}
	payload, _ := json.Marshal(p)
	return slackSign(e, secret, url.Values{"payload": {string(payload)}}, ts)
}

func TestSlackInteractivitySignatureAndAction(t *testing.T) {
	e := newEnv(t)
	e.enqueue(trigger(e.svcTok, "slackkey"), 202)
	var list struct{ Incidents []struct{ ID string } }
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &list)
	id := list.Incidents[0].ID
	tok := e.s.Signer.Sign(ackurl.Claims{OrgID: e.org, IncidentID: id, UserID: e.user, Action: ackurl.Ack, Expires: time.Now().Add(time.Hour)})
	e.linkSlack(e.token, "T1", "U1", "alex")

	if resp, _ := slackReq(e, "wrong-secret", tok, "ack", time.Now()); resp.StatusCode != 401 {
		t.Fatalf("bad signature: %d", resp.StatusCode)
	}
	if resp, _ := slackReq(e, "slack-secret", tok, "ack", time.Now().Add(-10*time.Minute)); resp.StatusCode != 401 {
		t.Fatalf("stale timestamp (replay): %d", resp.StatusCode)
	}
	if e.incidentState(id) != "triggered" {
		t.Fatal("rejected request acted")
	}
	// A button whose action_id does not match its token's action is refused.
	if resp, _ := slackReq(e, "slack-secret", tok, "resolve", time.Now()); resp.StatusCode != 200 || e.incidentState(id) != "triggered" {
		t.Fatalf("mismatched action_id acted (state %s)", e.incidentState(id))
	}
	resp, _ := slackReq(e, "slack-secret", tok, "ack", time.Now())
	if resp.StatusCode != 200 || e.incidentState(id) != "acknowledged" {
		t.Fatalf("status %d state %s", resp.StatusCode, e.incidentState(id))
	}
}

func TestRESTAuthRBACAndCrossOrgIsolation(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	a.call("GET", "/api/v1/incidents", "", nil, 401, nil)
	a.call("GET", "/api/v1/incidents", "not-a-session", nil, 401, nil)
	a.call("POST", "/api/v1/auth/login", "", map[string]any{"email": a.email, "password": "nope"}, 401, nil)

	// b's owner selecting org a is not a member: forbidden, and sees nothing.
	req, _ := http.NewRequest("GET", a.srv.URL+"/api/v1/incidents", nil)
	req.Header.Set("Authorization", "Bearer "+b.token)
	req.Header.Set("X-OpenDuty-Org", a.org)
	resp, _ := http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-member of org: %d", resp.StatusCode)
	}

	// A responder cannot manage; a viewer cannot ack.
	ctx := context.Background()
	mkUser := func(role string) string {
		email := uniq(role) + "@x.test"
		uid, err := a.store.Register(ctx, "", email, role, "correct-horse-1")
		if err != nil {
			t.Fatal(err)
		}
		a.store.InTenant(ctx, a.org, "", func(tx tenancy.TenantTx) error {
			_, err := tx.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1,$2,$3)`, uid, a.org, role)
			return err
		})
		var l struct{ Token string }
		a.call("POST", "/api/v1/auth/login", "", map[string]any{"email": email, "password": "correct-horse-1"}, 200, &l)
		return l.Token
	}
	responder, viewer := mkUser("responder"), mkUser("viewer")
	a.call("POST", "/api/v1/services", responder, map[string]any{"name": "x", "slug": "x", "escalation_policy_id": a.policy}, 403, nil)
	a.call("GET", "/api/v1/services", viewer, nil, 200, nil)
	a.enqueue(trigger(a.svcTok, "rbac"), 202)
	var list struct{ Incidents []struct{ ID string } }
	a.call("GET", "/api/v1/incidents", viewer, nil, 200, &list)
	a.call("POST", "/api/v1/incidents/"+list.Incidents[0].ID+"/ack", viewer, nil, 403, nil)
	a.call("POST", "/api/v1/incidents/"+list.Incidents[0].ID+"/ack", responder, nil, 200, nil)
	a.call("POST", "/api/v1/incidents/"+list.Incidents[0].ID+"/snooze", responder, map[string]any{"minutes": 0}, 400, nil)
	a.call("POST", "/api/v1/incidents/"+list.Incidents[0].ID+"/snooze", responder, map[string]any{"minutes": 60}, 200, nil)
	a.call("POST", "/api/v1/incidents/"+list.Incidents[0].ID+"/resolve", responder, map[string]any{"note": "fixed"}, 200, nil)
	a.call("POST", "/api/v1/incidents/"+list.Incidents[0].ID+"/ack", responder, nil, 409, nil) // resolved
	// Org b cannot read org a's incident by id even with a valid session of its own.
	b.call("GET", "/api/v1/incidents/"+list.Incidents[0].ID, b.token, nil, 404, nil)
}

func TestServiceTokenRotationAndRevocation(t *testing.T) {
	e := newEnv(t)
	var rot struct {
		Tok string `json:"ingest_token"`
	}
	e.call("POST", "/api/v1/services/"+e.svc+"/tokens", e.token, map[string]any{"revoke_existing": true}, 201, &rot)
	e.enqueue(trigger(e.svcTok, "old"), 400) // old token revoked
	e.enqueue(trigger(rot.Tok, "new"), 202)
	// Only the hash is stored at rest.
	e.store.InTenant(context.Background(), e.org, "", func(tx tenancy.TenantTx) error {
		var n int
		tx.QueryRow(context.Background(), `SELECT count(*) FROM service_token WHERE token_hash = $1`, []byte(rot.Tok)).Scan(&n)
		if n != 0 {
			t.Error("plaintext token stored")
		}
		return nil
	})
}

func TestScheduleOnCallThroughAPI(t *testing.T) {
	e := newEnv(t)
	var sch struct{ ID string }
	e.call("POST", "/api/v1/schedules", e.token, map[string]any{"name": "primary", "timezone": "Europe/Berlin"}, 201, &sch)
	e.call("POST", "/api/v1/schedules", e.token, map[string]any{"name": "bad", "timezone": "Mars/Base"}, 400, nil)
	e.call("POST", "/api/v1/schedules/"+sch.ID+"/layers", e.token, map[string]any{
		"rotation_kind": "daily", "handoff_at": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), "users": []string{e.user}}, 201, nil)
	var oc struct {
		User *struct{ ID string }
	}
	e.call("GET", "/api/v1/oncall?schedule="+sch.ID, e.token, nil, 200, &oc)
	if oc.User == nil || oc.User.ID != e.user {
		t.Fatalf("%+v", oc)
	}
	e.call("GET", "/api/v1/oncall", e.token, nil, 400, nil)
	e.call("GET", "/api/v1/oncall?schedule="+sch.ID+"&at=garbage", e.token, nil, 400, nil)
}

// The whole path: ingest -> timer -> escalation -> notification -> delivery ->
// one-tap acknowledge from the delivered message -> later pages cancelled.
func TestEndToEndPageDeliveryAndAckFromNotification(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.enqueue(trigger(e.svcTok, "e2e"), 202)

	tw := &timerq.Worker{ID: "t", Store: e.store, ClaimPool: e.claim, Handlers: e.s.Engine.Handlers()}
	if n, err := tw.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("timer: %d %v", n, err)
	}
	nw := &notify.Worker{ID: "n", Store: e.store, ClaimPool: e.claim, Notifiers: map[string]notify.Notifier{"sms": e.fake},
		Cfg: notify.Config{BaseURL: e.s.BaseURL, Signer: e.s.Signer}}
	if n, err := nw.RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("notify: %d %v", n, err)
	}
	if len(e.fake.got) != 1 || e.fake.got[0].Address != "+15550001" {
		t.Fatalf("deliveries: %+v", e.fake.got)
	}
	m := e.fake.got[0].Message
	if m.Title != "db down" || !strings.HasPrefix(m.AckURL, "https://od.test/a/") {
		t.Fatalf("message %+v", m)
	}
	// The user taps the ack link in the delivered message.
	e.call("POST", strings.TrimPrefix(m.AckURL, "https://od.test"), "", nil, 200, nil)
	var list struct{ Incidents []struct{ ID, State string } }
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &list)
	if list.Incidents[0].State != "acknowledged" {
		t.Fatalf("state %s", list.Incidents[0].State)
	}
	// Step 1 (10 minutes later) must not page: the escalate timer finds the incident acknowledged.
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE timer SET due_at = now() - interval '1s' WHERE kind = 'escalate'`)
		return err
	})
	tw.RunOnce(ctx)
	nw.RunOnce(ctx)
	if len(e.fake.got) != 1 {
		t.Fatalf("paged again after acknowledgement: %d deliveries", len(e.fake.got))
	}
	var b []byte
	b = e.call("GET", "/api/v1/incidents/"+list.Incidents[0].ID, e.token, nil, 200, nil)
	for _, want := range []string{"triggered", "escalated", "notification_sent", "acknowledged"} {
		if !strings.Contains(string(b), `"`+want+`"`) {
			t.Errorf("timeline missing %q: %s", want, b)
		}
	}
}

func TestAuditLogRecordsActionsAndIsAppendOnly(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.enqueue(trigger(e.svcTok, "aud"), 202)
	id := e.openIncidents()[0].ID
	e.call("POST", "/api/v1/incidents/"+id+"/ack", e.token, nil, 200, nil)
	tok := e.s.Signer.Sign(ackurl.Claims{OrgID: e.org, IncidentID: id, UserID: e.user, Action: ackurl.Resolve, Expires: time.Now().Add(time.Hour)})
	e.call("POST", "/a/"+tok, "", nil, 200, nil)

	var l struct {
		Entries []struct {
			Actor, Action, Subject string
			ActorName              string `json:"actor_name"`
		}
	}
	e.call("GET", "/api/v1/audit", e.token, nil, 200, &l)
	have := map[string]bool{}
	for _, en := range l.Entries {
		have[en.Action] = true
		// A member's actions show their name; the raw actor is kept beside it.
		if en.Actor == "user:"+e.user && en.ActorName != "Owner" {
			t.Errorf("actor_name for %s is %q, want the member's name", en.Action, en.ActorName)
		}
	}
	named := false
	for _, en := range l.Entries {
		named = named || (en.Actor == "user:"+e.user && en.ActorName == "Owner")
	}
	if !named {
		t.Errorf("no entry was attributed to the member by name: %+v", l.Entries)
	}
	for _, want := range []string{"POST /api/v1/services", "POST /api/v1/escalation-policies", "POST /api/v1/incidents/{id}/ack", "incident.resolve"} {
		if !have[want] {
			t.Errorf("audit lacks %q: %+v", want, l.Entries)
		}
	}
	// Reads are not audited; a failed action leaves no record.
	before := len(l.Entries)
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, nil)
	e.call("POST", "/api/v1/incidents/"+id+"/ack", e.token, nil, 409, nil)
	e.call("GET", "/api/v1/audit", e.token, nil, 200, &l)
	if len(l.Entries) != before {
		t.Errorf("entries %d -> %d after a read and a rejected action", before, len(l.Entries))
	}
	// The application role cannot rewrite history.
	err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `DELETE FROM audit_log`)
		return err
	})
	if err == nil {
		t.Fatal("app role could delete audit entries")
	}
	err = e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE audit_log SET actor = 'x'`)
		return err
	})
	if err == nil {
		t.Fatal("app role could modify audit entries")
	}
}

// poolForStatus returns the app-role pool the status server reads through.
func (e *env) poolForStatus() *pgxpool.Pool {
	e.t.Helper()
	p, err := pgxpool.New(context.Background(), os.Getenv("OPENDUTY_TEST_APP_URL"))
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(p.Close)
	return p
}
