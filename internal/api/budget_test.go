package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/tenancy"
)

func TestBudgetAcrossRoutesAndReplicas(t *testing.T) {
	e := newEnv(t)
	limits := tenancy.Budgets{IngestOrg: 4, IngestService: 2}
	e.store.SetBudgets(limits)
	replica, second := e.replica()
	second.Store = tenancy.NewStore(e.poolForStatus())
	second.Store.SetBudgets(limits)
	first := e.srv
	e.call("POST", "/api/v1/alertmanager", e.svcTok, map[string]any{"alerts": []any{map[string]any{}, map[string]any{}, map[string]any{}}}, 429, nil)
	e.call("POST", "/v2/enqueue", "", trigger(e.svcTok, "alpha"), 202, nil)
	e.srv = replica
	e.call("POST", "/api/v1/alerts", e.svcTok, map[string]any{"summary": "alarm", "dedup_key": "beta"}, 202, nil)
	e.srv = first
	e.call("POST", "/v2/enqueue", "", trigger(e.svcTok, "blocked"), 429, nil)
	e.call("POST", "/api/v1/alerts", e.svcTok, map[string]any{"dedup_key": "beta", "action": "resolve"}, 202, nil)
	for _, path := range []string{"/v1/traces", "/v1/metrics"} {
		req := httptest.NewRequest("POST", path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+e.svcTok)
		rec := httptest.NewRecorder()
		e.s.handleOTLP(rec, req)
		if rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
			t.Fatal(rec.Code, rec.Body)
		}
	}
	for _, v := range []struct {
		org, svc string
		blocked  bool
	}{{e.org, "other", false}, {e.org, "other", false}, {e.org, "third", true}, {"other", "fourth", false}} {
		wait, err := e.store.IngestBudget(t.Context(), v.org, v.svc+e.org, 1, false)
		if err != nil || (wait > 0) != v.blocked {
			t.Fatal(v, wait, err)
		}
	}
}

func TestLoginBudgetAcrossClients(t *testing.T) {
	e := newEnv(t)
	e.store.SetSigningSecret([]byte(uniq("login")))
	e.store.SetBudgets(tenancy.Budgets{LoginClient: 2, LoginAccount: 1})
	e.s.TrustProxy = true
	login := func(ip, email string, want int) {
		r := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"email":"`+email+`","password":"wrong"}`))
		r.Header.Set("X-Forwarded-For", ip)
		w := httptest.NewRecorder()
		e.s.handleLogin(w, r)
		if w.Code != want || want == 429 && w.Header().Get("Retry-After") == "" {
			t.Fatal(w.Code, w.Body)
		}
	}
	login("192.0.2.1", e.email, 401)
	login("192.0.2.2", strings.ToUpper(e.email), 429)
	login("192.0.2.1", "unknown@example.org", 401)
	login("192.0.2.1", "another@example.org", 429)
}

func TestPingWithOrdinaryPoolSaturated(t *testing.T) {
	e := newEnv(t)
	_, path := e.newHeartbeat()
	cfg, err := pgxpool.ParseConfig(os.Getenv("OPENDUTY_TEST_APP_URL"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	ordinary, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ordinary.Close()
	busy, err := ordinary.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Release()
	srv := &Server{Store: tenancy.NewStore(ordinary), Engine: e.s.Engine, PingStore: e.store, PingTimeout: time.Second}
	h := srv.Handler()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	srv.PingStore = srv.Store
	srv.PingTimeout = 10 * time.Millisecond
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
}
