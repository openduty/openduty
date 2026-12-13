package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/status"
	"github.com/openduty/openduty/internal/tenancy"
)

// privatePage makes a published members-only page with one component and one update.
func (e *env) privatePage() (id, slug string) {
	e.t.Helper()
	slug = strings.ToLower(strings.ReplaceAll(uniq("pv"), "_", "-"))
	var pg struct{ ID string }
	e.call("POST", "/api/v1/status-pages", e.token, map[string]any{"slug": slug, "title": "Staff Status", "published": true, "audience": "members"}, 201, &pg)
	e.call("POST", "/api/v1/status-pages/"+pg.ID+"/components", e.token, map[string]any{"service_id": e.svc, "display_name": "Payroll"}, 201, nil)
	e.call("POST", "/api/v1/status-pages/"+pg.ID+"/posts", e.token, map[string]any{"title": "VPN maintenance tonight", "body": "Expect drops."}, 201, nil)
	return pg.ID, slug
}

func bearerOf(tok string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + tok}
}

func TestAMembersOnlyPageIsReadableOnlyByMembersOfItsOrganization(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	srv := e.subServer(true, false, subKey)
	_, slug := e.privatePage()
	_, _, viewer := e.newMember("viewer")

	missing, _, _ := get(t, srv.URL+"/status/nope-"+slug, "", nil)
	for _, path := range []string{"/status/" + slug, "/status/" + slug + "/json"} {
		// Anonymous, a bad token, and a member of another organization all get exactly what a missing page gets.
		for name, hdr := range map[string]map[string]string{"anonymous": nil, "garbage": bearerOf("not-a-token"), "other tenant": bearerOf(other.token), "wrong scheme": {"Authorization": "Bearxr " + e.token}} {
			code, body, h := get(t, srv.URL+path, "", hdr)
			if code != missing || strings.Contains(body, "Payroll") || strings.Contains(body, "VPN") || strings.Contains(body, "Staff Status") {
				t.Fatalf("%s %s: %d %s", name, path, code, body)
			}
			if h.Get("Cache-Control") != "no-store" {
				t.Fatalf("%s %s: a refusal must not be cacheable: %q", name, path, h.Get("Cache-Control"))
			}
		}
		// Any member reads it, a viewer included, and no shared cache may keep it.
		for who, tok := range map[string]string{"owner": e.token, "viewer": viewer} {
			code, body, h := get(t, srv.URL+path, "", bearerOf(tok))
			if code != 200 || !strings.Contains(body, "Payroll") || !strings.Contains(body, "VPN maintenance tonight") {
				t.Fatalf("%s %s: %d %s", who, path, code, body)
			}
			if h.Get("Cache-Control") != "private, no-store" || h.Get("Vary") != "Authorization" {
				t.Fatalf("%s %s: cache headers %v", who, path, h)
			}
		}
	}
	var p status.Page
	_, body, _ := get(t, srv.URL+"/status/"+slug+"/json", "", bearerOf(viewer))
	if err := json.Unmarshal([]byte(body), &p); err != nil || p.Title != "Staff Status" || len(p.Components) != 1 || len(p.Posts) != 1 || len(p.Components[0].Days) != 90 {
		t.Fatalf("%v %+v", err, p)
	}
}

func TestAMembersOnlyPageAnswersOnItsCustomDomainWith401ToEveryoneElse(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	srv := e.subServer(false, false, subKey)
	id, slug := e.privatePage()
	host := slug + ".staff.example"
	e.call("POST", "/api/v1/status-pages/"+id+"/domains", e.token, map[string]any{"hostname": host}, 201, nil)

	for name, hdr := range map[string]map[string]string{"anonymous": nil, "garbage": bearerOf("x"), "other tenant": bearerOf(other.token)} {
		code, body, h := get(t, srv.URL+"/", host, hdr)
		if code != 401 || h.Get("WWW-Authenticate") == "" || h.Get("Cache-Control") != "no-store" || strings.Contains(body, "Payroll") || strings.Contains(body, "Staff Status") {
			t.Fatalf("%s: %d %v %s", name, code, h, body)
		}
		if code, _, _ := get(t, srv.URL+"/json", host, hdr); code != 401 {
			t.Fatalf("%s json: %d", name, code)
		}
	}
	code, body, h := get(t, srv.URL+"/json", host, bearerOf(e.token))
	if code != 200 || !strings.Contains(body, "Payroll") || h.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("%d %v %s", code, h, body)
	}
	if code, body, _ := get(t, srv.URL+"/", host, bearerOf(e.token)); code != 200 || !strings.Contains(body, "VPN maintenance tonight") {
		t.Fatalf("html on the domain: %d", code)
	}
	// The members-only page is not on the slug route in this mode either, and an unknown host is not ours.
	if code, _, _ := get(t, srv.URL+"/status/"+slug, "", bearerOf(e.token)); code != 404 {
		t.Fatalf("slug route in multi-tenant mode: %d", code)
	}
}

