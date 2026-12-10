package api

import (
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
