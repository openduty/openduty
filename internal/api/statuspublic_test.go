package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/notify"
	"github.com/openduty/openduty/internal/status"
	"github.com/openduty/openduty/internal/subtoken"
	"github.com/openduty/openduty/internal/tenancy"
)

const subKey = "api-subscriber-test-secret"

type subFake struct {
	mu  sync.Mutex
	got []notify.Delivery
}

func (f *subFake) Kind() string { return "x" }
func (f *subFake) Send(_ context.Context, d notify.Delivery) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, d)
	return "r", nil
}

func (e *env) subServer(single, trustProxy bool, secret string) *httptest.Server {
	e.t.Helper()
	// Limits are counted in the database and the test database outlives each test, so start clean.
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `DELETE FROM status_subscribe_attempt`); err != nil {
			e.t.Fatal(err)
		}
	})
	mux := http.NewServeMux()
	st := &status.Server{Pool: e.poolForStatus(), SingleOrg: single, Store: e.store, Secret: []byte(secret), TrustProxy: trustProxy}
	st.Routes(mux)
	srv := httptest.NewServer(st.HostHandler(mux, "primary.example"))
	e.t.Cleanup(srv.Close)
	return srv
}

// subPage makes a published page with the given subscription forms on.
func (e *env) subPage(email, sms bool) (id, slug string) {
	e.t.Helper()
	slug = strings.ToLower(strings.ReplaceAll(uniq("sp"), "_", "-"))
	var pg struct{ ID string }
	e.call("POST", "/api/v1/status-pages", e.token, map[string]any{"slug": slug, "title": "Acme Status", "published": true}, 201, &pg)
	e.call("PUT", "/api/v1/status-pages/"+pg.ID+"/subscriptions", e.token, map[string]any{"email": email, "sms": sms}, 200, nil)
	return pg.ID, slug
}

func form(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	return v
}

func postF(t *testing.T, rawurl, host string, v url.Values, hdr map[string]string) (int, string, http.Header) {
	return postFRaw(t, rawurl, host, v, hdr)
}

func postFRaw(t *testing.T, rawurl, host string, v url.Values, hdr map[string]string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest("POST", rawurl, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if host != "" {
		req.Host = host
	}
	for k, x := range hdr {
		req.Header.Set(k, x)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

type subRow struct {
	Channel, Address string
	Confirmed        bool
}

func (e *env) subscribers(pageID string) (out []subRow) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		rows, err := c.Query(context.Background(), `SELECT channel, address, confirmed_at IS NOT NULL FROM status_subscriber WHERE page_id = $1::uuid ORDER BY address`, pageID)
		if err != nil {
			e.t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var r subRow
			if err := rows.Scan(&r.Channel, &r.Address, &r.Confirmed); err != nil {
				e.t.Fatal(err)
			}
			out = append(out, r)
		}
	})
	return
}

func (e *env) queuedFor(pageID, purpose string) (n int) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT count(*) FROM notification n JOIN status_subscriber s ON s.id = n.subscriber_id WHERE s.page_id = $1::uuid AND n.purpose = $2`, pageID, purpose).Scan(&n)
	})
	return
}

// deliver runs the real delivery worker over everything queued and returns what it sent.
func (e *env) deliver(single bool, base string) []notify.Delivery {
	e.t.Helper()
	f := &subFake{}
	w := &notify.Worker{ID: "sub", Store: e.store, ClaimPool: e.claim, Notifiers: map[string]notify.Notifier{"email": f, "sms": f},
		Cfg: notify.Config{BaseURL: base, Signer: ackurl.Signer{Secret: []byte(subKey)}, StatusSingleOrg: single}}
	if _, err := w.RunOnce(context.Background()); err != nil {
		e.t.Fatal(err)
	}
	return f.got
}

var linkRe = regexp.MustCompile(`https?://[^\s]+/(confirm|unsubscribe)/([A-Za-z0-9._-]+)`)

// link pulls the confirm or unsubscribe address out of a delivered message, relative to the test server.
func link(t *testing.T, d notify.Delivery, srvURL string) string {
	t.Helper()
	m := linkRe.FindString(d.Message.Body)
	if m == "" {
		t.Fatalf("no link in %q", d.Message.Body)
	}
	u, _ := url.Parse(m)
	return srvURL + u.Path
}

