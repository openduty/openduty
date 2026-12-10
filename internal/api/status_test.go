package api

import (
	"context"
	"encoding/json"
	"github.com/openduty/openduty/internal/tenancy"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/status"
)

func newStatusServer(t *testing.T, e *env, single bool) (*httptest.Server, *status.Server) {
	mux := http.NewServeMux()
	st := &status.Server{Pool: e.poolForStatus(), SingleOrg: single}
	st.Routes(mux)
	srv := httptest.NewServer(st.HostHandler(mux, "primary.example"))
	t.Cleanup(srv.Close)
	return srv, st
}

func get(t *testing.T, url, host string, hdr map[string]string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if host != "" {
		req.Host = host
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func TestStatusPageShowsComponentStateWithoutLeakingIncidentDetail(t *testing.T) {
	e := newEnv(t)
	srv, _ := newStatusServer(t, e, true)
	slug := strings.ToLower(strings.ReplaceAll(uniq("pg"), "_", "-"))
	var pg struct{ ID string }
	e.call("POST", "/api/v1/status-pages", e.token, map[string]any{"slug": slug, "title": "Acme Status", "published": false}, 201, &pg)
	e.call("POST", "/api/v1/status-pages/"+pg.ID+"/components", e.token, map[string]any{"service_id": e.svc, "display_name": "Website"}, 201, nil)

	// Unpublished pages do not exist publicly.
	if code, _, _ := get(t, srv.URL+"/status/"+slug, "", nil); code != 404 {
		t.Fatalf("unpublished page: %d", code)
	}
	e.call("POST", "/api/v1/status-pages", e.token, map[string]any{"slug": "BAD slug", "title": "x"}, 400, nil)
	slug2, pub := slug, pg
	e.call("POST", "/api/v1/status-pages/"+pg.ID+"/publish", e.token, map[string]any{"published": true}, 200, nil)

	code, body, hdr := get(t, srv.URL+"/status/"+slug2, "", nil)
	if code != 200 || !strings.Contains(body, "Website") || !strings.Contains(body, "Operational") {
		t.Fatalf("%d %s", code, body)
	}
	if !strings.Contains(hdr.Get("Cache-Control"), "public") || hdr.Get("ETag") == "" {
		t.Fatalf("not cacheable: %v", hdr)
	}
	if code, _, _ := get(t, srv.URL+"/status/"+slug2, "", map[string]string{"If-None-Match": hdr.Get("ETag")}); code != 304 {
		t.Fatalf("etag: %d", code)
	}

	// An incident with sensitive text degrades/outages the component but its text never appears.
	e.enqueue(map[string]any{"routing_key": e.svcTok, "event_action": "trigger", "dedup_key": "st",
		"payload": map[string]any{"summary": "INTERNAL-SECRET-TITLE db host db-prod-7 password=hunter2hunter2", "source": "s", "severity": "critical"}}, 202)
	_, body, _ = get(t, srv.URL+"/status/"+slug2, "", nil)
	if !strings.Contains(body, "Major outage") {
		t.Fatalf("outage not shown: %s", body)
	}
	for _, leak := range []string{"INTERNAL-SECRET-TITLE", "db-prod-7", "hunter2"} {
		if strings.Contains(body, leak) {
			t.Fatalf("public page leaked %q", leak)
		}
	}
	// Human posts appear, redacted as a backstop; HTML in them is escaped.
	e.call("POST", "/api/v1/status-pages/"+pub.ID+"/posts", e.token, map[string]any{"title": "Investigating <b>errors</b>", "body": "token=abcdef123456 we are on it"}, 201, nil)
	_, body, _ = get(t, srv.URL+"/status/"+slug2, "", nil)
	if !strings.Contains(body, "we are on it") || strings.Contains(body, "abcdef123456") || strings.Contains(body, "<b>errors") {
		t.Fatalf("post handling: %s", body)
	}
	// JSON variant.
	code, body, _ = get(t, srv.URL+"/status/"+slug2+"/json", "", nil)
	if code != 200 || !strings.Contains(body, `"overall":"major_outage"`) {
		t.Fatalf("%d %s", code, body)
	}
	// Viewers cannot create pages.
	e.call("POST", "/api/v1/status-pages", "bogus", map[string]any{"slug": "zzz", "title": "x"}, 401, nil)
}

func TestStatusPageCustomDomainAndTenantIsolation(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	multi, _ := newStatusServer(t, a, false)
	slug := strings.ToLower(strings.ReplaceAll(uniq("md"), "_", "-"))
	host := slug + ".status.example"
	var pg struct{ ID string }
	a.call("POST", "/api/v1/status-pages", a.token, map[string]any{"slug": slug, "title": "A Status", "published": true}, 201, &pg)
	a.call("POST", "/api/v1/status-pages/"+pg.ID+"/components", a.token, map[string]any{"service_id": a.svc, "display_name": "API"}, 201, nil)
	a.call("POST", "/api/v1/status-pages/"+pg.ID+"/domains", a.token, map[string]any{"hostname": strings.ToUpper(host)}, 201, nil)

	// Multi-tenant mode: the slug route does not exist; the hostname does.
	if code, _, _ := get(t, multi.URL+"/status/"+slug, "", nil); code != 404 {
		t.Fatalf("slug browsable in multi-tenant mode: %d", code)
	}
	code, body, _ := get(t, multi.URL+"/", host, nil)
	if code != 200 || !strings.Contains(body, "A Status") {
		t.Fatalf("custom domain: %d %s", code, body)
	}
	// Unknown host falls through to the normal mux (404 here), never to another org's page.
	if code, _, _ := get(t, multi.URL+"/", "other.example", nil); code != 404 {
		t.Fatalf("unknown host: %d", code)
	}
	// Org B cannot claim A's hostname or add A's page's components.
	var pgB struct{ ID string }
	b.call("POST", "/api/v1/status-pages", b.token, map[string]any{"slug": slug + "-b", "title": "B", "published": true}, 201, &pgB)
	b.call("POST", "/api/v1/status-pages/"+pgB.ID+"/domains", b.token, map[string]any{"hostname": host}, 409, nil)
	b.call("POST", "/api/v1/status-pages/"+pg.ID+"/components", b.token, map[string]any{"service_id": b.svc, "display_name": "x"}, 400, nil)
}

func TestStatusAdminListEditAndRemove(t *testing.T) {
	e := newEnv(t)
	e.s.StatusSingleOrg = true
	slug := strings.ToLower(strings.ReplaceAll(uniq("ad"), "_", "-"))
	var pg struct{ ID string }
	e.call("POST", "/api/v1/status-pages", e.token, map[string]any{"slug": slug, "title": "Old"}, 201, &pg)
	e.call("POST", "/api/v1/status-pages/"+pg.ID+"/components", e.token, map[string]any{"service_id": e.svc, "display_name": "Web"}, 201, nil)
	e.call("POST", "/api/v1/status-pages/"+pg.ID+"/domains", e.token, map[string]any{"hostname": uniq("h") + ".example.test"}, 201, nil)
	var post struct{ ID string }
	e.call("POST", "/api/v1/status-pages/"+pg.ID+"/posts", e.token, map[string]any{"title": "Investigating db"}, 201, &post)

	type list struct {
		Pages []struct {
			ID, Slug, Title string
			Published       bool
			Components      []struct {
				DisplayName string `json:"display_name"`
			}
			Domains []struct{ Hostname string }
			Posts   []struct {
				ID, State  string
				ResolvedAt *string `json:"resolved_at"`
			}
		} `json:"status_pages"`
		Single bool `json:"single_org_urls"`
	}
	find := func() (l list, i int) {
		e.call("GET", "/api/v1/status-pages", e.token, nil, 200, &l)
		for i := range l.Pages {
			if l.Pages[i].ID == pg.ID {
				return l, i
			}
		}
		t.Fatal("page missing from list")
		return
	}
	l, i := find()
	if !l.Single || len(l.Pages[i].Components) != 1 || len(l.Pages[i].Domains) != 1 || len(l.Pages[i].Posts) != 1 {
		t.Fatalf("%+v", l.Pages[i])
	}
	// Move the post to resolved, then back: resolved_at follows the state.
	e.call("PATCH", "/api/v1/status-pages/"+pg.ID+"/posts/"+post.ID, e.token, map[string]any{"state": "resolved", "body": "fixed; password=hunter2hunter2"}, 200, nil)
	if l, i = find(); l.Pages[i].Posts[0].State != "resolved" || l.Pages[i].Posts[0].ResolvedAt == nil {
		t.Fatalf("%+v", l.Pages[i].Posts[0])
	}
	e.call("PATCH", "/api/v1/status-pages/"+pg.ID+"/posts/"+post.ID, e.token, map[string]any{"state": "monitoring"}, 200, nil)
	if l, i = find(); l.Pages[i].Posts[0].ResolvedAt != nil {
		t.Fatal("resolved_at not cleared")
	}
	e.call("PATCH", "/api/v1/status-pages/"+pg.ID+"/posts/"+post.ID, e.token, map[string]any{"state": "bogus"}, 400, nil)
	e.call("PATCH", "/api/v1/status-pages/"+pg.ID, e.token, map[string]any{"title": "New"}, 200, nil)
	e.call("PATCH", "/api/v1/status-pages/"+pg.ID, e.token, map[string]any{"title": " "}, 400, nil)
	if l, i = find(); l.Pages[i].Title != "New" {
		t.Fatal("rename")
	}
	host := l.Pages[i].Domains[0].Hostname
	e.call("DELETE", "/api/v1/status-pages/"+pg.ID+"/components/"+e.svc, e.token, nil, 200, nil)
	e.call("DELETE", "/api/v1/status-pages/"+pg.ID+"/components/"+e.svc, e.token, nil, 404, nil)
	e.call("DELETE", "/api/v1/status-pages/"+pg.ID+"/domains/"+host, e.token, nil, 200, nil)
	e.call("DELETE", "/api/v1/status-pages/"+pg.ID+"/posts/"+post.ID, e.token, nil, 200, nil)
	if l, i = find(); len(l.Pages[i].Components)+len(l.Pages[i].Domains)+len(l.Pages[i].Posts) != 0 {
		t.Fatalf("%+v", l.Pages[i])
	}
	// A viewer can read but not manage; the list is tenant-scoped.
	_, vt := e.newResponder()
	e.call("GET", "/api/v1/status-pages", vt, nil, 200, nil)
	e.call("DELETE", "/api/v1/status-pages/"+pg.ID, vt, nil, 403, nil)
	e.call("DELETE", "/api/v1/status-pages/"+pg.ID, e.token, nil, 200, nil)
	e.call("DELETE", "/api/v1/status-pages/"+pg.ID, e.token, nil, 404, nil)
}

func TestStatusPageShowsNinetyDayBarsFromDerivedIncidentHistory(t *testing.T) {
	e := newEnv(t)
	srv, _ := newStatusServer(t, e, true)
	slug := strings.ToLower(strings.ReplaceAll(uniq("bar"), "_", "-"))
	var pg struct{ ID string }
	e.call("POST", "/api/v1/status-pages", e.token, map[string]any{"slug": slug, "title": "Bars", "published": true}, 201, &pg)
	e.call("POST", "/api/v1/status-pages/"+pg.ID+"/components", e.token, map[string]any{"service_id": e.svc, "display_name": "Web"}, 201, nil)
	// An incident that lasted 3 days, ending 10 days ago, plus one resolved while held for maintenance (must not count).
	e.seedIncident("high", "13 days", "10 days", false)
	e.seedIncident("high", "40 days", "39 days", true)

	_, js, _ := get(t, srv.URL+"/status/"+slug+"/json", "", nil)
	var page struct {
		Components []struct {
			Days []string `json:"days"`
		} `json:"components"`
	}
	if err := json.Unmarshal([]byte(js), &page); err != nil {
		t.Fatal(err)
	}
	d := page.Components[0].Days
	if len(d) != 90 {
		t.Fatalf("want 90 days, got %d", len(d))
	}
	out := 0
	for _, s := range d {
		if s == "major_outage" {
			out++
		}
	}
	if out < 3 || out > 5 {
		t.Fatalf("a 3-day incident should mark 3-4 days, got %d: %v", out, d)
	}
	for _, i := range []int{48, 49, 50, 51} { // 40-39 days ago: only a held-and-resolved incident was there
		if d[i] != "operational" {
			t.Fatalf("an incident resolved during maintenance never paged, yet day %d is %s", i, d[i])
		}
	}
	if d[89] != "operational" || d[0] != "operational" {
		t.Fatalf("edges: %s %s", d[0], d[89])
	}
	_, body, _ := get(t, srv.URL+"/status/"+slug, "", nil)
	if !strings.Contains(body, `class="bars"`) || !strings.Contains(body, "incident-free") {
		t.Fatal("bars not rendered")
	}
}

// seedIncident inserts a resolved incident on the test service that started
// `from` ago and ended `to` ago. heldResolved marks one that was held for
// maintenance and resolved without ever paging.
func (e *env) seedIncident(urgency, from, to string, heldResolved bool) {
	e.t.Helper()
	ctx := context.Background()
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		var id string
		if err := tx.QueryRow(ctx, `INSERT INTO incident (org_id, service_id, fingerprint, title, source, severity, state, urgency, escalation_policy_id, triggered_at, resolved_at)
		    SELECT $1::uuid, $2::uuid, sha256(gen_random_uuid()::text::bytea), 'x', 'test', 'critical', 'resolved', $3, escalation_policy_id,
		           now() - $4::interval, now() - $5::interval FROM service WHERE id = $2::uuid RETURNING id::text`, tx.OrgID(), e.svc, urgency, from, to).Scan(&id); err != nil {
			return err
		}
		if heldResolved {
			_, err := tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind) VALUES ($1::uuid,$2::uuid,'held')`, tx.OrgID(), id)
			return err
		}
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
}
