package api

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/webpush"
)

type wpSub struct {
	Endpoint string            `json:"endpoint"`
	Keys     map[string]string `json:"keys"`
	Label    string            `json:"label,omitempty"`
	Expiry   any               `json:"expirationTime"` // browsers send it; it must be tolerated
}

func newSub(t *testing.T, endpoint string) wpSub {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	e := base64.RawURLEncoding
	return wpSub{Endpoint: endpoint, Keys: map[string]string{"p256dh": e.EncodeToString(k.PublicKey().Bytes()), "auth": e.EncodeToString(auth)}, Label: "Chrome on Android"}
}

func (e *env) enableWebPush() *webpush.Config {
	e.t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		e.t.Fatal(err)
	}
	c := &webpush.Config{Key: k, Subject: "mailto:ops@example.com"}
	e.s.WebPush = c
	return c
}

type contactList struct {
	Contacts []struct {
		ID, Kind, Address string
	} `json:"contact_methods"`
}

// browsers is the web push entries of a list: the test user also has a phone number from the fixture.
func (l contactList) browsers() (out []struct{ ID, Kind, Address string }) {
	for _, c := range l.Contacts {
		if c.Kind == "webpush" {
			out = append(out, c)
		}
	}
	return
}

func TestWebPushKeyAndSubscribe(t *testing.T) {
	e := newEnv(t)
	e.orgHeader = true
	good := newSub(t, "https://fcm.googleapis.com/fcm/send/dEvIcE-1:secretpart")

	// Off by default: the app can tell, and a subscribe is a clear 503.
	var k struct {
		Enabled   bool   `json:"enabled"`
		PublicKey string `json:"public_key"`
	}
	e.call("GET", "/api/v1/webpush/key", e.token, nil, 200, &k)
	if k.Enabled || k.PublicKey != "" {
		t.Fatalf("%+v", k)
	}
	e.call("POST", "/api/v1/me/webpush", e.token, good, 503, nil)
	e.call("GET", "/api/v1/webpush/key", "", nil, 401, nil)

	cfg := e.enableWebPush()
	e.call("GET", "/api/v1/webpush/key", e.token, nil, 200, &k)
	if !k.Enabled || k.PublicKey != cfg.PublicKey() {
		t.Fatalf("%+v", k)
	}
	e.call("POST", "/api/v1/me/webpush", "", good, 401, nil)

	var made struct {
		ID      string `json:"contact_method_id"`
		Created bool   `json:"created"`
	}
	before := time.Now().Add(-2 * time.Second).Unix()
	e.call("POST", "/api/v1/me/webpush", e.token, good, 201, &made)
	if made.ID == "" || !made.Created {
		t.Fatalf("%+v", made)
	}
	storedAdded := func() int64 {
		t.Helper()
		var raw string
		if err := e.store.InUser(context.Background(), e.user, func(tx tenancy.UserTx) error {
			return tx.QueryRow(context.Background(), `SELECT address FROM contact_method WHERE id = $1::uuid`, made.ID).Scan(&raw)
		}); err != nil {
			t.Fatal(err)
		}
		sub, err := cfg.ParseAddress(raw)
		if err != nil {
			t.Fatal(err)
		}
		return sub.Added
	}
	added := storedAdded()
	if added < before || added > time.Now().Unix()+2 {
		t.Fatalf("the subscription was not stamped with when it was added: %d", added)
	}

	// The list shows what a person can recognise, not the delivery address.
	var l contactList
	e.call("GET", "/api/v1/me/contact-methods", e.token, nil, 200, &l)
	if b := l.browsers(); len(b) != 1 || b[0].Address != "Chrome on Android via fcm.googleapis.com" {
		t.Fatalf("%+v", l)
	}
	for _, secret := range []string{"secretpart", good.Keys["p256dh"], good.Keys["auth"], "/fcm/send"} {
		for _, c := range l.Contacts {
			if strings.Contains(c.Address, secret) {
				t.Fatalf("the list leaks %q", secret)
			}
		}
	}

	// Backdate it so that "kept its age" differs from "stamped again now".
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE contact_method SET address = jsonb_set(address::jsonb, '{added}', to_jsonb(extract(epoch FROM now() - interval '3 hours')::bigint))::text WHERE id = $1::uuid`, made.ID); err != nil {
			t.Fatal(err)
		}
	})
	added = storedAdded()
	if time.Since(time.Unix(added, 0)) < 2*time.Hour {
		t.Fatalf("setup: %v", time.Unix(added, 0))
	}

	// Subscribing again from the same browser refreshes it: same id, new keys, no second device.
	again := newSub(t, good.Endpoint)
	again.Label = "Chrome 150 on Android"
	var re struct {
		ID      string `json:"contact_method_id"`
		Created bool   `json:"created"`
	}
	e.call("POST", "/api/v1/me/webpush", e.token, again, 200, &re)
	if re.ID != made.ID || re.Created {
		t.Fatalf("%+v vs %+v", re, made)
	}
	var stored string
	if err := e.store.InUser(context.Background(), e.user, func(tx tenancy.UserTx) error {
		return tx.QueryRow(context.Background(), `SELECT address FROM contact_method WHERE id = $1::uuid`, made.ID).Scan(&stored)
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stored, again.Keys["auth"]) || strings.Contains(stored, good.Keys["auth"]) || !strings.Contains(stored, "150") {
		t.Fatalf("the subscription was not refreshed: %s", stored)
	}
	if _, err := cfg.ParseAddress(stored); err != nil {
		t.Fatalf("stored value does not pass the sender's own check: %v", err)
	}
	if storedAdded() != added {
		t.Fatalf("refreshing a subscription reset its age: %d -> %d", added, storedAdded())
	}
	e.call("GET", "/api/v1/me/contact-methods", e.token, nil, 200, &l)
	if len(l.browsers()) != 1 {
		t.Fatalf("%d browsers", len(l.browsers()))
	}

	// Another person subscribing with the same endpoint gets a device of their own and cannot touch mine.
	_, _, otherTok := e.newMember("responder")
	var theirs struct {
		ID      string `json:"contact_method_id"`
		Created bool   `json:"created"`
	}
	e.call("POST", "/api/v1/me/webpush", otherTok, newSub(t, good.Endpoint), 201, &theirs)
	if theirs.ID == made.ID || !theirs.Created {
		t.Fatalf("%+v", theirs)
	}
	e.call("DELETE", "/api/v1/me/contact-methods/"+made.ID, otherTok, nil, 404, nil)
	e.call("GET", "/api/v1/me/contact-methods", e.token, nil, 200, &l)
	if b := l.browsers(); len(b) != 1 || b[0].ID != made.ID {
		t.Fatalf("%+v", l)
	}

	// A browser that gives no label is still recognisable by where it will be reached.
	var plain struct {
		ID string `json:"contact_method_id"`
	}
	noLabel := newSub(t, "https://updates.push.services.mozilla.com/wpush/v2/nolabel")
	noLabel.Label = ""
	e.call("POST", "/api/v1/me/webpush", otherTok, noLabel, 201, &plain)
	var ol contactList
	e.call("GET", "/api/v1/me/contact-methods", otherTok, nil, 200, &ol)
	found := false
	for _, c := range ol.browsers() {
		if c.ID == plain.ID {
			found = true
			if c.Address != "browser via updates.push.services.mozilla.com" {
				t.Fatalf("%q", c.Address)
			}
		}
	}
	if !found {
		t.Fatal("not listed")
	}

	// A viewer can subscribe: it is their own device, not an organisation setting.
	_, _, viewer := e.newMember("viewer")
	e.call("POST", "/api/v1/me/webpush", viewer, newSub(t, "https://updates.push.services.mozilla.com/wpush/v2/x"), 201, nil)

	// Removing it is the ordinary contact method delete.
	e.call("DELETE", "/api/v1/me/contact-methods/"+made.ID, e.token, nil, 200, nil)
	e.call("GET", "/api/v1/me/contact-methods", e.token, nil, 200, &l)
	if len(l.browsers()) != 0 {
		t.Fatalf("%+v", l)
	}
}

func TestWebPushSubscriptionsAreValidated(t *testing.T) {
	e := newEnv(t)
	e.orgHeader = true
	e.enableWebPush()
	ok := func() wpSub { return newSub(t, "https://fcm.googleapis.com/fcm/send/ok") }
	cases := map[string]func(s *wpSub){
		"http":               func(s *wpSub) { s.Endpoint = "http://fcm.googleapis.com/fcm/send/x" },
		"internal address":   func(s *wpSub) { s.Endpoint = "https://169.254.169.254/latest/meta-data" },
		"loopback":           func(s *wpSub) { s.Endpoint = "https://localhost:8080/x" },
		"lookalike host":     func(s *wpSub) { s.Endpoint = "https://fcm.googleapis.com.attacker.example/x" },
		"another service":    func(s *wpSub) { s.Endpoint = "https://hooks.example.com/x" },
		"odd port":           func(s *wpSub) { s.Endpoint = "https://fcm.googleapis.com:6379/x" },
		"credentials in url": func(s *wpSub) { s.Endpoint = "https://user:pw@fcm.googleapis.com/x" },
		"no endpoint":        func(s *wpSub) { s.Endpoint = "" },
		"bad p256dh":         func(s *wpSub) { s.Keys["p256dh"] = "not-a-key" },
		"missing p256dh":     func(s *wpSub) { delete(s.Keys, "p256dh") },
		"bad auth":           func(s *wpSub) { s.Keys["auth"] = "c2hvcnQ" },
		"missing auth":       func(s *wpSub) { delete(s.Keys, "auth") },
		"long label":         func(s *wpSub) { s.Label = strings.Repeat("x", 81) },
		"label with newline": func(s *wpSub) { s.Label = "a\nb" },
		"too long to store":  func(s *wpSub) { s.Endpoint = "https://fcm.googleapis.com/fcm/send/" + strings.Repeat("a", 1100) },
	}
	for name, mut := range cases {
		s := ok()
		mut(&s)
		var eb map[string]any
		e.call("POST", "/api/v1/me/webpush", e.token, s, 400, &eb)
		if eb["error"] == nil {
			t.Errorf("%s: no message", name)
		}
	}
	e.call("POST", "/api/v1/me/webpush", e.token, map[string]any{}, 400, nil)
	e.call("POST", "/api/v1/me/webpush", e.token, "just text", 400, nil)
	// Nothing above was stored.
	var l contactList
	e.call("GET", "/api/v1/me/contact-methods", e.token, nil, 200, &l)
	if len(l.browsers()) != 0 {
		t.Fatalf("%+v", l)
	}
	// And the generic endpoint cannot be used to sneak one in unchecked.
	var viaGeneric map[string]any
	e.call("POST", "/api/v1/me/contact-methods", e.token, map[string]any{"kind": "webpush", "address": `{"endpoint":"https://example.com/x"}`}, 400, &viaGeneric)
	if msg, _ := viaGeneric["error"].(string); !strings.Contains(msg, "me/webpush") {
		t.Fatalf("the refusal does not say where to go: %v", viaGeneric)
	}
	e.call("GET", "/api/v1/me/contact-methods", e.token, nil, 200, &l)
	if len(l.browsers()) != 0 {
		t.Fatalf("%+v", l)
	}
}

func TestWebPushDevicesPerPersonAreCapped(t *testing.T) {
	e := newEnv(t)
	e.orgHeader = true
	e.enableWebPush()
	for i := 0; i < maxWebPushPerUser; i++ {
		e.call("POST", "/api/v1/me/webpush", e.token, newSub(t, "https://fcm.googleapis.com/fcm/send/dev"+string(rune('a'+i))), 201, nil)
	}
	e.call("POST", "/api/v1/me/webpush", e.token, newSub(t, "https://fcm.googleapis.com/fcm/send/one-more"), 400, nil)
	// Refreshing one you already have is not adding.
	e.call("POST", "/api/v1/me/webpush", e.token, newSub(t, "https://fcm.googleapis.com/fcm/send/deva"), 200, nil)
}

// A browser is a push channel: it may never be the only way a person is reached.
func TestWebPushIsNeverTheOnlyContactMethod(t *testing.T) {
	e := newEnv(t)
	e.orgHeader = true
	e.enableWebPush()
	_, _, tok := e.newMember("responder") // the fixture user already has a phone rule; this person has nothing
	var wp, email struct {
		ID string `json:"contact_method_id"`
	}
	e.call("POST", "/api/v1/me/webpush", tok, newSub(t, "https://fcm.googleapis.com/fcm/send/only"), 201, &wp)
	rule := func(cm string, want int, out any) {
		t.Helper()
		e.call("POST", "/api/v1/me/notification-rules", tok, map[string]any{"contact_method_id": cm, "delay_seconds": 0}, want, out)
	}
	rule(wp.ID, 400, nil) // nothing else in the plan yet

	var c struct {
		ID string `json:"id"`
	}
	e.call("POST", "/api/v1/me/contact-methods", tok, map[string]any{"kind": "email", "address": "me@example.com"}, 201, &c)
	email.ID = c.ID
	var emailRule, wpRule struct {
		ID string `json:"id"`
	}
	rule(email.ID, 201, &emailRule)
	rule(wp.ID, 201, &wpRule)

	// Neither the rule nor the contact method of the last non-push channel can go while push remains.
	e.call("DELETE", "/api/v1/me/notification-rules/"+emailRule.ID, tok, nil, 400, nil)
	e.call("DELETE", "/api/v1/me/contact-methods/"+email.ID, tok, nil, 400, nil)
	var rules struct {
		Rules []struct{ Kind string } `json:"notification_rules"`
	}
	e.call("GET", "/api/v1/me/notification-rules", tok, nil, 200, &rules)
	if len(rules.Rules) != 2 {
		t.Fatalf("a refused delete still removed something: %+v", rules)
	}

	// A second non-push channel frees the first.
	var c2 struct {
		ID string `json:"id"`
	}
	e.call("POST", "/api/v1/me/contact-methods", tok, map[string]any{"kind": "sms", "address": "+15551234567"}, 201, &c2)
	rule(c2.ID, 201, nil)
	e.call("DELETE", "/api/v1/me/contact-methods/"+email.ID, tok, nil, 200, nil)
	// ...but now the sms one is the last again.
	e.call("DELETE", "/api/v1/me/contact-methods/"+c2.ID, tok, nil, 400, nil)
	// Removing the browser (its rule goes with it) lets everything else go.
	e.call("DELETE", "/api/v1/me/contact-methods/"+wp.ID, tok, nil, 200, nil)
	e.call("DELETE", "/api/v1/me/contact-methods/"+c2.ID, tok, nil, 200, nil)
}

// The same promise for the relay-backed push kind, which had the same gap.
func TestDeletingTheLastNonPushContactIsRefusedForPushToo(t *testing.T) {
	e := newEnv(t)
	e.orgHeader = true
	_, _, tok := e.newMember("responder")
	var email, push struct {
		ID string `json:"id"`
	}
	e.call("POST", "/api/v1/me/contact-methods", tok, map[string]any{"kind": "email", "address": "a@example.com"}, 201, &email)
	e.call("POST", "/api/v1/me/contact-methods", tok, map[string]any{"kind": "push", "address": "abcdefghijklmnop1234"}, 201, &push)
	e.call("POST", "/api/v1/me/notification-rules", tok, map[string]any{"contact_method_id": email.ID, "delay_seconds": 0}, 201, nil)
	e.call("POST", "/api/v1/me/notification-rules", tok, map[string]any{"contact_method_id": push.ID, "delay_seconds": 0}, 201, nil)
	e.call("DELETE", "/api/v1/me/contact-methods/"+email.ID, tok, nil, 400, nil)
	e.call("DELETE", "/api/v1/me/contact-methods/"+push.ID, tok, nil, 200, nil)
	e.call("DELETE", "/api/v1/me/contact-methods/"+email.ID, tok, nil, 200, nil)
	// A contact method with no rules was never part of a plan and can always go.
	var lone struct {
		ID string `json:"id"`
	}
	e.call("POST", "/api/v1/me/contact-methods", tok, map[string]any{"kind": "email", "address": "b@example.com"}, 201, &lone)
	e.call("DELETE", "/api/v1/me/contact-methods/"+lone.ID, tok, nil, 200, nil)
}

// ---- the test notification ----

type fakePushService struct {
	*httptest.Server
	mu     sync.Mutex
	status int
	body   []byte
	hdr    http.Header
	hits   int
}

func newFakePushService(t *testing.T) *fakePushService {
	t.Helper()
	p := &fakePushService{status: 201}
	p.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.hits++
		p.body, p.hdr = b, r.Header.Clone()
		st := p.status
		p.mu.Unlock()
		w.WriteHeader(st)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *fakePushService) set(code int) { p.mu.Lock(); p.status = code; p.mu.Unlock() }
func (p *fakePushService) count() int   { p.mu.Lock(); defer p.mu.Unlock(); return p.hits }

// readPush decrypts what a push service received, as the browser would.
func readPush(t *testing.T, priv *ecdh.PrivateKey, auth, body []byte) map[string]any {
	t.Helper()
	asPub, err := ecdh.P256().NewPublicKey(body[21:86])
	if err != nil {
		t.Fatal(err)
	}
	secret, err := priv.ECDH(asPub)
	if err != nil {
		t.Fatal(err)
	}
	ikm, _ := hkdf.Key(sha256.New, secret, auth, "WebPush: info\x00"+string(priv.PublicKey().Bytes())+string(body[21:86]), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, body[:16], "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, body[:16], "Content-Encoding: nonce\x00", 12)
	blk, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(blk)
	pt, err := gcm.Open(nil, nonce, body[86:], nil)
	if err != nil {
		t.Fatalf("cannot decrypt: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(pt[:len(pt)-1], &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWebPushTestNotification(t *testing.T) {
	e := newEnv(t)
	e.orgHeader = true
	ps := newFakePushService(t)
	cfg := e.enableWebPush()
	cfg.ExtraHosts = []string{"127.0.0.1"}
	cfg.Client = ps.Client()

	priv, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	b64 := base64.RawURLEncoding
	sub := wpSub{Endpoint: ps.URL + "/wpush/device", Keys: map[string]string{"p256dh": b64.EncodeToString(priv.PublicKey().Bytes()), "auth": b64.EncodeToString(auth)}, Label: "Test"}
	var made struct {
		ID string `json:"contact_method_id"`
	}
	e.call("POST", "/api/v1/me/webpush", e.token, sub, 201, &made)
	url := "/api/v1/me/webpush/" + made.ID + "/test"

	e.call("POST", url, "", nil, 401, nil)
	e.call("POST", "/api/v1/me/webpush/00000000-0000-0000-0000-000000000000/test", e.token, nil, 404, nil)
	e.call("POST", "/api/v1/me/webpush/garbage/test", e.token, nil, 404, nil)
	// Not your device, and not a web push contact method, are both "not found".
	_, _, other := e.newMember("responder")
	e.call("POST", url, other, nil, 404, nil)
	var phone struct {
		ID string `json:"id"`
	}
	e.call("POST", "/api/v1/me/contact-methods", e.token, map[string]any{"kind": "sms", "address": "+15557654321"}, 201, &phone)
	e.call("POST", "/api/v1/me/webpush/"+phone.ID+"/test", e.token, nil, 404, nil)
	if ps.count() != 0 {
		t.Fatal("a refused request still reached the push service")
	}

	// It sends, to the right place, with a payload the service worker understands.
	e.call("POST", url, e.token, nil, 200, nil)
	if ps.count() != 1 || ps.hdr.Get("Urgency") != "normal" || ps.hdr.Get("Ttl") != "300" || !strings.HasPrefix(ps.hdr.Get("Authorization"), "vapid t=") {
		t.Fatalf("hits %d, headers %v", ps.count(), ps.hdr)
	}
	got := readPush(t, priv, auth, ps.body)
	if got["test"] != true || got["urgency"] != "low" || got["url"] != "/app/settings/" || got["title"] == "" || got["ack"] != nil || got["incident"] != nil {
		t.Fatalf("%v", got)
	}
	// Twice in a row is refused without sending.
	e.call("POST", url, e.token, nil, 429, nil)
	if ps.count() != 1 {
		t.Fatalf("the rate limit let %d requests through", ps.count())
	}
	testSent.Delete(made.ID)

	// The push service having a bad moment, or refusing us, does not remove the device.
	for code, want := range map[int]int{500: 502, 403: 502, 429: 502} {
		ps.set(code)
		testSent.Delete(made.ID)
		e.call("POST", url, e.token, nil, want, nil)
	}
	var l contactList
	e.call("GET", "/api/v1/me/contact-methods", e.token, nil, 200, &l)
	if len(l.browsers()) != 1 {
		t.Fatalf("a push service error removed the device: %+v", l)
	}

	// A push service can say "gone" about a subscription made moments ago. That must not delete it.
	for _, code := range []int{410, 404} {
		ps.set(code)
		testSent.Delete(made.ID)
		var young map[string]any
		e.call("POST", url, e.token, nil, 409, &young)
		if msg, _ := young["error"].(string); !strings.Contains(msg, "try again") {
			t.Fatalf("%v", young)
		}
	}
	e.call("GET", "/api/v1/me/contact-methods", e.token, nil, 200, &l)
	if len(l.browsers()) != 1 {
		t.Fatalf("a new subscription was removed on its first 410: %+v", l)
	}

	// Gone means gone, once the subscription has had its time: the answer says so and the device is removed.
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE contact_method SET address = jsonb_set(address::jsonb, '{added}', to_jsonb(extract(epoch FROM now() - interval '1 hour')::bigint))::text WHERE id = $1::uuid`, made.ID); err != nil {
			t.Fatal(err)
		}
	})
	ps.set(410)
	testSent.Delete(made.ID)
	var eb map[string]any
	e.call("POST", url, e.token, nil, 410, &eb)
	if msg, _ := eb["error"].(string); !strings.Contains(msg, "expired") {
		t.Fatalf("%v", eb)
	}
	e.call("GET", "/api/v1/me/contact-methods", e.token, nil, 200, &l)
	if len(l.browsers()) != 0 {
		t.Fatalf("the expired device is still listed: %+v", l)
	}

	// Switched off: a clear 503.
	e.s.WebPush = nil
	e.call("POST", url, e.token, nil, 503, nil)
}