func TestSubscribeConfirmReceiveAndUnsubscribe(t *testing.T) {
	e := newEnv(t)
	srv := e.subServer(true, false, subKey)
	pageID, slug := e.subPage(true, false)

	code, page, _ := get(t, srv.URL+"/status/"+slug, "", nil)
	if code != 200 || !strings.Contains(page, `action="/status/`+slug+`/subscribe"`) || !strings.Contains(page, `name="address"`) || strings.Contains(page, ">SMS<") {
		t.Fatalf("an email-only page offers an email form: %d\n%s", code, page)
	}

	// 1. Ask to subscribe. The address is normalised and the subscription waits for confirmation.
	code, body, hdr := postF(t, srv.URL+"/status/"+slug+"/subscribe", "", form("channel", "email", "address", "  Ann@Example.TEST "), nil)
	if code != 200 || !strings.Contains(body, "Check your inbox") || hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s %v", code, body, hdr)
	}
	if s := e.subscribers(pageID); len(s) != 1 || s[0] != (subRow{"email", "ann@example.test", false}) {
		t.Fatalf("%+v", s)
	}
	d := e.deliver(true, "https://od.test")
	if len(d) != 1 || d[0].Address != "ann@example.test" || !strings.Contains(d[0].Message.Subject, "Confirm your subscription to Acme Status") {
		t.Fatalf("%+v", d)
	}
	confirm := link(t, d[0], srv.URL)

	// 2. Opening the link (as a mail scanner does) confirms nothing; pressing the button does.
	code, body, _ = get(t, confirm, "", nil)
	if code != 200 || !strings.Contains(body, "<button") || e.subscribers(pageID)[0].Confirmed {
		t.Fatalf("a GET must not confirm: %d %s", code, body)
	}
	code, body, _ = postF(t, confirm, "", nil, nil)
	if code != 200 || !strings.Contains(body, "You are subscribed") || !e.subscribers(pageID)[0].Confirmed {
		t.Fatalf("%d %s", code, body)
	}
	if code, _, _ = postF(t, confirm, "", nil, nil); code != 200 {
		t.Fatalf("confirming twice: %d", code)
	}

	// 3. A new update reaches the confirmed subscriber, with a way out.
	var post struct{ ID string }
	e.call("POST", "/api/v1/status-pages/"+pageID+"/posts", e.token, map[string]any{"title": "Database slow", "body": "We are looking into it."}, 201, &post)
	d = e.deliver(true, "https://od.test")
	if len(d) != 1 || !strings.Contains(d[0].Message.Subject, "Database slow (Investigating)") || !strings.Contains(d[0].Message.Body, "We are looking into it.") {
		t.Fatalf("%+v", d)
	}
	if d[0].Message.UnsubscribeURL == "" {
		t.Fatal("every update must carry an unsubscribe address")
	}
	unsub := link(t, d[0], srv.URL)

	// 4. Unsubscribing: the link alone does nothing; a one-click POST from a mail client does it.
	if _, body, _ = get(t, unsub, "", nil); !strings.Contains(body, "<button") || len(e.subscribers(pageID)) != 1 {
		t.Fatalf("a GET must not unsubscribe: %s", body)
	}
	code, body, _ = postF(t, unsub, "", form("List-Unsubscribe", "One-Click"), nil)
	if code != 200 || !strings.Contains(body, "You are unsubscribed") || len(e.subscribers(pageID)) != 0 {
		t.Fatalf("%d %s", code, body)
	}
	if code, _, _ = postF(t, unsub, "", nil, nil); code != 200 {
		t.Fatalf("unsubscribing twice: %d", code)
	}
	e.call("POST", "/api/v1/status-pages/"+pageID+"/posts", e.token, map[string]any{"title": "Fixed", "state": "resolved"}, 201, nil)
	if d := e.deliver(true, "https://od.test"); len(d) != 0 {
		t.Fatalf("an unsubscribed address was written to: %+v", d)
	}
}