func TestRevokedSessionsAndRemovedMembersLoseAMembersOnlyPage(t *testing.T) {
	e := newEnv(t)
	srv := e.subServer(true, false, subKey)
	_, slug := e.privatePage()
	uid, _, tok := e.newMember("responder")
	if code, _, _ := get(t, srv.URL+"/status/"+slug+"/json", "", bearerOf(tok)); code != 200 {
		t.Fatalf("member: %d", code)
	}
	e.call("DELETE", "/api/v1/members/"+uid, e.token, nil, 200, nil)
	// The session is still valid; the membership is what is gone.
	if code, _, _ := get(t, srv.URL+"/status/"+slug+"/json", "", bearerOf(tok)); code != 404 {
		t.Fatalf("removed member still reads it: %d", code)
	}

	_, _, tok2 := e.newMember("viewer")
	if code, _, _ := get(t, srv.URL+"/status/"+slug+"/json", "", bearerOf(tok2)); code != 200 {
		t.Fatalf("second member: %d", code)
	}
	e.call("POST", "/api/v1/auth/logout", tok2, nil, 204, nil)
	if code, _, _ := get(t, srv.URL+"/status/"+slug+"/json", "", bearerOf(tok2)); code != 404 {
		t.Fatalf("a signed-out session still reads it: %d", code)
	}
}

func TestSwitchingAPublicPageToMembersOnlyAndBack(t *testing.T) {
	e := newEnv(t)
	srv := e.subServer(true, false, subKey)
	id, slug := e.subPage(true, false)
	e.call("POST", "/api/v1/status-pages/"+id+"/components", e.token, map[string]any{"service_id": e.svc, "display_name": "Wiki"}, 201, nil)
	if code, body, h := get(t, srv.URL+"/status/"+slug, "", nil); code != 200 || !strings.Contains(body, "Wiki") || !strings.HasPrefix(h.Get("Cache-Control"), "public") {
		t.Fatalf("public by default: %d %v", code, h)
	}

	// A confirmed subscriber and a pending one, each with a queued message.
	for _, addr := range []string{"a@example.test", "b@example.test"} {
		postF(t, srv.URL+"/status/"+slug+"/subscribe", "", form("channel", "email", "address", addr), nil)
	}
	d := e.deliver(true, "https://od.test")
	if len(d) != 2 {
		t.Fatalf("%+v", d)
	}
	postF(t, link(t, d[0], srv.URL), "", nil, nil)
	e.call("POST", "/api/v1/status-pages/"+id+"/posts", e.token, map[string]any{"title": "Slow wiki"}, 201, nil)
	if e.queuedFor(id, "status_update") != 1 {
		t.Fatal("the update was not queued")
	}

	// Not without saying that the subscribers go.
	e.call("PATCH", "/api/v1/status-pages/"+id, e.token, map[string]any{"audience": "members"}, 409, nil)
	if code, _, _ := get(t, srv.URL+"/status/"+slug, "", nil); code != 200 || len(e.subscribers(id)) != 2 {
		t.Fatal("a refused switch changed something")
	}
	var out struct {
		Removed int `json:"subscribers_removed"`
	}
	e.call("PATCH", "/api/v1/status-pages/"+id, e.token, map[string]any{"audience": "members", "confirm_remove_subscribers": true}, 200, &out)
	if out.Removed != 2 || len(e.subscribers(id)) != 0 || e.queuedFor(id, "status_update") != 0 {
		t.Fatalf("removed %d, left %+v, queued %d", out.Removed, e.subscribers(id), e.queuedFor(id, "status_update"))
	}
	if d := e.deliver(true, "https://od.test"); len(d) != 0 {
		t.Fatalf("pending messages went out after the page became private: %+v", d)
	}
	if code, body, _ := get(t, srv.URL+"/status/"+slug, "", nil); code != 404 || strings.Contains(body, "Wiki") {
		t.Fatalf("anonymous after the switch: %d", code)
	}
	if code, _, _ := get(t, srv.URL+"/status/"+slug+"/json", "", bearerOf(e.token)); code != 200 {
		t.Fatalf("a member after the switch: %d", code)
	}
	// No way in through the subscription routes, and no way to switch the forms back on.
	if code, body, _ := postF(t, srv.URL+"/status/"+slug+"/subscribe", "", form("channel", "email", "address", "c@example.test"), nil); code == 200 && strings.Contains(body, "Check your inbox") || len(e.subscribers(id)) != 0 {
		t.Fatalf("subscribed to a members-only page: %d %s", code, body)
	}
	e.call("PUT", "/api/v1/status-pages/"+id+"/subscriptions", e.token, map[string]any{"email": true}, 409, nil)
	e.call("POST", "/api/v1/status-pages/"+id+"/posts", e.token, map[string]any{"title": "Still slow"}, 201, nil)
	if e.count(`SELECT count(*) FROM notification WHERE subscriber_id IS NOT NULL`) != 0 {
		t.Fatal("an update to a members-only page was queued for subscribers")
	}
	if e.count(`SELECT count(*) FROM audit_log WHERE subject = $1 AND action = 'status_page.audience'`, id) != 1 {
		t.Fatal("the change of audience was not audited")
	}

	// And back: the same address works for everyone again.
	e.call("PATCH", "/api/v1/status-pages/"+id, e.token, map[string]any{"audience": "public"}, 200, nil)
	if code, body, _ := get(t, srv.URL+"/status/"+slug, "", nil); code != 200 || !strings.Contains(body, "Wiki") {
		t.Fatalf("public again: %d", code)
	}
}

