package relay

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type captureSender struct {
	mu   sync.Mutex
	got  []Payload
	toks []string
	err  error
}

func (c *captureSender) Send(_ context.Context, _, tok string, p Payload) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, p)
	c.toks = append(c.toks, tok)
	return c.err
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

const org = "11111111-2222-3333-4444-555555555555"
const inc = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

func newRelay(t *testing.T) (*httptest.Server, *Server, *captureSender, *clock, *MemStore) {
	t.Helper()
	cs := &captureSender{}
	ck := &clock{t: time.Now()}
	st, _ := NewMemStore("")
	s := &Server{Store: st, Sender: cs, Now: ck.now}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, s, cs, ck, st
}

func newClient(t *testing.T, url, id string, ck *clock) *Client {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	return &Client{BaseURL: url, InstanceID: id, Key: priv, Now: ck.now}
}

func TestRegisterAddDevicePushCarriesOnlyConstantTitleUrgencyAndIncident(t *testing.T) {
	ts, _, cs, ck, st := newRelay(t)
	c := newClient(t, ts.URL, "instance-one", ck)
	ctx := context.Background()
	if err := c.Register(ctx, org); err != nil {
		t.Fatal(err)
	}
	if err := c.Register(ctx, org); err != nil { // idempotent for the same key
		t.Fatalf("re-register: %v", err)
	}
	h, err := c.AddDevice(ctx, "fcm", "device-token-123456")
	if err != nil || len(h) < 16 {
		t.Fatalf("%q %v", h, err)
	}
	if err := c.Push(ctx, h, inc, "high"); err != nil {
		t.Fatal(err)
	}
	if len(cs.got) != 1 || cs.got[0] != (Payload{Title: Title, Urgency: "high", IncidentID: inc}) || cs.toks[0] != "device-token-123456" {
		t.Fatalf("payload: %+v", cs.got)
	}
	// Strictness: free text is rejected rather than forwarded.
	for _, bad := range []map[string]string{
		{"handle": h, "incident_id": "DB is on fire: password=hunter2", "urgency": "high"},
		{"handle": h, "incident_id": inc, "urgency": "<script>"},
		{"handle": h, "incident_id": inc},
	} {
		code, _ := c.do(ctx, "POST", "/v1/push", bad, nil)
		if code != 400 {
			t.Errorf("%v accepted with %d", bad, code)
		}
	}
	// The relay stored an instance (id, key, org) and a device, nothing else.
	if len(st.Instances) != 1 || len(st.Devices) != 1 {
		t.Fatalf("state %+v %+v", st.Instances, st.Devices)
	}
}

func TestSignatureTimestampReplayAndWrongKey(t *testing.T) {
	ts, _, _, ck, _ := newRelay(t)
	c := newClient(t, ts.URL, "instance-two", ck)
	ctx := context.Background()
	if err := c.Register(ctx, org); err != nil {
		t.Fatal(err)
	}
	h, _ := c.AddDevice(ctx, "apns", "apns-token-abcdef")

	// A different key under the same instance id is refused at registration and at use.
	imposter := &Client{BaseURL: ts.URL, InstanceID: "instance-two", Key: newClient(t, ts.URL, "x", ck).Key, Now: ck.now}
	if err := imposter.Register(ctx, org); err == nil {
		t.Fatal("imposter registered over an existing instance")
	}
	if err := imposter.Push(ctx, h, inc, "high"); err == nil {
		t.Fatal("imposter pushed")
	}
	// Unknown instance gets the same answer as a bad signature.
	ghost := newClient(t, ts.URL, "ghost-instance", ck)
	if code, _ := ghost.do(ctx, "POST", "/v1/push", map[string]string{"handle": h, "incident_id": inc, "urgency": "high"}, nil); code != 401 {
		t.Fatalf("ghost: %d", code)
	}
	// Stale and future timestamps are refused.
	old := &Client{BaseURL: ts.URL, InstanceID: "instance-two", Key: c.Key, Now: func() time.Time { return ck.now().Add(-10 * time.Minute) }}
	if err := old.Push(ctx, h, inc, "high"); err == nil {
		t.Fatal("stale timestamp accepted")
	}
	fut := &Client{BaseURL: ts.URL, InstanceID: "instance-two", Key: c.Key, Now: func() time.Time { return ck.now().Add(10 * time.Minute) }}
	if err := fut.Push(ctx, h, inc, "high"); err == nil {
		t.Fatal("future timestamp accepted")
	}
	// A captured request cannot be replayed within the window.
	body, _ := json.Marshal(map[string]string{"handle": h, "incident_id": inc, "urgency": "high"})
	mk := func() *http.Request {
		req, _ := http.NewRequest("POST", ts.URL+"/v1/push", strings.NewReader(string(body)))
		SignRequest(req, "instance-two", c.Key, body, ck.now())
		return req
	}
	r1 := mk()
	sig := r1.Header.Get(HeaderSignature)
	resp, _ := http.DefaultClient.Do(r1)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("first: %d", resp.StatusCode)
	}
	r2 := mk()
	r2.Header.Set(HeaderSignature, sig)
	r2.Header.Set(HeaderNonce, r1.Header.Get(HeaderNonce)) // an exact copy of the captured request
	r2.Header.Set(HeaderTimestamp, r1.Header.Get(HeaderTimestamp))
	resp, _ = http.DefaultClient.Do(r2)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("replay: %d", resp.StatusCode)
	}
	// Tampering with the body invalidates the signature.
	r3 := mk()
	r3.Body = io.NopCloser(strings.NewReader(strings.Replace(string(body), "high", "low", 1)))
	r3.ContentLength = int64(len(body)) - 1
	resp, _ = http.DefaultClient.Do(r3)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("tampered: %d", resp.StatusCode)
	}
}