func TestTheSubscribeFormAppearsOnlyWhenSubscribingWorks(t *testing.T) {
	e := newEnv(t)
	srv := e.subServer(true, false, subKey)
	noKey := e.subServer(true, false, "")
	id, slug := e.subPage(false, false)
	has := func(base, slug string) bool {
		_, b, _ := get(t, base+"/status/"+slug, "", nil)
		return strings.Contains(b, `name="address"`)
	}
	if has(srv.URL, slug) {
		t.Fatal("a form is shown although the page does not offer subscriptions")
	}
	e.call("PUT", "/api/v1/status-pages/"+id+"/subscriptions", e.token, map[string]any{"email": true}, 200, nil)
	if !has(srv.URL, slug) {
		t.Fatal("no form although email is on")
	}
	if has(noKey.URL, slug) {
		t.Fatal("a form is shown although links cannot be signed (no signing secret)")
	}
	if code, _, _ := postF(t, noKey.URL+"/status/"+slug+"/subscribe", "", form("channel", "email", "address", "a@example.test"), nil); code != 503 {
		t.Fatalf("subscribing without a signing secret: %d", code)
	}
	if len(e.subscribers(id)) != 0 {
		t.Fatal("a subscriber was stored without a signing secret")
	}
	// Both channels: a chooser; SMS alone: a hidden channel.
	e.call("PUT", "/api/v1/status-pages/"+id+"/subscriptions", e.token, map[string]any{"sms": true}, 200, nil)
	if _, b, _ := get(t, srv.URL+"/status/"+slug, "", nil); !strings.Contains(b, `<option value="sms">`) || !strings.Contains(b, `<option value="email">`) {
		t.Fatal("no chooser although both are on")
	}
	e.call("PUT", "/api/v1/status-pages/"+id+"/subscriptions", e.token, map[string]any{"email": false}, 200, nil)
	if _, b, _ := get(t, srv.URL+"/status/"+slug, "", nil); !strings.Contains(b, `value="sms"`) || strings.Contains(b, `value="email"`) {
		t.Fatal("SMS-only page")
	}
	// The JSON feed never mentions it.
	if _, b, _ := get(t, srv.URL+"/status/"+slug+"/json", "", nil); strings.Contains(strings.ToLower(b), "subscri") {
		t.Fatalf("%s", b)
	}
	// An unpublished page shows nothing and takes no subscriptions.
	e.call("POST", "/api/v1/status-pages/"+id+"/publish", e.token, map[string]any{"published": false}, 200, nil)
	if code, _, _ := postF(t, srv.URL+"/status/"+slug+"/subscribe", "", form("channel", "sms", "address", "+15551234567"), nil); code != 404 {
		t.Fatalf("unpublished page: %d", code)
	}
}