// Rules live in a scope: the person's default plan, or an override for one organisation. The promise that
// push is never the only method holds in each scope separately.
func TestTheLastNonPushContactIsJudgedPerRuleScope(t *testing.T) {
	e := newEnv(t)
	e.orgHeader = true
	e.enableWebPush()
	_, _, tok := e.newMember("responder")
	mk := func(kind, addr string) string {
		var c struct {
			ID string `json:"id"`
		}
		e.call("POST", "/api/v1/me/contact-methods", tok, map[string]any{"kind": kind, "address": addr}, 201, &c)
		return c.ID
	}
	rule := func(cm, scope string) string {
		var r struct {
			ID string `json:"id"`
		}
		e.call("POST", "/api/v1/me/notification-rules", tok, map[string]any{"contact_method_id": cm, "delay_seconds": 0, "scope": scope}, 201, &r)
		return r.ID
	}
	email, sms := mk("email", "me@example.com"), mk("sms", "+15551230000")
	var wp struct {
		ID string `json:"contact_method_id"`
	}
	e.call("POST", "/api/v1/me/webpush", tok, newSub(t, "https://fcm.googleapis.com/fcm/send/scopes"), 201, &wp)

	rule(email, "default")
	rule(wp.ID, "default") // default scope: email and push
	rule(sms, "org")
	orgPush := rule(wp.ID, "org") // this org's override: sms and push

	// Email covers the default scope, but not this org's override: sms is its only non-push method.
	e.call("DELETE", "/api/v1/me/contact-methods/"+sms, tok, nil, 400, nil)

	// Take push out of the override. Push still exists in the default scope, but the override has none left,
	// so sms can go: nothing in its scope would be left depending on push alone.
	e.call("DELETE", "/api/v1/me/notification-rules/"+orgPush, tok, nil, 200, nil)
	e.call("DELETE", "/api/v1/me/contact-methods/"+sms, tok, nil, 200, nil)

	// And the default scope still protects its own last non-push method.
	e.call("DELETE", "/api/v1/me/contact-methods/"+email, tok, nil, 400, nil)
}

