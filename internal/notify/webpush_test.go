package notify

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
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/webpush"
)

var b64u = base64.RawURLEncoding

// browser is a subscribed device: it holds the keys and can read what was sent to it.
type browser struct {
	priv *ecdh.PrivateKey
	auth []byte
	sub  webpush.Subscription
}

func newBrowser(t *testing.T, endpoint string) *browser {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b := &browser{priv: k, auth: make([]byte, 16)}
	_, _ = rand.Read(b.auth)
	b.sub.Endpoint = endpoint
	b.sub.Keys.P256dh = b64u.EncodeToString(k.PublicKey().Bytes())
	b.sub.Keys.Auth = b64u.EncodeToString(b.auth)
	b.sub.Label = "Test browser"
	return b
}

func (b *browser) read(t *testing.T, body []byte) webPushPayload {
	t.Helper()
	asPub, err := ecdh.P256().NewPublicKey(body[21:86])
	if err != nil {
		t.Fatal(err)
	}
	secret, err := b.priv.ECDH(asPub)
	if err != nil {
		t.Fatal(err)
	}
	ikm, _ := hkdf.Key(sha256.New, secret, b.auth, "WebPush: info\x00"+string(b.priv.PublicKey().Bytes())+string(body[21:86]), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, body[:16], "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, body[:16], "Content-Encoding: nonce\x00", 12)
	blk, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(blk)
	pt, err := gcm.Open(nil, nonce, body[86:], nil)
	if err != nil {
		t.Fatalf("browser cannot decrypt: %v", err)
	}
	var p webPushPayload
	if err := json.Unmarshal(pt[:len(pt)-1], &p); err != nil {
		t.Fatalf("%v: %s", err, pt)
	}
	return p
}

type pushService struct {
	*httptest.Server
	mu      sync.Mutex
	status  int
	hdr     http.Header
	body    []byte
	hits    int
	lastURL string
}

func newPushService(t *testing.T) *pushService {
	t.Helper()
	p := &pushService{status: 201}
	p.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.hits++
		p.hdr, p.body, p.lastURL = r.Header.Clone(), b, r.URL.Path
		st := p.status
		p.mu.Unlock()
		w.WriteHeader(st)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *pushService) set(status int) { p.mu.Lock(); p.status = status; p.mu.Unlock() }

func (p *pushService) adapter(t *testing.T) WebPush {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return WebPush{WP: &webpush.Config{Key: k, Subject: "mailto:ops@example.com", ExtraHosts: []string{"127.0.0.1"}, Client: p.Client()}}
}

func pageFor(b *browser, m Message) Delivery {
	return Delivery{Address: b.sub.Encode(), Message: m}
}

func TestWebPushCarriesThePageAndNothingElse(t *testing.T) {
	ps := newPushService(t)
	a := ps.adapter(t)
	b := newBrowser(t, ps.URL+"/wpush/dev1")

	m := Message{Title: "Disk full on db-1", Urgency: "high", IncidentID: "11111111-2222-3333-4444-555555555555",
		AckToken: "ackTOKEN", Snooze1hToken: "snzTOKEN", ResolveToken: "resTOKEN", Body: "[high] Disk full on db-1",
		AckURL: "https://od/a/ackTOKEN", ViewURL: "https://od/incidents/x"}
	d := pageFor(b, m)
	d.Notification.OrgID = "aaaaaaaa-2222-3333-4444-555555555555"
	if _, err := a.Send(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	p := b.read(t, ps.body)
	want := webPushPayload{V: 1, Incident: m.IncidentID, Urgency: "high", Title: "Disk full on db-1",
		URL: "/app/incidents/detail/?id=" + m.IncidentID + "&org=" + d.Notification.OrgID, Ack: "/a/ackTOKEN", Snooze: "/a/snzTOKEN"}
	if p != want {
		t.Fatalf("\n got %+v\nwant %+v", p, want)
	}
	// The resolve link never rides on a push: a stray tap on a lock screen must not close an incident.
	if strings.Contains(string(ps.body), "resTOKEN") || strings.Contains(string(b.read(t, ps.body).Ack), "res") {
		t.Fatal("resolve token in the payload")
	}
	if ps.hdr.Get("Urgency") != "high" || ps.hdr.Get("Ttl") != "3600" || !strings.HasPrefix(ps.hdr.Get("Authorization"), "vapid t=") {
		t.Fatalf("headers %v", ps.hdr)
	}

	// Low urgency is a normal-urgency message that may wait longer.
	m.Urgency = "low"
	if _, err := a.Send(context.Background(), pageFor(b, m)); err != nil {
		t.Fatal(err)
	}
	if ps.hdr.Get("Urgency") != "normal" || ps.hdr.Get("Ttl") != "21600" {
		t.Fatalf("low urgency headers %v", ps.hdr)
	}
	if got := b.read(t, ps.body); got.Urgency != "low" {
		t.Fatalf("%+v", got)
	}

	// Without signed links there is nothing to tap, and the fields are absent, not empty.
	m.AckToken, m.Snooze1hToken = "", ""
	_, _ = a.Send(context.Background(), pageFor(b, m))
	if got := b.read(t, ps.body); got.Ack != "" || got.Snooze != "" {
		t.Fatalf("%+v", got)
	}
}

func TestWebPushTitleIsCutOnACharacterBoundary(t *testing.T) {
	ps := newPushService(t)
	a := ps.adapter(t)
	b := newBrowser(t, ps.URL+"/x")
	for _, title := range []string{strings.Repeat("é", 500), strings.Repeat("a", 141), strings.Repeat("日本", 100)} {
		if _, err := a.Send(context.Background(), pageFor(b, Message{Title: title, Urgency: "high", IncidentID: "i"})); err != nil {
			t.Fatal(err)
		}
		got := b.read(t, ps.body).Title
		if n := len([]rune(got)); n != 140 || !strings.HasSuffix(got, "…") {
			t.Fatalf("%d runes: %q", n, got)
		}
	}
	short := strings.Repeat("a", 140)
	_, _ = a.Send(context.Background(), pageFor(b, Message{Title: short, Urgency: "high", IncidentID: "i"}))
	if got := b.read(t, ps.body).Title; got != short {
		t.Fatalf("a title that fits was changed: %q", got)
	}
	// Even the longest title with the longest tokens fits what a push service takes.
	long := Message{Title: strings.Repeat("日", 500), Urgency: "high", IncidentID: strings.Repeat("i", 36),
		AckToken: strings.Repeat("a", 300), Snooze1hToken: strings.Repeat("s", 300)}
	if _, err := a.Send(context.Background(), pageFor(b, long)); err != nil {
		t.Fatalf("worst case does not fit: %v", err)
	}
}

func TestWebPushClassifiesFailures(t *testing.T) {
	ps := newPushService(t)
	a := ps.adapter(t)
	b := newBrowser(t, ps.URL+"/x")
	m := Message{Title: "t", Urgency: "high", IncidentID: "i"}
	isPerm := func(err error) bool { var p Permanent; return errors.As(err, &p) }
	isGone := func(err error) bool { var g AddressGone; return errors.As(err, &g) }

	for code, c := range map[int]struct{ perm, gone bool }{
		404: {true, true}, 410: {true, true},
		400: {true, false}, 401: {true, false}, 403: {true, false}, 413: {true, false},
		429: {false, false}, 500: {false, false}, 502: {false, false}, 503: {false, false},
	} {
		ps.set(code)
		_, err := a.Send(context.Background(), pageFor(b, m))
		if err == nil || isPerm(err) != c.perm || isGone(err) != c.gone {
			t.Errorf("HTTP %d: perm=%v gone=%v err=%v", code, isPerm(err), isGone(err), err)
		}
	}
	ps.set(201)

	// Mistakes that retrying cannot fix are permanent, and never reach the network.
	before := ps.hits
	for name, d := range map[string]Delivery{
		"no incident":    pageFor(b, Message{Title: "x", Urgency: "high"}),
		"not json":       {Address: "https://fcm.googleapis.com/x", Message: m},
		"unknown host":   {Address: func() string { s := b.sub; s.Endpoint = "https://example.com/x"; return s.Encode() }(), Message: m},
		"internal host":  {Address: func() string { s := b.sub; s.Endpoint = "https://169.254.169.254/x"; return s.Encode() }(), Message: m},
		"bad key":        {Address: func() string { s := b.sub; s.Keys.P256dh = "AAAA"; return s.Encode() }(), Message: m},
		"empty address":  {Address: "", Message: m},
		"another kind's": {Address: "+15551230000", Message: m},
	} {
		_, err := a.Send(context.Background(), d)
		if !isPerm(err) || isGone(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := (WebPush{}).Send(context.Background(), pageFor(b, m)); !isPerm(err) {
		t.Errorf("unconfigured: %v", err)
	}
	if ps.hits != before {
		t.Fatalf("%d requests were made for deliveries that cannot work", ps.hits-before)
	}
}

func TestWebPushIsRegisteredOnlyWithAKey(t *testing.T) {
	t.Setenv("OPENDUTY_WEBPUSH_KEY_FILE", "")
	if _, ok := FromEnv(Config{})["webpush"]; ok {
		t.Fatal("registered without a key")
	}
	dir := t.TempDir()
	pemKey, _ := webpush.GenerateKey()
	f := dir + "/k.pem"
	if err := writeFile(f, pemKey); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENDUTY_WEBPUSH_KEY_FILE", f)
	t.Setenv("OPENDUTY_WEBPUSH_SUBJECT", "mailto:ops@example.com")
	n := FromEnv(Config{})
	if _, ok := n["webpush"]; !ok {
		t.Fatalf("not registered: %v", Kinds(n))
	}
	// A reminder is plain text for a calendar moment: web push is not one of the channels for it.
	if reminderKinds["webpush"] {
		t.Fatal("shift reminders must not go over web push")
	}
}

// ---- through the worker ----

func (e *wenv) webpushContact(endpoint string, b *browser) (cm string) {
	e.t.Helper()
	ctx := context.Background()
	if err := e.store.InUser(ctx, e.user, func(tx tenancy.UserTx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address) VALUES ($1,'webpush',$2) RETURNING id::text`, e.user, b.sub.Encode()).Scan(&cm); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO notification_rule (user_id, org_id, delay_seconds, contact_method_id) VALUES ($1,NULL,0,$2)`, e.user, cm)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return
}

func (e *wenv) addFor(cm, kind string) (id string) {
	e.t.Helper()
	e.in(func(tx tenancy.TenantTx) error {
		return tx.QueryRow(context.Background(), `INSERT INTO notification (org_id, incident_id, user_id, contact_method_id, kind, idempotency_key, send_after, max_attempts)
			VALUES ($1,$2,$3,$4,$5,$6, now(), 5) RETURNING id::text`, e.org, e.inc, e.user, cm, kind, uniq("k")).Scan(&id)
	})
	return
}

func (e *wenv) contactCount() (n, webpush int) {
	e.t.Helper()
	if err := e.store.InUser(context.Background(), e.user, func(tx tenancy.UserTx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*), count(*) FILTER (WHERE kind = 'webpush') FROM contact_method`).Scan(&n, &webpush)
	}); err != nil {
		e.t.Fatal(err)
	}
	return
}

func TestWorkerDeliversWebPushAndRemovesAnExpiredSubscription(t *testing.T) {
	e := wsetup(t)
	ps := newPushService(t)
	b := newBrowser(t, ps.URL+"/wpush/dev1")
	cm := e.webpushContact(ps.URL, b)
	w := e.worker()
	w.Notifiers = map[string]Notifier{"webpush": ps.adapter(t)}
	w.Cfg.BaseURL = "https://od"

	// 1. Delivered: the browser reads the incident title, the row is sent, the subscription stays.
	ok := e.addFor(cm, "webpush")
	w.RunOnce(context.Background())
	if st, le, _ := e.row(ok); st != "sent" || le != "" {
		t.Fatalf("%s %q", st, le)
	}
	if got := b.read(t, ps.body); got.Title != "Disk full" || got.Incident != e.inc || got.Urgency != "high" || !strings.HasPrefix(got.Ack, "/a/") {
		t.Fatalf("%+v", got)
	}
	if n, wp := e.contactCount(); n != 2 || wp != 1 {
		t.Fatalf("contacts %d, web push %d", n, wp)
	}

	// 2. A rejected request is permanent but the subscription is not blamed.
	ps.set(403)
	rej := e.addFor(cm, "webpush")
	w.RunOnce(context.Background())
	if st, _, att := e.row(rej); st != "failed" || att != 1 {
		t.Fatalf("%s attempts %d", st, att)
	}
	if n, wp := e.contactCount(); n != 2 || wp != 1 {
		t.Fatalf("a 403 removed a subscription: %d %d", n, wp)
	}

	// 3. The push service says it is gone: the row fails at once, the contact method and its rule go,
	// and the timeline says so. The phone number and its rule stay.
	ps.set(410)
	gone := e.addFor(cm, "webpush")
	w.RunOnce(context.Background())
	st, le, att := e.row(gone)
	if st != "failed" || att != 1 || !strings.Contains(le, "expired") {
		t.Fatalf("%s %q attempts %d", st, le, att)
	}
	if n, wp := e.contactCount(); n != 1 || wp != 0 {
		t.Fatalf("expired subscription not removed: %d contacts, %d web push", n, wp)
	}
	e.in(func(tx tenancy.TenantTx) error {
		var rules int
		if err := tx.QueryRow(context.Background(), `SELECT count(*) FROM effective_notification_plan($1::uuid, $2::uuid)`, e.org, e.user).Scan(&rules); err != nil {
			return err
		}
		if rules != 1 {
			t.Errorf("plan has %d steps, want just the sms one", rules)
		}
		var removed string
		if err := tx.QueryRow(context.Background(), `SELECT detail_json->>'contact_removed' FROM incident_event
			WHERE incident_id = $1::uuid AND kind = 'notification_failed' AND detail_json->>'kind' = 'webpush'
			  AND detail_json->>'error' LIKE '%expired%'`, e.inc).Scan(&removed); err != nil || removed != "true" {
			t.Errorf("timeline entry: %q %v", removed, err)
		}
		return nil
	})

	// 4. A later page to the removed subscription fails as unreachable, without contacting anyone.
	hits := ps.hits
	ps.set(201)
	late := e.addFor(cm, "webpush")
	w.RunOnce(context.Background())
	if st, le, _ := e.row(late); st != "failed" || !strings.Contains(le, "no longer reachable") || ps.hits != hits {
		t.Fatalf("%s %q hits %d->%d", st, le, hits, ps.hits)
	}
	_ = time.Now
}

func writeFile(path string, b []byte) error { return os.WriteFile(path, b, 0o600) }

// A push service can say a subscription is gone when it was made moments ago. That must not delete it.
func TestWebPushDoesNotBelieveGoneForANewSubscription(t *testing.T) {
	ps := newPushService(t)
	a := ps.adapter(t)
	now := time.Unix(1_800_000_000, 0)
	a.WP.Now = func() time.Time { return now }
	isPerm := func(err error) bool { var p Permanent; return errors.As(err, &p) }
	isGone := func(err error) bool { var g AddressGone; return errors.As(err, &g) }
	m := Message{Title: "t", Urgency: "high", IncidentID: "i"}

	for name, c := range map[string]struct {
		added int64
		gone  bool
	}{
		"made a second ago": {now.Add(-time.Second).Unix(), false},
		"made nine minutes": {now.Add(-9 * time.Minute).Unix(), false},
		"made ten minutes":  {now.Add(-10 * time.Minute).Unix(), true},
		"made yesterday":    {now.Add(-24 * time.Hour).Unix(), true},
		"no time recorded":  {0, true},
	} {
		b := newBrowser(t, ps.URL+"/x")
		b.sub.Added = c.added
		for _, code := range []int{404, 410} {
			ps.set(code)
			_, err := a.Send(context.Background(), pageFor(b, m))
			if err == nil || isGone(err) != c.gone || isPerm(err) != c.gone {
				t.Errorf("%s, HTTP %d: gone=%v permanent=%v err=%v", name, code, isGone(err), isPerm(err), err)
			}
			if !c.gone && !strings.Contains(err.Error(), "yet") {
				t.Errorf("%s: unhelpful message %q", name, err)
			}
		}
	}
}

func TestWorkerKeepsANewSubscriptionTheServiceDoesNotKnowYet(t *testing.T) {
	e := wsetup(t)
	ps := newPushService(t)
	b := newBrowser(t, ps.URL+"/wpush/new")
	b.sub.Added = time.Now().Unix() // made just now
	cm := e.webpushContact(ps.URL, b)
	w := e.worker()
	a := ps.adapter(t)
	w.Notifiers = map[string]Notifier{"webpush": a}

	ps.set(410)
	id := e.addFor(cm, "webpush")
	w.RunOnce(context.Background())
	st, le, att := e.row(id)
	if st != "pending" || att != 1 || !strings.Contains(le, "yet") {
		t.Fatalf("a new subscription's first 410 must be retried, not final: %s %q attempts %d", st, le, att)
	}
	if n, wp := e.contactCount(); n != 2 || wp != 1 {
		t.Fatalf("the new subscription was removed: %d contacts, %d web push", n, wp)
	}

	// Once the service knows it, the retry goes through.
	ps.set(201)
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(context.Background(), `UPDATE notification SET claimed_until = now() - interval '1 second' WHERE id = $1::uuid`, id)
		return err
	})
	w.RunOnce(context.Background())
	if st, _, att := e.row(id); st != "sent" || att != 2 {
		t.Fatalf("%s attempts %d", st, att)
	}

	// And a subscription that has had its time is removed on a 410, as before.
	old := newBrowser(t, ps.URL+"/wpush/old")
	old.sub.Added = time.Now().Add(-time.Hour).Unix()
	cmOld := e.webpushContact(ps.URL, old)
	ps.set(410)
	gone := e.addFor(cmOld, "webpush")
	w.RunOnce(context.Background())
	if st, _, _ := e.row(gone); st != "failed" {
		t.Fatalf("%s", st)
	}
	if n, wp := e.contactCount(); n != 2 || wp != 1 {
		t.Fatalf("the settled, dead subscription should be gone and the new one kept: %d contacts, %d web push", n, wp)
	}
}