func TestSubscribeRejectsBadInputAndGivesNothingAwayAboutWhoIsSubscribed(t *testing.T) {
	e := newEnv(t)
	srv := e.subServer(true, true, subKey) // behind a proxy, so each request below can come from its own client
	pageID, slug := e.subPage(true, true)
	ep := srv.URL + "/status/" + slug + "/subscribe"
	client := 0
	postF := func(t *testing.T, u, host string, v url.Values, hdr map[string]string) (int, string, http.Header) {
		client++
		h := map[string]string{"X-Forwarded-For": fmt.Sprintf("192.0.2.%d", client)}
		for k, x := range hdr {
			h[k] = x
		}
		return postFRaw(t, u, host, v, h)
	}
	for name, v := range map[string]url.Values{
		"no channel":        form("address", "a@example.test"),
		"unknown channel":   form("channel", "fax", "address", "a@example.test"),
		"empty email":       form("channel", "email", "address", ""),
		"no at":             form("channel", "email", "address", "example.test"),
		"no domain dot":     form("channel", "email", "address", "a@example"),
		"space":             form("channel", "email", "address", "a b@example.test"),
		"two addresses":     form("channel", "email", "address", "a@example.test,b@example.test"),
		"angle brackets":    form("channel", "email", "address", "<a@example.test>"),
		"too long":          form("channel", "email", "address", strings.Repeat("a", 250)+"@example.test"),
		"phone without +":   form("channel", "sms", "address", "5551234567"),
		"phone leading 0":   form("channel", "sms", "address", "+0551234567"),
		"phone too short":   form("channel", "sms", "address", "+12345"),
		"phone too long":    form("channel", "sms", "address", "+1234567890123456"),
		"phone with letter": form("channel", "sms", "address", "+1555123456a"),
		"an email on sms":   form("channel", "sms", "address", "a@example.test"),
	} {
		if code, _, _ := postF(t, ep, "", v, nil); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if len(e.subscribers(pageID)) != 0 {
		t.Fatal("something invalid was stored")
	}
	if code, _, _ := postF(t, srv.URL+"/status/no-such-page/subscribe", "", form("channel", "email", "address", "a@example.test"), nil); code != 404 {
		t.Fatalf("unknown page: %d", code)
	}
	// Past a few KiB the request is refused outright.
	if code, _, _ := postF(t, ep, "", form("channel", "email", "address", "a@example.test", "pad", strings.Repeat("x", 6000)), nil); code != 400 {
		t.Fatalf("oversized body: %d", code)
	}
	// A phone number is tidied; the answer for a new address and one already subscribed is the same.
	code1, body1, _ := postF(t, ep, "", form("channel", "sms", "address", "+1 (555) 123-4567"), nil)
	if s := e.subscribers(pageID); code1 != 200 || len(s) != 1 || s[0].Address != "+15551234567" {
		t.Fatalf("%d %+v", code1, s)
	}
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE status_subscriber SET confirmed_at = now() WHERE page_id = $1::uuid`, pageID); err != nil {
			t.Fatal(err)
		}
	})
	before := e.queuedFor(pageID, "status_confirm")
	code2, body2, _ := postF(t, ep, "", form("channel", "sms", "address", "+15551234567"), nil)
	if code1 != code2 || body1 != body2 {
		t.Fatalf("an address that is already subscribed answers differently:\n%d %q\n%d %q", code1, body1, code2, body2)
	}
	if e.queuedFor(pageID, "status_confirm") != before {
		t.Fatal("a confirmed subscriber was sent another confirmation")
	}
	// The hidden field only bots fill in: same answer, nothing stored or sent.
	pre := len(e.subscribers(pageID))
	code3, body3, _ := postF(t, ep, "", form("channel", "email", "address", "bot@example.test", "website", "http://spam.example"), nil)
	if code3 != 200 || !strings.Contains(body3, "Check your inbox") || len(e.subscribers(pageID)) != pre {
		t.Fatalf("honeypot: %d", code3)
	}
}

func TestSubscribeLimitsClientsAddressesAndPages(t *testing.T) {
	e := newEnv(t)
	srv := e.subServer(true, true, subKey) // behind a proxy that sets X-Forwarded-For
	plain := e.subServer(true, false, subKey)
	pageID, slug := e.subPage(true, true)
	sub := func(base, addr, ip string) int {
		hdr := map[string]string{}
		if ip != "" {
			hdr["X-Forwarded-For"] = ip
		}
		c, _, h := postF(t, base+"/status/"+slug+"/subscribe", "", form("channel", "email", "address", addr), hdr)
		if c == 429 && h.Get("Retry-After") == "" {
			t.Error("a refusal for rate must say when to come back")
		}
		return c
	}
	n := 0
	fresh := func() string { n++; return fmt.Sprintf("user%d@example.test", n) }

	// Per client: ten requests an hour, counted whatever their outcome (a bad address counts too).
	for i := 0; i < 5; i++ {
		if c := sub(srv.URL, fresh(), "198.51.100.7"); c != 200 {
			t.Fatalf("request %d: %d", i, c)
		}
	}
	for i := 0; i < 5; i++ {
		if c, _, _ := postF(t, srv.URL+"/status/"+slug+"/subscribe", "", form("channel", "email", "address", "not-an-address"), map[string]string{"X-Forwarded-For": "198.51.100.7"}); c != 400 {
			t.Fatalf("bad address %d: %d", i, c)
		}
	}
	if c := sub(srv.URL, fresh(), "198.51.100.7"); c != 429 {
		t.Fatalf("the eleventh request from one client: %d", c)
	}
	if c := sub(srv.URL, fresh(), "198.51.100.8"); c != 200 {
		t.Fatalf("a different client is not affected: %d", c)
	}
	// The proxy's own entry is the one that counts: a client cannot dodge the limit by adding addresses.
	if c := sub(srv.URL, fresh(), "203.0.113.50, 198.51.100.7"); c != 429 {
		t.Fatalf("spoofed X-Forwarded-For prefix: %d", c)
	}
	// Without a trusted proxy, X-Forwarded-For is ignored altogether (everyone here is 127.0.0.1).
	for i := 0; i < 10; i++ {
		sub(plain.URL, fresh(), fmt.Sprintf("192.0.2.%d", i))
	}
	if c := sub(plain.URL, fresh(), "192.0.2.200"); c != 429 {
		t.Fatalf("X-Forwarded-For was believed without a trusted proxy: %d", c)
	}
	// IPv6 clients are counted by /64.
	for i := 0; i < 10; i++ {
		sub(srv.URL, fresh(), fmt.Sprintf("2001:db8:1:2::%x", i+1))
	}
	if c := sub(srv.URL, fresh(), "2001:db8:1:2:ffff::1"); c != 429 {
		t.Fatalf("one /64, many addresses: %d", c)
	}
	if c := sub(srv.URL, fresh(), "2001:db8:1:3::1"); c != 200 {
		t.Fatalf("another /64: %d", c)
	}

	// Per address: three confirmation messages a day, however many clients ask.
	target := "victim@example.test"
	for i := 0; i < 3; i++ {
		if c := sub(srv.URL, target, fmt.Sprintf("203.0.113.%d", 100+i)); c != 200 {
			t.Fatalf("send %d: %d", i, c)
		}
	}
	if c := sub(srv.URL, target, "203.0.113.110"); c != 429 {
		t.Fatalf("a fourth confirmation to one address: %d", c)
	}
	var toVictim int
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT count(*) FROM notification n JOIN status_subscriber s ON s.id = n.subscriber_id WHERE s.address = $1 AND n.org_id = $2::uuid`, target, e.org).Scan(&toVictim)
	})
	if toVictim != 3 {
		t.Fatalf("%d confirmations queued for one address", toVictim)
	}
	if len(e.subscribersWhere(pageID, target)) != 1 {
		t.Fatal("resending created a second subscriber row")
	}

	// Per page, per day: 300 emails and 30 SMS. Seeded here as if already sent.
	seed := func(channel string, count int) {
		e.ownerExec(func(c *pgx.Conn) {
			if _, err := c.Exec(context.Background(), `INSERT INTO status_subscribe_attempt (org_id, page_id, ip_hash, addr_hash, channel, sent)
			    SELECT $1::uuid, $2::uuid, sha256(('seed'||g)::bytea), sha256(('seedaddr'||g)::bytea), $3, true FROM generate_series(1, $4) g`, e.org, pageID, channel, count); err != nil {
				t.Fatal(err)
			}
		})
	}
	var already int
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT count(*) FROM status_subscribe_attempt WHERE page_id = $1::uuid AND channel = 'email' AND sent`, pageID).Scan(&already)
	})
	seed("email", 299-already)
	if c := sub(srv.URL, fresh(), "203.0.113.120"); c != 200 {
		t.Fatalf("the 300th confirmation of the day: %d", c)
	}
	if c := sub(srv.URL, fresh(), "203.0.113.121"); c != 429 {
		t.Fatalf("the 301st confirmation of the day: %d", c)
	}
	seed("sms", 29)
	smsSub := func(num string) int {
		c, _, _ := postF(t, srv.URL+"/status/"+slug+"/subscribe", "", form("channel", "sms", "address", num), map[string]string{"X-Forwarded-For": "203.0.113.130"})
		return c
	}
	if c := smsSub("+15550000001"); c != 200 {
		t.Fatalf("the 30th text of the day: %d", c)
	}
	if c := smsSub("+15550000002"); c != 429 {
		t.Fatalf("the 31st text of the day: %d (texts cost money)", c)
	}

	// Per page: 5000 subscribers at most. Someone already subscribed still gets the usual answer.
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `INSERT INTO status_subscriber (org_id, page_id, channel, address, confirmed_at)
		    SELECT $1::uuid, $2::uuid, 'email', 'bulk'||g||'@example.test', now() FROM generate_series(1, 5000) g ON CONFLICT DO NOTHING`, e.org, pageID); err != nil {
			t.Fatal(err)
		}
		_, _ = c.Exec(context.Background(), `DELETE FROM status_subscribe_attempt WHERE page_id = $1::uuid`, pageID)
	})
	if c := sub(srv.URL, "one-too-many@example.test", "203.0.113.140"); c != 429 {
		t.Fatalf("subscriber 5001: %d", c)
	}
	if c := sub(srv.URL, "bulk7@example.test", "203.0.113.141"); c != 200 {
		t.Fatalf("an existing subscriber at the cap: %d", c)
	}
}

func (e *env) subscribersWhere(pageID, addr string) (out []subRow) {
	for _, s := range e.subscribers(pageID) {
		if s.Address == addr {
			out = append(out, s)
		}
	}
	return
}

func TestLimitsForgetAfterTheirWindowAndStoreNoRawAddresses(t *testing.T) {
	e := newEnv(t)
	srv := e.subServer(true, true, subKey)
	pageID, slug := e.subPage(true, false)
	ep := srv.URL + "/status/" + slug + "/subscribe"
	hdr := map[string]string{"X-Forwarded-For": "198.51.100.77"}
	for i := 0; i < 10; i++ {
		postF(t, ep, "", form("channel", "email", "address", fmt.Sprintf("w%d@example.test", i)), hdr)
	}
	if c, _, _ := postF(t, ep, "", form("channel", "email", "address", "late@example.test"), hdr); c != 429 {
		t.Fatalf("%d", c)
	}
	// What is kept are keyed hashes, never the address or the client.
	e.ownerExec(func(c *pgx.Conn) {
		var n, short int
		_ = c.QueryRow(context.Background(), `SELECT count(*), count(*) FILTER (WHERE length(ip_hash) <> 32 OR length(addr_hash) <> 32 OR encode(ip_hash,'escape') LIKE '%198.51.100.77%' OR encode(addr_hash,'escape') LIKE '%example.test%')
		    FROM status_subscribe_attempt WHERE page_id = $1::uuid`, pageID).Scan(&n, &short)
		if n == 0 || short != 0 {
			t.Fatalf("attempt log: %d rows, %d not hashed", n, short)
		}
		// An hour later the client may try again; attempts older than two days are dropped.
		if _, err := c.Exec(context.Background(), `UPDATE status_subscribe_attempt SET ts = now() - interval '61 minutes' WHERE page_id = $1::uuid`, pageID); err != nil {
			t.Fatal(err)
		}
	})
	if c, _, _ := postF(t, ep, "", form("channel", "email", "address", "late@example.test"), hdr); c != 200 {
		t.Fatalf("after the hour: %d", c)
	}
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE status_subscribe_attempt SET ts = now() - interval '3 days' WHERE page_id = $1::uuid`, pageID); err != nil {
			t.Fatal(err)
		}
	})
	postF(t, ep, "", form("channel", "email", "address", "later@example.test"), hdr)
	e.ownerExec(func(c *pgx.Conn) {
		var old int
		_ = c.QueryRow(context.Background(), `SELECT count(*) FROM status_subscribe_attempt WHERE ts < now() - interval '2 days'`).Scan(&old)
		if old != 0 {
			t.Fatalf("%d attempts older than two days were kept", old)
		}
	})
	// The app role cannot read the log at all.
	if err := e.store.InTenant(context.Background(), e.org, "", func(tx tenancyTx) error {
		var n int
		if err := tx.QueryRow(context.Background(), `SELECT count(*) FROM status_subscribe_attempt`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("the app role can read %d attempt rows", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLinksAreBoundToPurposeSubscriberAndPage(t *testing.T) {
	e := newEnv(t)
	srv := e.subServer(true, false, subKey)
	pageID, slug := e.subPage(true, false)
	otherID, otherSlug := e.subPage(true, false)
	postF(t, srv.URL+"/status/"+slug+"/subscribe", "", form("channel", "email", "address", "ann@example.test"), nil)
	d := e.deliver(true, "https://od.test")
	confirm := link(t, d[0], srv.URL)
	token := confirm[strings.LastIndex(confirm, "/")+1:]
	base := srv.URL + "/status/" + slug

	// A confirm link cannot unsubscribe, nor can junk do anything.
	for _, bad := range []string{base + "/unsubscribe/" + token, base + "/confirm/junk", base + "/confirm/" + token[:len(token)-2], base + "/unsubscribe/" + strings.Repeat("a", 59)} {
		if c, _, _ := postF(t, bad, "", nil, nil); c != 404 {
			t.Errorf("%s: %d", bad, c)
		}
		if c, _, _ := get(t, bad, "", nil); c != 404 {
			t.Errorf("GET %s: %d", bad, c)
		}
	}
	if s := e.subscribers(pageID); len(s) != 1 || s[0].Confirmed {
		t.Fatalf("%+v", s)
	}
	// The right token on another page's address does nothing to this subscriber.
	if c, _, _ := postF(t, srv.URL+"/status/"+otherSlug+"/confirm/"+token, "", nil, nil); c != 410 {
		t.Fatalf("confirm through another page: %d", c)
	}
	if e.subscribers(pageID)[0].Confirmed {
		t.Fatal("confirmed through the wrong page")
	}
	postF(t, base+"/confirm/"+token, "", nil, nil)
	unsub := Sign(t, e, pageID)
	if c, _, _ := postF(t, srv.URL+"/status/"+otherSlug+"/unsubscribe/"+unsub, "", nil, nil); c != 200 || len(e.subscribers(pageID)) != 1 {
		t.Fatalf("unsubscribing through another page removed the subscriber (%d, %d left)", c, len(e.subscribers(pageID)))
	}
	_ = otherID
	// An unconfirmed subscription older than 48 hours cannot be confirmed.
	postF(t, base+"/subscribe", "", form("channel", "email", "address", "slow@example.test"), nil)
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE status_subscriber SET created_at = now() - interval '49 hours' WHERE address = 'slow@example.test'`); err != nil {
			t.Fatal(err)
		}
	})
	var slowTok string
	for _, dd := range e.deliver(true, "https://od.test") {
		if dd.Address == "slow@example.test" {
			slowTok = link(t, dd, srv.URL)
		}
	}
	if slowTok == "" {
		t.Fatal("no confirmation for slow@")
	}
	if c, body, _ := postF(t, slowTok, "", nil, nil); c != 410 || !strings.Contains(body, "expired") {
		t.Fatalf("expired confirmation: %d %s", c, body)
	}
	// Subscribing again clears the stale row and starts afresh.
	if c, _, _ := postF(t, base+"/subscribe", "", form("channel", "email", "address", "slow@example.test"), nil); c != 200 {
		t.Fatalf("%d", c)
	}
	var fresh int
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT count(*) FROM status_subscriber WHERE address = 'slow@example.test' AND created_at > now() - interval '1 hour' AND confirmed_at IS NULL`).Scan(&fresh)
	})
	if fresh != 1 || len(e.subscribersWhere(pageID, "slow@example.test")) != 1 {
		t.Fatalf("expected one fresh pending row, got %d", fresh)
	}
}

// Sign returns an unsubscribe token for the page's one subscriber, the way the delivery worker would.
func Sign(t *testing.T, e *env, pageID string) string {
	t.Helper()
	var id string
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT id::text FROM status_subscriber WHERE page_id = $1::uuid AND address = 'ann@example.test'`, pageID).Scan(&id)
	})
	return signUnsub(id)
}

func signUnsub(id string) string { return subtoken.Sign([]byte(subKey), subtoken.Unsubscribe, id) }

type tenancyTx = tenancy.TenantTx

func TestSubscribingOnACustomDomain(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	multi := a.subServer(false, false, subKey)
	pageID, slug := a.subPage(true, false)
	host := slug + ".status.example"
	a.call("POST", "/api/v1/status-pages/"+pageID+"/domains", a.token, map[string]any{"hostname": host}, 201, nil)
	bPage, bSlug := b.subPage(true, false)
	bHost := bSlug + ".status.example"
	b.call("POST", "/api/v1/status-pages/"+bPage+"/domains", b.token, map[string]any{"hostname": bHost}, 201, nil)

	// The form posts to the domain itself, and the slug route does not exist in this mode.
	if _, page, _ := get(t, multi.URL+"/", host, nil); !strings.Contains(page, `action="/subscribe"`) {
		t.Fatalf("form action on a custom domain:\n%s", page)
	}
	if c, _, _ := postF(t, multi.URL+"/status/"+slug+"/subscribe", "", form("channel", "email", "address", "a@example.test"), nil); c != 404 {
		t.Fatalf("the slug route is open in multi-tenant mode: %d", c)
	}
	if c, body, _ := postF(t, multi.URL+"/subscribe", host, form("channel", "email", "address", "ann@example.test"), nil); c != 200 || !strings.Contains(body, "Check your inbox") {
		t.Fatalf("%d %s", c, body)
	}
	if s := a.subscribers(pageID); len(s) != 1 {
		t.Fatalf("%+v", s)
	}
	// Mail is sent from the certificate-bearing domain only once it has one.
	a.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE custom_domain SET cert_state = 'issued' WHERE hostname = $1`, host); err != nil {
			t.Fatal(err)
		}
	})
	d := a.deliver(false, "https://od.test")
	if len(d) != 1 || !strings.HasPrefix(linkRe.FindString(d[0].Message.Body), "https://"+host+"/confirm/") {
		t.Fatalf("%+v", d)
	}
	path := linkRe.FindStringSubmatch(d[0].Message.Body)
	confirm := multi.URL + "/confirm/" + path[2]

	// Another organization's domain cannot act on this subscriber, and a host that is no page's domain is not ours to answer.
	if c, _, _ := postF(t, confirm, bHost, nil, nil); c != 410 || a.subscribers(pageID)[0].Confirmed {
		t.Fatalf("confirmed through another organization's domain: %d", c)
	}
	if c, _, _ := get(t, confirm, "nowhere.example", nil); c != 404 {
		t.Fatalf("an unknown host: %d", c)
	}
	if c, _, _ := postF(t, confirm, host, nil, nil); c != 200 || !a.subscribers(pageID)[0].Confirmed {
		t.Fatalf("%d", c)
	}
	// An update, then its unsubscribe link, on the same domain.
	a.call("POST", "/api/v1/status-pages/"+pageID+"/posts", a.token, map[string]any{"title": "Down"}, 201, nil)
	d = a.deliver(false, "https://od.test")
	if len(d) != 1 {
		t.Fatalf("%+v", d)
	}
	u := linkRe.FindStringSubmatch(d[0].Message.Body)
	if !strings.HasPrefix(u[0], "https://"+host+"/unsubscribe/") {
		t.Fatal(u[0])
	}
	if c, _, _ := postF(t, multi.URL+"/unsubscribe/"+u[2], bHost, nil, nil); c != 200 || len(a.subscribers(pageID)) != 1 {
		t.Fatalf("another organization's domain removed a subscriber (%d)", c)
	}
	if c, _, _ := postF(t, multi.URL+"/unsubscribe/"+u[2], host, nil, nil); c != 200 || len(a.subscribers(pageID)) != 0 {
		t.Fatalf("%d", c)
	}
}