func TestInstancesCannotTouchEachOthersDevices(t *testing.T) {
	ts, _, cs, ck, _ := newRelay(t)
	ctx := context.Background()
	a, b := newClient(t, ts.URL, "instance-aaaa", ck), newClient(t, ts.URL, "instance-bbbb", ck)
	a.Register(ctx, org)
	b.Register(ctx, org)
	h, _ := a.AddDevice(ctx, "fcm", "device-token-aaaaaa")
	if err := b.Push(ctx, h, inc, "high"); err != ErrDeviceGone {
		t.Fatalf("cross-instance push: %v", err)
	}
	if err := b.RemoveDevice(ctx, h); err != ErrDeviceGone {
		t.Fatalf("cross-instance delete: %v", err)
	}
	if len(cs.got) != 0 {
		t.Fatal("a push was delivered")
	}
	if err := a.RemoveDevice(ctx, h); err != nil {
		t.Fatal(err)
	}
	if err := a.Push(ctx, h, inc, "high"); err != ErrDeviceGone {
		t.Fatalf("after delete: %v", err)
	}
}

func TestPerInstanceAndPerDeviceRateLimits(t *testing.T) {
	ts, s, _, ck, _ := newRelay(t)
	s.init()
	ctx := context.Background()
	c := newClient(t, ts.URL, "instance-rate", ck)
	c.Register(ctx, org)
	h1, _ := c.AddDevice(ctx, "fcm", "device-token-111111")
	// Device limit: burst 5, then limited until time passes.
	var limited int
	for i := 0; i < 8; i++ {
		if err := c.Push(ctx, h1, inc, "high"); err == ErrRateLimited {
			limited++
		} else if err != nil {
			t.Fatal(err)
		}
		ck.add(time.Millisecond) // distinct signatures
	}
	if limited != 3 {
		t.Fatalf("device limited %d of 8, want 3", limited)
	}
	ck.add(30 * time.Second) // refill 3 tokens
	if err := c.Push(ctx, h1, inc, "high"); err != nil {
		t.Fatalf("after refill: %v", err)
	}
	// Instance limit applies across devices.
	s2, _ := NewMemStore("")
	s.Store = s2
	c2 := newClient(t, ts.URL, "instance-flood", ck)
	c2.Register(ctx, org)
	var inst429 int
	for i := 0; i < 80; i++ {
		if code, _ := c2.do(ctx, "POST", "/v1/devices", map[string]string{"platform": "fcm", "token": "device-token-" + string(rune('a'+i%26)) + "xxxxxx"}, nil); code == 429 {
			inst429++
		}
		ck.add(time.Millisecond)
	}
	if inst429 == 0 {
		t.Fatal("instance rate limit never applied")
	}
}

func TestInvalidTokenRemovesDeviceAndSenderFailureIsBadGateway(t *testing.T) {
	ts, _, cs, ck, st := newRelay(t)
	ctx := context.Background()
	c := newClient(t, ts.URL, "instance-tok", ck)
	c.Register(ctx, org)
	h, _ := c.AddDevice(ctx, "fcm", "device-token-zzzzzz")
	cs.err = io.ErrUnexpectedEOF
	if err := c.Push(ctx, h, inc, "high"); err == nil || err == ErrDeviceGone {
		t.Fatalf("sender failure: %v", err)
	}
	cs.err = ErrTokenInvalid
	ck.add(time.Second)
	if err := c.Push(ctx, h, inc, "high"); err != ErrDeviceGone {
		t.Fatalf("invalid token: %v", err)
	}
	if len(st.Devices) != 0 {
		t.Fatal("dead device kept")
	}
}