func TestTheDeliveryWorkerWritesNothingForAPageThatBecameMembersOnly(t *testing.T) {
	e := newEnv(t)
	srv := e.subServer(true, false, subKey)
	id, slug := e.subPage(true, false)
	postF(t, srv.URL+"/status/"+slug+"/subscribe", "", form("channel", "email", "address", "a@example.test"), nil)
	d := e.deliver(true, "https://od.test")
	if len(d) != 1 {
		t.Fatalf("%+v", d)
	}
	postF(t, link(t, d[0], srv.URL), "", nil, nil)
	e.call("POST", "/api/v1/status-pages/"+id+"/posts", e.token, map[string]any{"title": "Slow"}, 201, nil)
	if e.queuedFor(id, "status_update") != 1 {
		t.Fatal("setup: the update was not queued")
	}
	// A change made behind the API's back, so the subscriber and the queued update survive it.
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE status_page SET subscribe_email = false, audience = 'members' WHERE id = $1::uuid`, id); err != nil {
			t.Fatal(err)
		}
	})
	if d := e.deliver(true, "https://od.test"); len(d) != 0 {
		t.Fatalf("sent to a subscriber of a members-only page: %+v", d)
	}
	if e.count(`SELECT count(*) FROM notification n JOIN status_subscriber s ON s.id = n.subscriber_id WHERE s.page_id = $1::uuid AND n.state = 'cancelled' AND n.purpose = 'status_update'`, id) != 1 {
		t.Fatal("the queued message was not cancelled")
	}
	// Nor is a new update queued for them.
	e.call("POST", "/api/v1/status-pages/"+id+"/posts", e.token, map[string]any{"title": "Slower"}, 201, nil)
	if e.queuedFor(id, "status_update") != 1 {
		t.Fatalf("an update to a members-only page was queued: %d", e.queuedFor(id, "status_update"))
	}
}

func TestAMembersOnlyPageThatIsNotPublishedIsNotServed(t *testing.T) {
	e := newEnv(t)
	srv := e.subServer(true, false, subKey)
	id, slug := e.privatePage()
	e.call("POST", "/api/v1/status-pages/"+id+"/publish", e.token, map[string]any{"published": false}, 200, nil)
	if code, _, _ := get(t, srv.URL+"/status/"+slug+"/json", "", bearerOf(e.token)); code != 404 {
		t.Fatalf("%d", code)
	}
	_, _, viewer := e.newMember("viewer")
	e.call("GET", "/api/v1/status-pages/"+id+"/view", viewer, nil, 404, nil)
	var v struct {
		Preview bool `json:"preview"`
		Page    struct{ Title string }
	}
	e.call("GET", "/api/v1/status-pages/"+id+"/view", e.token, nil, 200, &v)
	if !v.Preview || v.Page.Title != "Staff Status" {
		t.Fatalf("%+v", v)
	}
}

func TestTheSignedInViewIsForMembersOfThatOrganizationOnly(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	id, _ := e.privatePage()
	_, _, viewer := e.newMember("viewer")
	var v struct {
		Preview  bool   `json:"preview"`
		Audience string `json:"audience"`
		Page     status.Page
	}
	e.call("GET", "/api/v1/status-pages/"+id+"/view", viewer, nil, 200, &v)
	if v.Preview || v.Audience != "members" || len(v.Page.Components) != 1 || v.Page.Components[0].Name != "Payroll" || len(v.Page.Posts) != 1 {
		t.Fatalf("%+v", v)
	}
	e.call("GET", "/api/v1/status-pages/"+id+"/view", "", nil, 401, nil)
	other.call("GET", "/api/v1/status-pages/"+id+"/view", other.token, nil, 404, nil)

	// A public page has its own address; its preview is for administrators.
	pub, _ := e.subPage(false, false)
	e.call("GET", "/api/v1/status-pages/"+pub+"/view", viewer, nil, 404, nil)
	e.call("GET", "/api/v1/status-pages/"+pub+"/view", e.token, nil, 200, &v)
	if !v.Preview || v.Audience != "public" {
		t.Fatalf("%+v", v)
	}
}

func TestChoosingTheAudienceNeedsAnAdministratorAndAValidValue(t *testing.T) {
	e := newEnv(t)
	id, _ := e.subPage(false, false)
	_, _, responder := e.newMember("responder")
	e.call("PATCH", "/api/v1/status-pages/"+id, responder, map[string]any{"audience": "members"}, 403, nil)
	e.call("PATCH", "/api/v1/status-pages/"+id, e.token, map[string]any{"audience": "everyone"}, 400, nil)
	e.call("PATCH", "/api/v1/status-pages/"+id, e.token, map[string]any{}, 400, nil)
	e.call("POST", "/api/v1/status-pages", e.token, map[string]any{"slug": uniq("x"), "title": "x", "audience": "secret"}, 400, nil)
	// Renaming alone leaves the audience as it was.
	e.call("PATCH", "/api/v1/status-pages/"+id, e.token, map[string]any{"audience": "members"}, 200, nil)
	e.call("PATCH", "/api/v1/status-pages/"+id, e.token, map[string]any{"title": "Renamed"}, 200, nil)

	var list struct {
		Pages []struct {
			ID            string `json:"id"`
			Title         string
			Audience      string `json:"audience"`
			AudienceCount int    `json:"audience_count"`
		} `json:"status_pages"`
	}
	e.call("GET", "/api/v1/status-pages", e.token, nil, 200, &list)
	members := e.count(`SELECT count(*) FROM membership WHERE org_id = $1::uuid`, e.org)
	found := false
	for _, p := range list.Pages {
		if p.ID == id {
			found = true
			if p.Title != "Renamed" || p.Audience != "members" || p.AudienceCount != members || members < 2 {
				t.Fatalf("%+v (members %d)", p, members)
			}
		}
	}
	if !found {
		t.Fatal("page missing from the list")
	}
}

func TestThePublicFunctionsCannotBeAskedForAnotherTenantsPage(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	id, _ := e.privatePage()
	ctx := context.Background()
	rows := func(tx tenancy.TenantTx) (n int) {
		r, err := tx.Query(ctx, `SELECT component FROM public_status('', '', $1::uuid)`, id)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		for r.Next() {
			n++
		}
		return
	}
	if err := other.store.InTenant(ctx, other.org, "", func(tx tenancy.TenantTx) error {
		if n := rows(tx); n != 0 {
			t.Fatalf("another tenant read %d rows of this page", n)
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM public_status_posts('', '', $1::uuid)`, id).Scan(&n); err != nil || n != 0 {
			t.Fatalf("posts: %d %v", n, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		if n := rows(tx); n != 1 {
			t.Fatalf("the owner's own page: %d rows", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Outside a tenant transaction the by-id path refuses outright instead of guessing an organization.
	pool := e.poolForStatus()
	if _, err := pool.Exec(ctx, `SELECT * FROM public_status('', '', $1::uuid)`, id); err == nil {
		t.Fatal("the by-id path ran with no organization set")
	}
}