func TestLimitBoundariesAndRetention(t *testing.T) {
	e := newEnv(t)
	srv := e.subServer(true, true, subKey)
	pageID, slug := e.subPage(true, false)
	otherID, otherSlug := e.subPage(true, false)
	n := 0
	sub := func(slug, addr string) int {
		n++
		c, _, _ := postFRaw(t, srv.URL+"/status/"+slug+"/subscribe", "", form("channel", "email", "address", addr), map[string]string{"X-Forwarded-For": fmt.Sprintf("198.51.100.%d", n%250+1)})
		return c
	}
	exec := func(q string, args ...any) {
		e.ownerExec(func(c *pgx.Conn) {
			if _, err := c.Exec(context.Background(), q, args...); err != nil {
				t.Fatal(err)
			}
		})
	}

	// The per-address limit is per page: three on one page does not stop a fourth page.
	for i := 0; i < 3; i++ {
		if c := sub(slug, "same@example.test"); c != 200 {
			t.Fatalf("%d", c)
		}
	}
	if c := sub(slug, "same@example.test"); c != 429 {
		t.Fatalf("%d", c)
	}
	if c := sub(otherSlug, "same@example.test"); c != 200 {
		t.Fatalf("one page's limit stopped another page: %d", c)
	}

	// Sends are remembered for the whole day, not just a few hours: five hours on, still limited.
	exec(`UPDATE status_subscribe_attempt SET ts = now() - interval '5 hours' WHERE page_id = $1::uuid`, pageID)
	if c := sub(slug, "same@example.test"); c != 429 {
		t.Fatalf("a send from five hours ago was forgotten: %d", c)
	}
	// ...but after a day they are forgotten.
	exec(`UPDATE status_subscribe_attempt SET ts = now() - interval '25 hours' WHERE page_id = $1::uuid`, pageID)
	if c := sub(slug, "same@example.test"); c != 200 {
		t.Fatalf("a send from 25 hours ago still counts: %d", c)
	}

	// An unconfirmed request stays confirmable for the full 48 hours, even when others subscribe meanwhile.
	exec(`INSERT INTO status_subscriber (org_id, page_id, channel, address, created_at) VALUES ($1::uuid,$2::uuid,'email','waiting@example.test', now() - interval '47 hours')`, e.org, pageID)
	var waiting string
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT id::text FROM status_subscriber WHERE address = 'waiting@example.test' AND page_id = $1::uuid`, pageID).Scan(&waiting)
	})
	sub(slug, "someone-else@example.test") // runs the clean-up
	if c, _, _ := postF(t, srv.URL+"/status/"+slug+"/confirm/"+subtoken.Sign([]byte(subKey), subtoken.Confirm, waiting), "", nil, nil); c != 200 {
		t.Fatalf("a 47-hour-old request could not be confirmed: %d", c)
	}

	// Exactly 5000 subscribers fit; the 5001st does not.
	exec(`DELETE FROM status_subscriber WHERE page_id = $1::uuid`, otherID)
	exec(`DELETE FROM status_subscribe_attempt`)
	exec(`INSERT INTO status_subscriber (org_id, page_id, channel, address, confirmed_at)
	    SELECT $1::uuid, $2::uuid, 'email', 'bulk'||g||'@example.test', now() FROM generate_series(1, 4999) g`, e.org, otherID)
	if c := sub(otherSlug, "the-5000th@example.test"); c != 200 {
		t.Fatalf("subscriber 5000: %d", c)
	}
	if c := sub(otherSlug, "the-5001st@example.test"); c != 429 {
		t.Fatalf("subscriber 5001: %d", c)
	}
}

func TestUnsubscribingStillWorksAfterThePageIsUnpublished(t *testing.T) {
	e := newEnv(t)
	srv := e.subServer(true, false, subKey)
	pageID, slug := e.subPage(true, false)
	e.seedSubscriber(pageID, "email", "ann@example.test", true)
	e.call("POST", "/api/v1/status-pages/"+pageID+"/publish", e.token, map[string]any{"published": false}, 200, nil)
	if c, _, _ := postF(t, srv.URL+"/status/"+slug+"/unsubscribe/"+Sign(t, e, pageID), "", nil, nil); c != 200 || len(e.subscribers(pageID)) != 0 {
		t.Fatalf("%d, %d left", c, len(e.subscribers(pageID)))
	}
}