func TestFileStorePersistsAndKeyFileIsPrivate(t *testing.T) {
	dir := t.TempDir()
	s, _ := NewMemStore(dir + "/r.json")
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	s.PutInstance(Instance{ID: "instance-file", PublicKey: pub, OrgID: org})
	s.PutDevice(Device{Handle: "h", InstanceID: "instance-file", Platform: "fcm", Token: "t"})
	s2, err := NewMemStore(dir + "/r.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Instance("instance-file"); err != nil {
		t.Fatal("instance lost")
	}
	k1, err := LoadOrCreateKey(dir + "/key")
	if err != nil {
		t.Fatal(err)
	}
	k2, _ := LoadOrCreateKey(dir + "/key")
	if !k1.Equal(k2) {
		t.Fatal("key not stable")
	}
	if fi, _ := statMode(dir + "/key"); fi&0o077 != 0 {
		t.Fatalf("key file is group/world accessible: %o", fi)
	}
}

// ---- senders against local mocks ----

func TestFCMExchangesSignedJWTAndSendsMessage(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	var gotAuth, gotBody string
	var jwtOK bool
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		parts := strings.Split(r.Form.Get("assertion"), ".")
		if len(parts) == 3 {
			sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
			h := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
			jwtOK = rsa.VerifyPKCS1v15(&key.PublicKey, 5 /* crypto.SHA256 */, h[:], sig) == nil
		}
		json.NewEncoder(w).Encode(map[string]any{"access_token": "at-1", "expires_in": 3600})
	})
	mux.HandleFunc("/v1/projects/proj/messages:send", func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		if strings.Contains(gotBody, "dead-token") {
			w.WriteHeader(404)
			return
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	f := &FCM{ProjectID: "proj", ClientEmail: "sa@proj.iam", PrivateKey: key, TokenURI: srv.URL + "/token", APIBase: srv.URL}
	if err := f.Send(context.Background(), "fcm", "tok-1", Payload{Title: Title, Urgency: "high", IncidentID: inc}); err != nil {
		t.Fatal(err)
	}
	if !jwtOK || gotAuth != "Bearer at-1" || !strings.Contains(gotBody, `"HIGH"`) || !strings.Contains(gotBody, inc) {
		t.Fatalf("jwtOK=%v auth=%q body=%s", jwtOK, gotAuth, gotBody)
	}
	if err := f.Send(context.Background(), "fcm", "dead-token", Payload{Title: Title, Urgency: "low", IncidentID: inc}); err != ErrTokenInvalid {
		t.Fatalf("dead token: %v", err)
	}
	// The service-account file parser accepts a PKCS#8 key.
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	sa, _ := json.Marshal(map[string]string{"project_id": "proj", "client_email": "e", "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
	if _, err := FCMFromServiceAccount(sa); err != nil {
		t.Fatal(err)
	}
}

func TestAPNsSendsCriticalForHighAndPassiveForLow(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	var last struct {
		path, auth, topic, prio, body string
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		last.path, last.auth, last.topic, last.prio, last.body = r.URL.Path, r.Header.Get("authorization"), r.Header.Get("apns-topic"), r.Header.Get("apns-priority"), string(b)
		if strings.HasSuffix(r.URL.Path, "gone") {
			w.WriteHeader(410)
		}
	}))
	defer srv.Close()
	a := &APNs{KeyID: "KID", TeamID: "TEAM", Topic: "org.example.app", Key: key, Base: srv.URL}
	if err := a.Send(context.Background(), "apns", "devtoken", Payload{Title: Title, Urgency: "high", IncidentID: inc}); err != nil {
		t.Fatal(err)
	}
	if last.path != "/3/device/devtoken" || !strings.HasPrefix(last.auth, "bearer ") || last.topic != "org.example.app" || last.prio != "10" ||
		!strings.Contains(last.body, `"critical"`) || !strings.Contains(last.body, Title) {
		t.Fatalf("%+v", last)
	}
	// Verify the provider token's ES256 signature.
	parts := strings.Split(strings.TrimPrefix(last.auth, "bearer "), ".")
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	h := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(sig) != 64 || !ecdsa.Verify(&key.PublicKey, h[:], new(bigInt).SetBytes(sig[:32]), new(bigInt).SetBytes(sig[32:])) {
		t.Fatal("bad ES256 provider token")
	}
	if err := a.Send(context.Background(), "apns", "devtoken", Payload{Title: Title, Urgency: "low", IncidentID: inc}); err != nil {
		t.Fatal(err)
	}
	if last.prio != "5" || strings.Contains(last.body, `"critical"`) || !strings.Contains(last.body, "passive") {
		t.Fatalf("low urgency: %+v", last)
	}
	if err := a.Send(context.Background(), "apns", "gone", Payload{Title: Title, Urgency: "low", IncidentID: inc}); err != ErrTokenInvalid {
		t.Fatalf("410: %v", err)
	}
}
