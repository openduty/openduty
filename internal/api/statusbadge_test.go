package api

import (
	"strings"
	"testing"
)

// Badges and the widget show only what the public page shows, and a page that is not public has none.
func TestStatusBadgesAndWidget(t *testing.T) {
	e := newEnv(t)
	srv, _ := newStatusServer(t, e, true)
	slug := strings.ToLower(strings.ReplaceAll(uniq("bd"), "_", "-"))
	var pg struct{ ID string }
	e.call("POST", "/api/v1/status-pages", e.token, map[string]any{"slug": slug, "title": "Acme Status", "published": false}, 201, &pg)
	e.call("POST", "/api/v1/status-pages/"+pg.ID+"/components", e.token, map[string]any{"service_id": e.svc, "display_name": "Web & API"}, 201, nil)
	base := srv.URL + "/status/" + slug
	paths := []string{"/badge.svg", "/uptime.svg", "/embed", "/widget.js", "/badge.svg?component=Web+%26+API"}

	// Unpublished: nothing, exactly like the page itself.
	for _, p := range paths {
		if code, _, _ := get(t, base+p, "", nil); code != 404 {
			t.Fatalf("unpublished %s: %d", p, code)
		}
	}
	e.call("POST", "/api/v1/status-pages/"+pg.ID+"/publish", e.token, map[string]any{"published": true}, 200, nil)

	code, svg, h := get(t, base+"/badge.svg", "", nil)
	if code != 200 || !strings.Contains(svg, "operational") || !strings.Contains(svg, `fill="#2a7"`) {
		t.Fatalf("%d %s", code, svg)
	}
	if h.Get("Content-Type") != "image/svg+xml; charset=utf-8" || !strings.Contains(h.Get("Cache-Control"), "public") || h.Get("ETag") == "" ||
		h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("headers: %v", h)
	}
	if code, _, _ := get(t, base+"/badge.svg", "", map[string]string{"If-None-Match": h.Get("ETag")}); code != 304 {
		t.Fatalf("etag: %d", code)
	}
	// One component, escaped; an unknown one is a 404 and its name is never echoed.
	code, svg, _ = get(t, base+"/badge.svg?component=Web+%26+API", "", nil)
	if code != 200 || !strings.Contains(svg, "Web &amp; API") || strings.Contains(svg, "Web & API") {
		t.Fatalf("%d %s", code, svg)
	}
	code, body, _ := get(t, base+"/badge.svg?component=%3Cscript%3Eevil", "", nil)
	if code != 404 || strings.Contains(body, "evil") {
		t.Fatalf("unknown component: %d %s", code, body)
	}
	// Caller options.
	_, svg, _ = get(t, base+"/badge.svg?label=%3Cb%3Eme%3C%2Fb%3E&style=flat-square", "", nil)
	if strings.Contains(svg, "<b>") || !strings.Contains(svg, "&lt;b&gt;me") || !strings.Contains(svg, `rx="0"`) {
		t.Fatalf("label/style: %s", svg)
	}
	// Uptime: a fresh page has no outage days.
	code, svg, _ = get(t, base+"/uptime.svg", "", nil)
	if code != 200 || !strings.Contains(svg, "uptime 90d") {
		t.Fatalf("uptime: %d %s", code, svg)
	}

	// An outage changes the colour and text, and no incident text reaches the badge.
	e.enqueue(map[string]any{"routing_key": e.svcTok, "event_action": "trigger", "dedup_key": "bd",
		"payload": map[string]any{"summary": "INTERNAL-BADGE-SECRET db-prod-9", "source": "s", "severity": "critical"}}, 202)
	for _, p := range []string{"/badge.svg", "/badge.svg?component=Web+%26+API", "/embed"} {
		_, out, _ := get(t, base+p, "", nil)
		if !strings.Contains(out, "major outage") || strings.Contains(out, "INTERNAL-BADGE-SECRET") || strings.Contains(out, "db-prod-9") {
			t.Fatalf("%s during an outage: %s", p, out)
		}
	}
	_, svg, _ = get(t, base+"/badge.svg", "", nil)
	if !strings.Contains(svg, `fill="#d33"`) {
		t.Fatalf("outage colour: %s", svg)
	}

	// The embed card is script-free, framable and links back to the page; the widget script is static.
	code, card, h := get(t, base+"/embed", "", nil)
	if code != 200 || !strings.Contains(card, `href="/status/`+slug+`"`) || strings.Contains(card, "<script") ||
		!strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors *") || strings.Contains(h.Get("X-Frame-Options"), "DENY") {
		t.Fatalf("embed: %d %v %s", code, h, card)
	}
	code, js, h := get(t, base+"/widget.js", "", nil)
	if code != 200 || !strings.Contains(h.Get("Content-Type"), "javascript") || !strings.Contains(js, "sandbox") || strings.Contains(js, slug) {
		t.Fatalf("widget: %d %v %s", code, h, js)
	}
}