// ---- a browser that replaces its subscription (pushsubscriptionchange) ----

type renewBody map[string]any

func renewReq(id, oldEndpoint, token string, s wpSub) renewBody {
	return renewBody{"contact_method_id": id, "old_endpoint": oldEndpoint, "token": token, "endpoint": s.Endpoint, "keys": s.Keys, "label": "Chrome on Android"}
}

// renew posts without any login: the service worker holds none.
func (e *env) renew(b renewBody, want int, out any) {
	e.t.Helper()
	e.call("POST", "/api/v1/webpush/renew", "", b, want, out)
}

func (e *env) subscribed(s wpSub) (id, token string) {
	e.t.Helper()
	var r struct {
		ID    string `json:"contact_method_id"`
		Token string `json:"renew_token"`
	}
	e.call("POST", "/api/v1/me/webpush", e.token, s, 201, &r)
	if r.Token == "" {
		e.t.Fatal("no renewal token given")
	}
	return r.ID, r.Token
}

func (e *env) storedEndpoint(id string) string {
	e.t.Helper()
	var ep string
	e.ownerExec(func(c *pgx.Conn) {
		if err := c.QueryRow(context.Background(), `SELECT address::jsonb->>'endpoint' FROM contact_method WHERE id = $1::uuid`, id).Scan(&ep); err != nil {
			e.t.Fatal(err)
		}
	})
	return ep
}

