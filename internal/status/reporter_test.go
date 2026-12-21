package status

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/db"
	"github.com/openduty/openduty/internal/tenancy"
)

func TestReporterHistory(t *testing.T) {
	now := time.Now()
	stale := now.Add(-241 * time.Second)
	s := reporterService{Interval: new(120)}
	h := checks.History{Quorum: 2, Locations: []checks.LocationResult{
		{At: &now, OK: new(false)}, {At: &stale, OK: new(true), HTTPStatus: new(200)}, {}, {At: &now, OK: new(false), ObservationError: true},
	}, Uptime: map[string]*checks.Uptime{"30d": {Percent: new(99.99)}}}
	s.applyHistory(h, now)
	if s.Status != "unknown" || s.Regions[1].Status != "unknown" || s.Regions[1].HTTPStatus != nil || s.Regions[2].Status != "unknown" || s.Regions[3].Status != "unknown" || s.Uptime24h != nil || math.Abs(*s.Uptime30d-0.9999) > 1e-12 {
		t.Fatalf("%+v", s)
	}
	h.Locations[1].At = &now
	s.applyHistory(h, now)
	if s.Status != "degraded" {
		t.Fatal(s.Status)
	}
	h.Locations[1].OK = new(false)
	s.applyHistory(h, now)
	if s.Status != "major_outage" {
		t.Fatal(s.Status)
	}
}

func TestReporterRoutes(t *testing.T) {
	mux := http.NewServeMux()
	srv := &Server{}
	srv.ReporterRoutes(mux, "")
	if _, p := mux.Handler(httptest.NewRequest("GET", "/api/public/reporter.json", nil)); p != "" {
		t.Fatal(p)
	}
	srv.ReporterRoutes(mux, "org")
	for _, file := range []string{"google", ".json", "x%2Fy.json"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/public/reporter/"+file, nil))
		if w.Code != 404 {
			t.Fatal(file, w.Code)
		}
	}
}

func TestReporterPublicServices(t *testing.T) {
	ownerURL, appURL := os.Getenv("OPENDUTY_TEST_OWNER_URL"), os.Getenv("OPENDUTY_TEST_APP_URL")
	if ownerURL == "" || appURL == "" {
		t.Skip("integration env not set")
	}
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	if _, err = db.Migrate(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if _, err = owner.Exec(ctx, `SELECT ensure_check_result_partitions(current_date - 1, 4)`); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, appURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store := tenancy.NewStore(pool)
	seed := func(slug string) string {
		key := fmt.Sprintf("report-%d", time.Now().UnixNano())
		org, err := store.CreateOrg(ctx, "Reporter", key)
		if err != nil {
			t.Fatal(err)
		}
		err = store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
			_, err := tx.Exec(ctx, `WITH policy AS (
 INSERT INTO escalation_policy(org_id,name) VALUES(app_org_id(),'policy') RETURNING id
 ), services AS (
 INSERT INTO service(org_id,name,slug,escalation_policy_id)
 SELECT app_org_id(),slug,slug,policy.id FROM policy,unnest(ARRAY[$1::text,'draft','private']) slug RETURNING id,slug
 ), pages AS (
 INSERT INTO status_page(org_id,slug,title,published,audience)
 SELECT app_org_id(),$2||slug,slug,slug!='draft',CASE WHEN slug='private' THEN 'members' ELSE 'public' END FROM services RETURNING id,title
 ), components AS (
 INSERT INTO status_page_component(org_id,page_id,service_id,display_name)
 SELECT app_org_id(),p.id,s.id,'Google' FROM pages p JOIN services s ON p.title=s.slug
 ), probe AS (
 INSERT INTO check_def(org_id,service_id,name,kind,target,interval_seconds,timeout_seconds)
 SELECT app_org_id(),id,'web','http','https://secret.test',120,5 FROM services WHERE slug=$1 RETURNING id
 ), location AS (
 INSERT INTO agent(org_id,name,labels,session_hash) VALUES(app_org_id(),'Rome','{"public_reporter":"true","region":"rome"}',uuid_send(gen_random_uuid())) RETURNING id
 ), assignment AS (
 INSERT INTO agent_assignment(org_id,check_id,agent_id) SELECT app_org_id(),probe.id,location.id FROM probe,location RETURNING *
 )
 INSERT INTO check_result(org_id,check_id,agent_id,ts,received_at,ok,latency_ms,detail_json)
 SELECT org_id,check_id,agent_id,now(),now(),true,41,'{"status":200,"secret":"secret"}' FROM assignment`, slug, key)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return org
	}
	org := seed("google")
	seed("foreign")
	mux := http.NewServeMux()
	(&Server{Store: store}).ReporterRoutes(mux, org)
	get := func(path, tag string, code int) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/api/public/reporter"+path+".json", nil)
		r.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		return w
	}
	for _, slug := range []string{"private", "draft", "foreign", "missing"} {
		get("/"+slug, "", 404)
	}
	w := get("", "", 200)
	var list struct{ Services []json.RawMessage }
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Services) != 1 {
		t.Fatal(err, w.Body)
	}
	w = get("/google", "", 200)
	tag := w.Header().Get("ETag")
	if tag == "" || w.Header().Get("Cache-Control") != "public, max-age=60" || w.Header().Get("Access-Control-Allow-Origin") != "*" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal(w.Header())
	}
	if string(list.Services[0]) != w.Body.String() || strings.Contains(w.Body.String(), "secret") {
		t.Fatal(w.Body)
	}
	var s reporterService
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if s.Service != "google" || s.Name != "Google" || s.Status != "operational" || len(s.Days) != 90 || s.Days[0].Status != "unknown" || s.CheckedAt == nil || *s.Interval != 120 || *s.Uptime24h != 1 || *s.Uptime30d != 1 || len(s.Regions) != 1 || s.Regions[0].ID != "rome" || *s.Regions[0].HTTPStatus != 200 || *s.Regions[0].Latency != 41 {
		t.Fatal(w.Body)
	}
	get("/google", tag, 304)
	if err := store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO status_page_component(org_id,page_id,service_id,display_name)
 SELECT app_org_id(),p.id,s.id,'Google' FROM status_page p,service s WHERE p.title='google' AND s.slug='draft'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var missing reporterService
	if err := json.Unmarshal(get("/draft", "", 200).Body.Bytes(), &missing); err != nil {
		t.Fatal(err)
	}
	if missing.Status != "unknown" || missing.CheckedAt != nil || missing.Regions == nil || missing.Uptime24h != nil || len(missing.Days) != 90 || missing.Days[0].Status != "unknown" {
		t.Fatalf("%+v", missing)
	}

}
