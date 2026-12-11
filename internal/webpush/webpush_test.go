package webpush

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
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func dec(t *testing.T, s string) []byte {
	t.Helper()
	b, err := b64.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The example in RFC 8291 appendix A: fixed keys and salt in, exact bytes out.
func TestEncryptMatchesTheRFC8291Example(t *testing.T) {
	asPriv, err := ecdh.P256().NewPrivateKey(dec(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	if got := b64.EncodeToString(asPriv.PublicKey().Bytes()); got != "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8" {
		t.Fatalf("the example's private key does not give its public key: %s", got)
	}
	var sub Subscription
	sub.Keys.P256dh = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	sub.Keys.Auth = "BTBZMqHH6r4Tts7J_aSIgg"
	plain := dec(t, "V2hlbiBJIGdyb3cgdXAsIEkgd2FudCB0byBiZSBhIHdhdGVybWVsb24")
	if string(plain) != "When I grow up, I want to be a watermelon" {
		t.Fatalf("%q", plain)
	}
	got, err := encrypt(plain, sub, asPriv, dec(t, "DGv6ra1nlYgDCS1FRnbzlw"))
	if err != nil {
		t.Fatal(err)
	}
	// The RFC prints the 86-byte header and the ciphertext separately; their base64 cannot be joined.
	header := dec(t, "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8")
	ciphertext := dec(t, "8pfeW0KbunFT06SuDKoJH9Ql87S1QUrdirN6GcG7sFz1y1sqLgVi1VhjVkHsUoEsbI_0LpXMuGvnzQ")
	if len(header) != 86 {
		t.Fatalf("header is %d bytes", len(header))
	}
	want := append(append([]byte{}, header...), ciphertext...)
	if string(got) != string(want) {
		t.Fatalf("\n got %x\nwant %x", got, want)
	}
}

// receive is the browser's side, written from RFC 8291 section 3.4 and sharing no code with encrypt.
func receive(t *testing.T, uaPriv *ecdh.PrivateKey, auth, body []byte) []byte {
	t.Helper()
	if len(body) < 86 {
		t.Fatal("short body")
	}
	salt, rs, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if rs != 4096 || idlen != 65 {
		t.Fatalf("header rs=%d idlen=%d", rs, idlen)
	}
	asPubBytes, ct := body[21:21+idlen], body[21+idlen:]
	asPub, err := ecdh.P256().NewPublicKey(asPubBytes)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := uaPriv.ECDH(asPub)
	if err != nil {
		t.Fatal(err)
	}
	ikm, _ := hkdf.Key(sha256.New, secret, auth, "WebPush: info\x00"+string(uaPriv.PublicKey().Bytes())+string(asPubBytes), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	blk, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(blk)
	pt, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		t.Fatalf("the browser could not decrypt: %v", err)
	}
	if pt[len(pt)-1] != 0x02 {
		t.Fatalf("last record not delimited: %x", pt[len(pt)-1])
	}
	return pt[:len(pt)-1]
}

type device struct {
	priv *ecdh.PrivateKey
	auth []byte
	sub  Subscription
}

func newDevice(t *testing.T, endpoint string) device {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	d := device{priv: k, auth: auth}
	d.sub.Endpoint = endpoint
	d.sub.Keys.P256dh = b64.EncodeToString(k.PublicKey().Bytes())
	d.sub.Keys.Auth = b64.EncodeToString(auth)
	return d
}

func TestEncryptRoundTripsAndNeverRepeats(t *testing.T) {
	d := newDevice(t, "https://fcm.googleapis.com/fcm/send/abc")
	seen := map[string]bool{}
	for _, msg := range []string{"", "x", strings.Repeat("é", 1000), strings.Repeat("a", MaxPayload)} {
		a, err := Encrypt([]byte(msg), d.sub)
		if err != nil {
			t.Fatal(err)
		}
		if got := receive(t, d.priv, d.auth, a); string(got) != msg {
			t.Fatalf("round trip of %d bytes failed", len(msg))
		}
		if len(a) > 4096 {
			t.Fatalf("%d bytes exceeds what a push service accepts", len(a))
		}
		b, _ := Encrypt([]byte(msg), d.sub)
		if string(a) == string(b) || seen[string(a)] {
			t.Fatal("two encryptions of one message were identical: salt or key reused")
		}
		seen[string(a)] = true
	}
	if _, err := Encrypt(make([]byte, MaxPayload+1), d.sub); err == nil {
		t.Fatal("an oversized payload was accepted")
	}
	// Someone else's key cannot read it.
	other := newDevice(t, d.sub.Endpoint)
	a, _ := Encrypt([]byte("secret"), d.sub)
	if string(receiveOrNil(other, a)) == "secret" {
		t.Fatal("another device read the message")
	}
}

func receiveOrNil(d device, body []byte) (out []byte) {
	defer func() { _ = recover() }()
	asPub, err := ecdh.P256().NewPublicKey(body[21:86])
	if err != nil {
		return nil
	}
	secret, err := d.priv.ECDH(asPub)
	if err != nil {
		return nil
	}
	ikm, _ := hkdf.Key(sha256.New, secret, d.auth, "WebPush: info\x00"+string(d.priv.PublicKey().Bytes())+string(body[21:86]), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, body[:16], "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, body[:16], "Content-Encoding: nonce\x00", 12)
	blk, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(blk)
	pt, err := gcm.Open(nil, nonce, body[86:], nil)
	if err != nil {
		return nil
	}
	return pt
}

func newConfig(t *testing.T) *Config {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &Config{Key: k, Subject: "mailto:oncall@example.com"}
}

func TestHostPolicy(t *testing.T) {
	c := newConfig(t)
	for _, ok := range []string{
		"https://fcm.googleapis.com/fcm/send/x",
		"https://fcm.googleapis.com:443/wp/x",
		"https://updates.push.services.mozilla.com/wpush/v2/x",
		"https://web.push.apple.com/x",
		"https://api.push.apple.com/3/device/x",
		"https://wns2-par02p.notify.windows.com/w/?token=x",
		"https://FCM.GoogleAPIs.com/x",
	} {
		u, _ := url.Parse(ok)
		if !c.HostAllowed(u) {
			t.Errorf("refused %s", ok)
		}
	}
	for _, bad := range []string{
		"https://fcm.googleapis.com.evil.example/x",
		"https://evilfcm.googleapis.com/x",
		"https://googleapis.com/x",
		"https://xpush.services.mozilla.com/x",
		"https://push.services.mozilla.com/x", // the suffix needs a label before it
		"https://web.push.apple.com.evil.example/x",
		"https://evilpush.apple.com/x", // the suffix needs a dot before it
		"https://wns.notify.windows.com.evil.example/x",
		"https://evilnotify.windows.com/x",
		"https://fcm.googleapis.com:8443/x",
		"https://169.254.169.254/latest/meta-data",
		"https://localhost/x",
		"https://10.0.0.1/x",
		"https://example.com/x",
		"https:///x",
	} {
		u, _ := url.Parse(bad)
		if c.HostAllowed(u) {
			t.Errorf("allowed %s", bad)
		}
	}
	c.ExtraHosts = []string{"push.internal.example", ".autopush.example", " "}
	for u, want := range map[string]bool{
		"https://push.internal.example:8443/x": true,
		"https://a.autopush.example/x":         true,
		"https://autopush.example/x":           false,
		"https://other.internal.example/x":     false,
		"https://evilpush.internal.example/x":  false, // an exact entry is not a suffix
		"https://xpush.internal.example/x":     false,
		"https://push.internal.example.evil/x": false,
		"https://evil.example/x":               false,
	} {
		p, _ := url.Parse(u)
		if c.HostAllowed(p) != want {
			t.Errorf("%s: want %v", u, want)
		}
	}
}

func TestSubscriptionValidation(t *testing.T) {
	c := newConfig(t)
	d := newDevice(t, "https://fcm.googleapis.com/fcm/send/abc")
	if err := c.Validate(d.sub); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ParseAddress(d.sub.Encode()); err != nil {
		t.Fatal(err)
	}
	mut := func(f func(s *Subscription)) Subscription { s := d.sub; f(&s); return s }
	offCurve := make([]byte, 65)
	offCurve[0] = 4
	offCurve[64] = 1
	for name, s := range map[string]Subscription{
		"http":             mut(func(s *Subscription) { s.Endpoint = "http://fcm.googleapis.com/fcm/send/abc" }),
		"userinfo":         mut(func(s *Subscription) { s.Endpoint = "https://u:p@fcm.googleapis.com/fcm/send/abc" }),
		"fragment":         mut(func(s *Subscription) { s.Endpoint += "#x" }),
		"unknown host":     mut(func(s *Subscription) { s.Endpoint = "https://example.com/x" }),
		"no endpoint":      mut(func(s *Subscription) { s.Endpoint = "" }),
		"p256dh short":     mut(func(s *Subscription) { s.Keys.P256dh = b64.EncodeToString(make([]byte, 33)) }),
		"p256dh off curve": mut(func(s *Subscription) { s.Keys.P256dh = b64.EncodeToString(offCurve) }),
		"p256dh text":      mut(func(s *Subscription) { s.Keys.P256dh = "!!!" }),
		"auth short":       mut(func(s *Subscription) { s.Keys.Auth = b64.EncodeToString(make([]byte, 8)) }),
		"auth long":        mut(func(s *Subscription) { s.Keys.Auth = b64.EncodeToString(make([]byte, 32)) }),
		"auth missing":     mut(func(s *Subscription) { s.Keys.Auth = "" }),
		"label long":       mut(func(s *Subscription) { s.Label = strings.Repeat("x", 81) }),
		"label newline":    mut(func(s *Subscription) { s.Label = "a\nb" }),
	} {
		if err := c.Validate(s); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, a := range map[string]string{
		"empty":         "",
		"not json":      "https://fcm.googleapis.com/x",
		"unknown field": `{"endpoint":"https://fcm.googleapis.com/x","keys":{"p256dh":"` + d.sub.Keys.P256dh + `","auth":"` + d.sub.Keys.Auth + `"},"admin":true}`,
		"too long":      strings.Repeat("x", MaxAddress+1),
	} {
		if _, err := c.ParseAddress(a); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// The browser's own padding spelling is tolerated.
	padded := d.sub
	padded.Keys.Auth += "=="
	if err := c.Validate(padded); err != nil {
		t.Errorf("padded auth: %v", err)
	}
}

func TestVAPIDHeaderVerifies(t *testing.T) {
	c := newConfig(t)
	now := time.Unix(1_800_000_000, 0)
	c.Now = func() time.Time { return now }
	h, err := c.vapid("https://fcm.googleapis.com")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "vapid t=") {
		t.Fatal(h)
	}
	tp, kp, ok := strings.Cut(strings.TrimPrefix(h, "vapid t="), ", k=")
	if !ok || kp != c.PublicKey() {
		t.Fatalf("k does not carry the public key: %q", kp)
	}
	parts := strings.Split(tp, ".")
	if len(parts) != 3 {
		t.Fatal(tp)
	}
	if string(dec(t, parts[0])) != `{"typ":"JWT","alg":"ES256"}` {
		t.Fatalf("header %s", dec(t, parts[0]))
	}
	var cl struct {
		Aud string
		Exp int64
		Sub string
	}
	if err := json.Unmarshal(dec(t, parts[1]), &cl); err != nil {
		t.Fatal(err)
	}
	if cl.Aud != "https://fcm.googleapis.com" || cl.Sub != "mailto:oncall@example.com" {
		t.Fatalf("%+v", cl)
	}
	if d := cl.Exp - now.Unix(); d <= 0 || d > 24*3600 {
		t.Fatalf("exp is %ds ahead; the limit is 24h", d)
	}
	sig := dec(t, parts[2])
	if len(sig) != 64 {
		t.Fatalf("signature is %d bytes: ES256 is r||s, 64 bytes, not DER", len(sig))
	}
	hash := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&c.Key.PublicKey, hash[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("signature does not verify")
	}
	pk := dec(t, kp)
	if len(pk) != 65 || pk[0] != 4 {
		t.Fatalf("public key is %d bytes", len(pk))
	}
}

// pushServer plays a push service: it records the request and answers with a status.
type pushServer struct {
	*httptest.Server
	got    *http.Request
	body   []byte
	status int
	hits   int
}

func newPushServer(t *testing.T) *pushServer {
	t.Helper()
	p := &pushServer{status: 201}
	p.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.hits++
		p.got = r
		p.body, _ = io.ReadAll(r.Body)
		w.WriteHeader(p.status)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *pushServer) config(t *testing.T) *Config {
	c := newConfig(t)
	c.ExtraHosts = []string{"127.0.0.1"}
	c.Client = p.Client()
	return c
}

func TestSendDeliversAnEncryptedSignedRequest(t *testing.T) {
	p := newPushServer(t)
	c := p.config(t)
	d := newDevice(t, p.URL+"/push/abc")
	if err := c.Send(context.Background(), d.sub, []byte(`{"incident":"i1"}`), "high", 90*time.Minute); err != nil {
		t.Fatal(err)
	}
	r := p.got
	if r.Method != "POST" || r.URL.Path != "/push/abc" {
		t.Fatalf("%s %s", r.Method, r.URL)
	}
	for k, want := range map[string]string{"Content-Encoding": "aes128gcm", "Ttl": "5400", "Urgency": "high", "Content-Type": "application/octet-stream"} {
		if r.Header.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, r.Header.Get(k), want)
		}
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") || !strings.Contains(r.Header.Get("Authorization"), ", k="+c.PublicKey()) {
		t.Errorf("Authorization: %q", r.Header.Get("Authorization"))
	}
	if !strings.Contains(string(dec(t, strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "vapid t="), ".")[1])), `"aud":"`+p.URL+`"`) {
		t.Errorf("the audience must be the push service's origin")
	}
	if got := receive(t, d.priv, d.auth, p.body); string(got) != `{"incident":"i1"}` {
		t.Fatalf("%q", got)
	}
	if strings.Contains(string(p.body), "incident") {
		t.Fatal("plaintext on the wire")
	}
}

func TestSendMapsEveryAnswer(t *testing.T) {
	p := newPushServer(t)
	c := p.config(t)
	d := newDevice(t, p.URL+"/x")
	send := func() error { return c.Send(context.Background(), d.sub, []byte("{}"), "normal", time.Minute) }
	for code, check := range map[int]func(error) bool{
		200: func(e error) bool { return e == nil },
		201: func(e error) bool { return e == nil },
		202: func(e error) bool { return e == nil },
		404: func(e error) bool { return errors.Is(e, ErrGone) },
		410: func(e error) bool { return errors.Is(e, ErrGone) },
		400: func(e error) bool { return errors.Is(e, ErrRejected) },
		401: func(e error) bool { return errors.Is(e, ErrRejected) },
		403: func(e error) bool { return errors.Is(e, ErrRejected) },
		413: func(e error) bool { return errors.Is(e, ErrRejected) },
		302: func(e error) bool { return errors.Is(e, ErrRejected) }, // a redirect is never followed
		429: func(e error) bool { var s *StatusError; return errors.As(e, &s) && s.Retryable && s.Code == 429 },
		500: func(e error) bool { var s *StatusError; return errors.As(e, &s) && s.Retryable },
		503: func(e error) bool { var s *StatusError; return errors.As(e, &s) && s.Retryable },
	} {
		p.status = code
		err := send()
		if !check(err) {
			t.Errorf("HTTP %d gave %v", code, err)
		}
		if code != 404 && code != 410 && errors.Is(err, ErrGone) {
			t.Errorf("HTTP %d treated as gone: that would delete a working subscription", code)
		}
	}
}

func TestSendRefusesBeforeConnecting(t *testing.T) {
	p := newPushServer(t)
	c := p.config(t)
	d := newDevice(t, p.URL+"/x")
	if err := c.Send(context.Background(), d.sub, make([]byte, MaxPayload+1), "high", time.Minute); err == nil {
		t.Fatal("oversized payload sent")
	}
	// A subscription that no longer passes the policy (for example, the allow-list changed) is not contacted.
	c.ExtraHosts = nil
	if err := c.Send(context.Background(), d.sub, []byte("{}"), "high", time.Minute); !errors.Is(err, ErrRejected) {
		t.Fatalf("%v", err)
	}
	if p.hits != 0 {
		t.Fatalf("the server was contacted %d times", p.hits)
	}
	// A context that is already cancelled does not send.
	c.ExtraHosts = []string{"127.0.0.1"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Send(ctx, d.sub, []byte("{}"), "high", time.Minute); err == nil || p.hits != 0 {
		t.Fatalf("err=%v hits=%d", err, p.hits)
	}
}

func TestPrivateAddressesBlockedAtDialTime(t *testing.T) {
	p := newPushServer(t)
	c := newConfig(t)
	c.ExtraHosts = []string{"127.0.0.1"}
	c.BlockPrivate = true // and no Client: the default one is used
	d := newDevice(t, p.URL+"/x")
	err := c.Send(context.Background(), d.sub, []byte("{}"), "high", time.Minute)
	if err == nil || !strings.Contains(err.Error(), "not allowed") || p.hits != 0 {
		t.Fatalf("err=%v hits=%d", err, p.hits)
	}
}

func TestKeysAndEnvironment(t *testing.T) {
	dir := t.TempDir()
	pemKey, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	k, err := ParseKey(pemKey)
	if err != nil {
		t.Fatal(err)
	}
	c := &Config{Key: k}
	if pk := dec(t, c.PublicKey()); len(pk) != 65 || pk[0] != 4 {
		t.Fatal("public key is not an uncompressed point")
	}
	other, _ := GenerateKey()
	if mustKey(t, pemKey).Equal(mustKey(t, other)) {
		t.Fatal("two generated keys are equal")
	}
	if _, err := ParseKey([]byte("not pem")); err == nil {
		t.Error("garbage parsed")
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	der, _ := x509.MarshalECPrivateKey(p384)
	if _, err := ParseKey(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})); err == nil {
		t.Error("a P-384 key was accepted: browsers only take P-256")
	}

	file := filepath.Join(dir, "vapid.pem")
	if err := os.WriteFile(file, pemKey, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENDUTY_WEBPUSH_KEY_FILE", "")
	t.Setenv("OPENDUTY_WEBPUSH_KEY", "")
	if c, err := FromEnv(false); c != nil || err != nil {
		t.Fatalf("unset must mean off: %v %v", c, err)
	}
	t.Setenv("OPENDUTY_WEBPUSH_KEY_FILE", file)
	t.Setenv("OPENDUTY_WEBPUSH_SUBJECT", "")
	if _, err := FromEnv(false); err == nil {
		t.Error("no subject accepted")
	}
	t.Setenv("OPENDUTY_WEBPUSH_SUBJECT", "oncall@example.com")
	if _, err := FromEnv(false); err == nil {
		t.Error("a bare address accepted as the subject")
	}
	t.Setenv("OPENDUTY_WEBPUSH_SUBJECT", "mailto:oncall@example.com")
	t.Setenv("OPENDUTY_WEBPUSH_EXTRA_HOSTS", "push.example,.edge.example")
	got, err := FromEnv(true)
	if err != nil || got == nil || !got.BlockPrivate || len(got.ExtraHosts) != 2 || got.Subject != "mailto:oncall@example.com" {
		t.Fatalf("%+v %v", got, err)
	}
	// The key can also arrive inline, for platforms that hand secrets out as environment variables.
	t.Setenv("OPENDUTY_WEBPUSH_KEY_FILE", "")
	t.Setenv("OPENDUTY_WEBPUSH_KEY", string(pemKey))
	inline, err := FromEnv(false)
	if err != nil || inline == nil || inline.PublicKey() != c.PublicKey() {
		t.Fatalf("inline key: %+v %v", inline, err)
	}
	t.Setenv("OPENDUTY_WEBPUSH_KEY", "not a key")
	if _, err := FromEnv(false); err == nil {
		t.Error("a garbage inline key was accepted")
	}
	t.Setenv("OPENDUTY_WEBPUSH_KEY", string(pemKey))
	t.Setenv("OPENDUTY_WEBPUSH_KEY_FILE", file)
	if _, err := FromEnv(false); err == nil {
		t.Error("both a key and a key file were accepted: which one wins would be a guess")
	}
	t.Setenv("OPENDUTY_WEBPUSH_KEY", "")
	t.Setenv("OPENDUTY_WEBPUSH_KEY_FILE", filepath.Join(dir, "missing.pem"))
	if _, err := FromEnv(false); err == nil {
		t.Error("a missing key file was ignored: that would silently turn the feature off")
	}
	for s, want := range map[string]bool{
		"mailto:a@example.com": true, "https://example.com/contact": true,
		"": false, "mailto:": false, "mailto:nobody": false, "http://example.com": false, "https://": false, "tel:+1555": false,
	} {
		if (ValidSubject(s) == nil) != want {
			t.Errorf("%q: want %v", s, want)
		}
	}
}

func mustKey(t *testing.T, p []byte) *ecdh.PublicKey {
	t.Helper()
	k, err := ParseKey(p)
	if err != nil {
		t.Fatal(err)
	}
	e, err := k.ECDH()
	if err != nil {
		t.Fatal(err)
	}
	return e.PublicKey()
}

func TestAGoneAnswerIsOnlyBelievedOnceASubscriptionHasSettled(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	at := func(age time.Duration) Subscription { return Subscription{Added: now.Add(-age).Unix()} }
	for name, c := range map[string]struct {
		sub  Subscription
		want bool
	}{
		"just now":            {at(0), false},
		"a second ago":        {at(time.Second), false},
		"a minute ago":        {at(time.Minute), false},
		"just under the wait": {at(SettleAfter - time.Second), false},
		"exactly the wait":    {at(SettleAfter), true},
		"an hour ago":         {at(time.Hour), true},
		"before the field":    {Subscription{}, true},
		"in the future":       {Subscription{Added: now.Add(time.Hour).Unix()}, false},
	} {
		if got := c.sub.Settled(now); got != c.want {
			t.Errorf("%s: Settled = %v, want %v", name, got, c.want)
		}
	}
	if SettleAfter < time.Minute {
		t.Error("the wait is shorter than the propagation delay it exists for")
	}
	c := newConfig(t)
	d := newDevice(t, "https://fcm.googleapis.com/fcm/send/x")
	d.sub.Added = -1
	if err := c.Validate(d.sub); err == nil {
		t.Error("a negative time was accepted")
	}
	d.sub.Added = now.Unix()
	if err := c.Validate(d.sub); err != nil {
		t.Fatal(err)
	}
	back, err := c.ParseAddress(d.sub.Encode())
	if err != nil || back.Added != now.Unix() {
		t.Fatalf("the time did not survive storage: %+v %v", back, err)
	}
	c.Now = func() time.Time { return now }
	if !c.Clock().Equal(now) {
		t.Error("Clock ignores the configured time")
	}
}

func TestOnlyPublicUnicastAddressesAreDialled(t *testing.T) {
	for _, bad := range []string{
		"127.0.0.1:443", "127.8.8.8:443", "[::1]:443", "10.0.0.1:443", "10.255.255.255:443", "172.16.0.1:443", "172.31.255.255:443",
		"192.168.1.1:443", "169.254.169.254:443", "[fe80::1]:443", "[fc00::1]:443", "[fd12:3456::1]:443", "0.0.0.0:443", "[::]:443",
		"224.0.0.1:443", "239.255.255.250:443", "[ff02::1]:443", "[ff01::1]:443", "localhost:443", "metadata.internal:80", "fcm.googleapis.com:443",
		"no-port", "",
	} {
		if err := denyAddress(bad); err == nil {
			t.Errorf("%q was allowed", bad)
		}
	}
	for _, ok := range []string{"8.8.8.8:443", "142.250.74.10:443", "[2a00:1450:4001:82f::200a]:443", "172.15.0.1:443", "172.32.0.1:443", "11.0.0.1:443"} {
		if err := denyAddress(ok); err != nil {
			t.Errorf("%q was refused: %v", ok, err)
		}
	}
}

// Valid JSON that is only too long: the cap must be what refuses it, not the parser.
func TestAnOverlongStoredAddressIsRefused(t *testing.T) {
	c := newConfig(t)
	d := newDevice(t, "https://fcm.googleapis.com/fcm/send/"+strings.Repeat("a", MaxAddress))
	addr := d.sub.Encode()
	if len(addr) <= MaxAddress {
		t.Fatalf("test setup: %d bytes", len(addr))
	}
	var probe Subscription
	if err := json.Unmarshal([]byte(addr), &probe); err != nil {
		t.Fatalf("not valid JSON: %v", err)
	}
	if err := c.Validate(d.sub); err != nil {
		t.Fatalf("the subscription itself is fine, only its stored form is long: %v", err)
	}
	if _, err := c.ParseAddress(addr); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("%v", err)
	}
	// Just under the cap is accepted.
	short := newDevice(t, "https://fcm.googleapis.com/fcm/send/"+strings.Repeat("a", 300))
	if _, err := c.ParseAddress(short.sub.Encode()); err != nil {
		t.Fatal(err)
	}
}

// The default client never follows a redirect (a push service has no reason to send one, and a followed
// redirect would be a way past the host policy) and never waits forever.
func TestTheDefaultClientNeverFollowsRedirects(t *testing.T) {
	cl := newConfig(t).httpClient()
	if err := cl.CheckRedirect(&http.Request{}, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("a redirect would be followed: %v", err)
	}
	if cl.Timeout <= 0 || cl.Timeout > time.Minute {
		t.Fatalf("timeout %v", cl.Timeout)
	}
	if newConfig(t).Client != nil {
		t.Fatal("setup")
	}
}