func TestStatusBadgesAreAbsentForMembersOnlyPagesAndWorkOnCustomDomains(t *testing.T) {
	e := newEnv(t)
	srv := e.subServer(true, false, subKey)
	_, privSlug := e.privatePage()
	want, _, _ := get(t, srv.URL+"/status/nope-"+privSlug+"/badge.svg", "", nil)
	for _, p := range []string{"/badge.svg", "/uptime.svg", "/embed", "/widget.js"} {
		code, body, _ := get(t, srv.URL+"/status/"+privSlug+p, "", bearerOf(e.token)) // even a member's token does not open one
		if code != want || strings.Contains(body, "Payroll") || strings.Contains(body, "Staff Status") {
			t.Fatalf("members-only %s: %d (missing is %d) %s", p, code, want, body)
		}
	}

	// A public page on its own domain: badges at the domain's root paths.
	multi := e.subServer(false, false, subKey) // with a session store, so a members-only page could be served if the badge path let it
	slug := strings.ToLower(strings.ReplaceAll(uniq("bdh"), "_", "-"))
	host := slug + ".status.example"
	var pg struct{ ID string }
	e.call("POST", "/api/v1/status-pages", e.token, map[string]any{"slug": slug, "title": "Domain Status", "published": true}, 201, &pg)
	e.call("POST", "/api/v1/status-pages/"+pg.ID+"/components", e.token, map[string]any{"service_id": e.svc, "display_name": "API"}, 201, nil)
	e.call("POST", "/api/v1/status-pages/"+pg.ID+"/domains", e.token, map[string]any{"hostname": host}, 201, nil)
	code, svg, _ := get(t, multi.URL+"/badge.svg", host, nil)
	if code != 200 || !strings.Contains(svg, "operational") {
		t.Fatalf("badge on the domain: %d %s", code, svg)
	}
	if code, card, _ := get(t, multi.URL+"/embed", host, nil); code != 200 || !strings.Contains(card, `href="/"`) {
		t.Fatalf("embed on the domain: %d %s", code, card)
	}
	if code, _, _ := get(t, multi.URL+"/uptime.svg?component=nope", host, nil); code != 404 {
		t.Fatalf("unknown component on the domain: %d", code)
	}
	// Not the slug route in multi-tenant mode, and not on an unknown host.
	if code, _, _ := get(t, multi.URL+"/status/"+slug+"/badge.svg", "", nil); code != 404 {
		t.Fatalf("slug badge in multi-tenant mode: %d", code)
	}
	if code, _, _ := get(t, multi.URL+"/badge.svg", "other.example", nil); code != 404 {
		t.Fatalf("unknown host: %d", code)
	}

	// A members-only page on its own domain has no badge either.
	pid, _ := e.privatePage()
	phost := "priv-" + slug + ".status.example"
	e.call("POST", "/api/v1/status-pages/"+pid+"/domains", e.token, map[string]any{"hostname": phost}, 201, nil)
	for _, p := range []string{"/badge.svg", "/embed", "/widget.js"} {
		if code, body, _ := get(t, multi.URL+p, phost, bearerOf(e.token)); code != 404 || strings.Contains(body, "Payroll") {
			t.Fatalf("members-only domain %s: %d %s", p, code, body)
		}
	}
}