func TestARotatedBrowserSubscriptionIsReplacedWithoutALogin(t *testing.T) {
	e := newEnv(t)
	e.orgHeader = true
	e.enableWebPush()
	old := newSub(t, "https://fcm.googleapis.com/fcm/send/old-"+uniq("d"))
	id, tok := e.subscribed(old)

	// The same person subscribing again from the same browser is given a token for the same subscription.
	var again struct {
		Token string `json:"renew_token"`
	}
	e.call("POST", "/api/v1/me/webpush", e.token, old, 200, &again)
	if again.Token != tok {
		t.Fatalf("a refresh changed the token: %q vs %q", again.Token, tok)
	}

	fresh := newSub(t, "https://fcm.googleapis.com/fcm/send/new-"+uniq("d"))
	var done struct {
		ID    string `json:"contact_method_id"`
		Token string `json:"renew_token"`
	}
	e.renew(renewReq(id, old.Endpoint, tok, fresh), 200, &done)
	if done.ID != id || done.Token == "" || done.Token == tok {
		t.Fatalf("%+v", done)
	}
	if got := e.storedEndpoint(id); got != fresh.Endpoint {
		t.Fatalf("endpoint %q, want the new one", got)
	}
	// Still one device, with its label and a fresh age (so a push service that has not caught up yet is not read as "gone").
	var l contactList
	e.call("GET", "/api/v1/me/contact-methods", e.token, nil, 200, &l)
	if len(l.browsers()) != 1 {
		t.Fatalf("%+v", l)
	}
	var addr string
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT address FROM contact_method WHERE id = $1::uuid`, id).Scan(&addr)
	})
	var stored webpush.Subscription
	_ = json.Unmarshal([]byte(addr), &stored)
	if stored.Label != "Chrome on Android" || stored.Keys.P256dh != fresh.Keys["p256dh"] || stored.Added < time.Now().Add(-time.Minute).Unix() {
		t.Fatalf("%+v", stored)
	}

	// The old token is dead now: it was bound to the old endpoint.
	e.renew(renewReq(id, old.Endpoint, tok, newSub(t, "https://fcm.googleapis.com/fcm/send/evil-"+uniq("d"))), 409, nil)
	if got := e.storedEndpoint(id); got != fresh.Endpoint {
		t.Fatalf("a stale token changed the subscription: %q", got)
	}
	// A retry of the same renewal (the answer was lost) is accepted and changes nothing.
	e.renew(renewReq(id, old.Endpoint, tok, fresh), 200, nil)
	// The new token works for the next rotation.
	third := newSub(t, "https://fcm.googleapis.com/fcm/send/third-"+uniq("d"))
	e.renew(renewReq(id, fresh.Endpoint, done.Token, third), 200, nil)
	if got := e.storedEndpoint(id); got != third.Endpoint {
		t.Fatalf("endpoint %q", got)
	}
}

func TestARenewalTokenOpensNothingElse(t *testing.T) {
	e := newEnv(t)
	e.orgHeader = true
	e.enableWebPush()
	mine := newSub(t, "https://fcm.googleapis.com/fcm/send/mine-"+uniq("d"))
	id, tok := e.subscribed(mine)

	other := newEnv(t)
	other.orgHeader = true
	other.s.WebPush = e.s.WebPush
	otherSub := newSub(t, "https://fcm.googleapis.com/fcm/send/other-"+uniq("d"))
	otherID, otherTok := other.subscribed(otherSub)

	fresh := newSub(t, "https://fcm.googleapis.com/fcm/send/fresh-"+uniq("d"))
	for name, b := range map[string]renewBody{
		"no token":                     renewReq(id, mine.Endpoint, "", fresh),
		"garbage token":                renewReq(id, mine.Endpoint, "AAAA", fresh),
		"someone else's token":         renewReq(id, mine.Endpoint, otherTok, fresh),
		"my token for their device":    renewReq(otherID, otherSub.Endpoint, tok, fresh),
		"my token, wrong old endpoint": renewReq(id, otherSub.Endpoint, tok, fresh),
		"token of a different purpose": renewReq(id, mine.Endpoint, e.s.Signer.Tag("something-else", id, mine.Endpoint), fresh),
		"parts shifted between fields": renewReq(id[:10], id[10:]+mine.Endpoint, tok, fresh),
	} {
		e.renew(b, 403, nil)
		if e.storedEndpoint(id) != mine.Endpoint || other.storedEndpoint(otherID) != otherSub.Endpoint {
			t.Fatalf("%s: a subscription changed", name)
		}
	}
	// A valid token still cannot point pages at somewhere that is not a push service, or at broken keys.
	for name, s := range map[string]wpSub{
		"internal address": newSub(t, "https://169.254.169.254/latest"),
		"not https":        newSub(t, "http://fcm.googleapis.com/fcm/send/x"),
		"unknown service":  newSub(t, "https://push.attacker.example/x"),
		"bad keys":         {Endpoint: "https://fcm.googleapis.com/fcm/send/y-" + uniq("d"), Keys: map[string]string{"p256dh": "AAAA", "auth": "BBBB"}},
	} {
		e.renew(renewReq(id, mine.Endpoint, tok, s), 400, nil)
		if e.storedEndpoint(id) != mine.Endpoint {
			t.Fatalf("%s: the subscription changed", name)
		}
	}
	// A deleted device cannot be revived with its old token.
	e.call("DELETE", "/api/v1/me/contact-methods/"+id, e.token, nil, 200, nil)
	e.renew(renewReq(id, mine.Endpoint, tok, fresh), 409, nil)
	var n int
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT count(*) FROM contact_method WHERE id = $1::uuid`, id).Scan(&n)
	})
	if n != 0 {
		t.Fatal("the contact method came back")
	}
	// Only webpush contacts can be renewed: a token for an sms contact is no use even with a valid signature.
	var sms struct{ ID string }
	e.call("POST", "/api/v1/me/contact-methods", e.token, map[string]any{"kind": "sms", "address": "+15557654321"}, 201, &sms)
	e.renew(renewReq(sms.ID, "x", e.s.Signer.Tag("webpush-renew", sms.ID, "x"), fresh), 409, nil)
	// Off when web push is not configured, and malformed bodies are refused.
	e.s.WebPush = nil
	e.renew(renewReq(otherID, otherSub.Endpoint, otherTok, fresh), 503, nil)
	e.s.WebPush = other.s.WebPush
	e.call("POST", "/api/v1/webpush/renew", "", "not json", 400, nil)
}
