package api

import (
	"context"
	rssxml "encoding/xml"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestStatusComponentDeliveryRSSAndRetry(t *testing.T) {
	e := newEnv(t)
	srv := e.subServer(true, false, subKey)
	page, slug := e.subPage(true, false)
	base := "/api/v1/status-pages/" + page
	public := srv.URL + "/status/" + slug
	second, _ := e.newService(uniq("other"))
	add := func(service, name string) string {
		e.call("POST", base+"/components", e.token, map[string]any{"service_id": service, "display_name": name}, 201, nil)
		var key string
		e.ownerExec(func(c *pgx.Conn) {
			if err := c.QueryRow(context.Background(), "SELECT subscription_key FROM status_page_component WHERE page_id=$1 AND service_id=$2", page, service).Scan(&key); err != nil {
				t.Fatal(err)
			}
		})
		return key
	}
	a, b := add(e.svc, "Checkout"), add(second, "Search")
	if _, body, _ := get(t, public, "", nil); !strings.Contains(body, "application/rss+xml") || !strings.Contains(body, a) || strings.Contains(body, e.svc) {
		t.Fatalf("public components: %s", body)
	}
	subscribe := func(key string) int {
		code, _, _ := postF(t, public+"/subscribe", "", form("channel", "email", "address", "one@example.test", "component", key), nil)
		return code
	}
	if subscribe("not-on-this-page") != 400 || subscribe(a) != 200 {
		t.Fatal("component validation")
	}
	d := e.deliver(true, "https://od.test")
	if len(d) != 1 {
		t.Fatalf("confirmations: %d", len(d))
	}
	if code, _, _ := postF(t, link(t, d[0], srv.URL), "", form(), nil); code != 200 {
		t.Fatal("confirmation failed")
	}
	e.seedSubscriber(page, "email", "all@example.test", true)
	post := func(title string, keys ...string) string {
		var result struct{ ID string }
		e.call("POST", base+"/posts", e.token, map[string]any{"title": title, "components": keys, "body": "Details <b> & notes"}, 201, &result)
		return result.ID
	}
	e.call("POST", base+"/posts", e.token, map[string]any{"title": "wrong", "components": []string{e.svc}}, 400, nil)
	post("Search delayed", b)
	if n := e.queuedFor(page, "status_update"); n != 1 {
		t.Fatalf("nonmatching: %d", n)
	}
	post("Global update")
	id := post("Checkout & API", a)
	if n := e.queuedFor(page, "status_update"); n != 5 {
		t.Fatalf("expected 1 + 2 + 2 deliveries, got %d", n)
	}
	host := slug + ".status.example"
	e.call("POST", base+"/domains", e.token, map[string]any{"hostname": host}, 201, nil)
	if code, body, _ := get(t, srv.URL+"/rss", host, nil); code != 200 || !strings.Contains(body, "https://"+host+"</link>") || !strings.Contains(body, "Search delayed") {
		t.Fatal("missing custom domain feed")
	}
	feed := public + "/rss?component=" + a
	code, body, h := get(t, feed, "", nil)
	var parsed struct {
		Titles []string `xml:"channel>item>title"`
	}
	if code != 200 || !strings.Contains(h.Get("Content-Type"), "application/rss+xml") || rssxml.Unmarshal([]byte(body), &parsed) != nil || len(parsed.Titles) != 2 || !strings.Contains(body, "Checkout &amp; API") || strings.Contains(body, "Search delayed") || strings.Contains(body, "example.test") {
		t.Fatalf("rss %d: %s", code, body)
	}
	if code, _, _ := get(t, feed, "", map[string]string{"If-None-Match": h.Get("ETag")}); code != http.StatusNotModified {
		t.Fatalf("cache: %d", code)
	}
	if code, _, _ := get(t, public+"/rss?component=bogus", "", nil); code != 404 {
		t.Fatalf("invalid feed: %d", code)
	}
	e.ownerExec(func(c *pgx.Conn) {
		_, err := c.Exec(context.Background(), `UPDATE notification SET state='failed',attempts=max_attempts WHERE subscriber_id IN (SELECT id FROM status_subscriber WHERE page_id=$1 AND address='one@example.test') AND purpose='status_update'`, page)
		if err != nil {
			t.Fatal(err)
		}
	})
	retry := base + "/posts/" + id + "/retry"
	_, responder := e.newResponder()
	e.call("POST", retry, responder, nil, 403, nil)
	var out struct{ Retried int }
	e.call("POST", retry, e.token, nil, 200, &out)
	if out.Retried != 1 {
		t.Errorf("retried %d", out.Retried)
	}
	e.call("POST", retry, e.token, nil, 200, &out)
	if out.Retried != 0 {
		t.Fatal("replayed pending message")
	}
	e.call("PATCH", base+"/posts/"+id, e.token, map[string]any{"state": "resolved"}, 200, nil)
	if n := e.queuedFor(page, "status_update"); n != 7 {
		t.Fatalf("stage lost filters: %d", n)
	}
	e.call("PATCH", base, e.token, map[string]any{"audience": "members", "confirm_remove_subscribers": true}, 200, nil)
	if code, _, _ := get(t, public+"/rss", "", nil); code != 404 {
		t.Fatalf("private RSS: %d", code)
	}
}

func TestStatusHookSubscriptionConsentAndPrivacy(t *testing.T) {
	e := newEnv(t)
	srv := e.subServer(true, false, subKey)
	page, slug := e.subPage(false, false)
	base := "/api/v1/status-pages/" + page
	ep := srv.URL + "/status/" + slug + "/subscribe"
	ask := func(ch, addr string) int {
		code, _, _ := postF(t, ep, "", form("channel", ch, "address", addr), nil)
		return code
	}
	hook := "https://receiver.example.test/SecretPath?access=AbC"
	if ask("webhook", hook) != 404 {
		t.Fatal("disabled webhook")
	}
	e.call("PUT", base+"/subscriptions", e.token, map[string]any{"webhook": true, "slack": true}, 200, nil)
	if ask("webhook", "http://example.test") != 400 || ask("webhook", "https://127.0.0.1/") != 400 || ask("slack", hook) != 400 {
		t.Fatal("unsafe endpoint accepted")
	}
	if ask("slack", "https://hooks.slack.com/services/T111/B222/SecretToken") != 200 || ask("webhook", hook) != 200 || ask("webhook", hook) != 200 {
		t.Fatal("valid hook rejected")
	}
	if n := e.queuedFor(page, "status_confirm"); n != 3 {
		t.Fatalf("confirmations: %d", n)
	}
	e.call("POST", base+"/posts", e.token, map[string]any{"title": "Notice"}, 201, nil)
	if e.queuedFor(page, "status_update") != 0 {
		t.Fatal("unconfirmed hook got an update")
	}
	var out struct {
		Subscribers []struct{ ID, Address string }
	}
	e.call("GET", base+"/subscribers", e.token, nil, 200, &out)
	if len(out.Subscribers) != 2 {
		t.Fatalf("subscribers: %d", len(out.Subscribers))
	}
	for _, s := range out.Subscribers {
		if !strings.HasPrefix(s.Address, "Endpoint ") {
			t.Fatal("destination exposed")
		}
		e.call("DELETE", base+"/subscribers/"+s.ID, e.token, nil, 200, nil)
	}
}
