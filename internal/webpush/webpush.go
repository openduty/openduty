// Package webpush sends Web Push messages (RFC 8030) straight to a browser's push service. The body is
// encrypted for the one browser that subscribed (RFC 8291, aes128gcm) and the request is signed with this
// instance's VAPID key (RFC 8292), so the push service carries the message but cannot read it.
//
// There is no relay: unlike the APNs/FCM path, nothing here needs a credential from Apple or Google. What
// it does need is an outbound request to an address a user supplied, so a subscription is only accepted
// for the push services browsers really use (see Config.HostAllowed) and the sender refuses private
// addresses when asked to.
package webpush

import (
	"bytes"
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
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// MaxPayload is the largest plaintext we send. The push services accept 4096 bytes of body; the
	// 86-byte header, the 16-byte tag and the 1-byte padding delimiter take the rest.
	MaxPayload = 4096 - 86 - 16 - 1
	// MaxAddress bounds a stored subscription.
	MaxAddress = 1024

	recordSize = 4096
)

var b64 = base64.RawURLEncoding

// Errors a caller acts on.
var (
	// ErrGone means the push service no longer knows the subscription (404 or 410): the browser
	// unsubscribed or the subscription expired. It will never work again.
	ErrGone = errors.New("webpush: subscription is gone")
	// ErrRejected means the push service refused our credentials or the message itself; retrying the
	// same request will not help.
	ErrRejected = errors.New("webpush: the push service rejected the request")
)

// StatusError is a response that is neither success nor one of the errors above; it is worth retrying
// when Retryable.
type StatusError struct {
	Host      string
	Code      int
	Retryable bool
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("webpush: %s answered HTTP %d", e.Host, e.Code)
}

// Subscription is what a browser's PushSubscription.toJSON() produces, plus a label of ours.
type Subscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	Label string `json:"label,omitempty"`
	// Added is when the server stored the subscription (Unix seconds). A push service can answer "gone"
	// for a subscription made moments ago, before it has propagated; see Settled.
	Added int64 `json:"added,omitempty"`
}

// SettleAfter is how long a new subscription is given before a "gone" answer from the push service is
// believed. Measured against Google's service, which answered 410 for a subscription made a fraction of a
// second earlier in about one attempt in three; a minute later it never did.
const SettleAfter = 10 * time.Minute

// Settled reports whether a "gone" answer for this subscription can be trusted. A subscription with no
// recorded time predates the field and is trusted.
func (s Subscription) Settled(now time.Time) bool {
	return s.Added == 0 || now.Sub(time.Unix(s.Added, 0)) >= SettleAfter
}

// Config is the instance's Web Push identity and policy.
type Config struct {
	Key     *ecdsa.PrivateKey
	Subject string // mailto: or https: contact for the push service operators (VAPID "sub")
	// ExtraHosts are push services beyond the built-in ones: an exact host name, or a suffix that starts
	// with a dot. Entries are not subject to the port rule (self-hosted services and tests).
	ExtraHosts []string
	// BlockPrivate refuses connections to loopback, private and link-local addresses at dial time.
	BlockPrivate bool
	// Client, when set, is used instead of the default.
	Client *http.Client
	Now    func() time.Time
}

// Clock is the current time according to this config (a test can fix it).
func (c *Config) Clock() time.Time { return c.now() }

func (c *Config) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// The built-in lists name the push services of the browsers in use: Chrome, Edge, Opera and Brave (FCM), Firefox
// (autopush), Safari (Apple), and legacy Edge (WNS).
var builtinExact = []string{"fcm.googleapis.com", "web.push.apple.com"}
var builtinSuffix = []string{".push.services.mozilla.com", ".push.apple.com", ".notify.windows.com"}

// HostAllowed reports whether a subscription endpoint's host may be contacted.
func (c *Config) HostAllowed(u *url.URL) bool {
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return false
	}
	for _, e := range c.ExtraHosts {
		e = strings.ToLower(strings.TrimSpace(e))
		if e != "" && (host == e || (strings.HasPrefix(e, ".") && strings.HasSuffix(host, e))) {
			return true
		}
	}
	if p := u.Port(); p != "" && p != "443" {
		return false
	}
	for _, e := range builtinExact {
		if host == e {
			return true
		}
	}
	for _, s := range builtinSuffix {
		if strings.HasSuffix(host, s) {
			return true
		}
	}
	return false
}

// PublicKey is the application server key a browser subscribes with: the uncompressed P-256 point,
// base64url without padding.
func (c *Config) PublicKey() string {
	k, err := c.Key.ECDH()
	if err != nil {
		return ""
	}
	return b64.EncodeToString(k.PublicKey().Bytes())
}

// ParseAddress validates a stored or submitted subscription: https, a permitted push service, and keys
// that are really a P-256 point and a 16-byte secret.
func (c *Config) ParseAddress(addr string) (Subscription, error) {
	var s Subscription
	if len(addr) == 0 || len(addr) > MaxAddress {
		return s, errors.New("subscription is empty or too long")
	}
	dec := json.NewDecoder(strings.NewReader(addr))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return s, errors.New("subscription is not valid JSON")
	}
	return s, c.Validate(s)
}

// Validate checks a subscription.
func (c *Config) Validate(s Subscription) error {
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Host == "" {
		return errors.New("endpoint must be an https URL")
	}
	if !c.HostAllowed(u) {
		return errors.New("endpoint is not a known push service")
	}
	pub, err := b64.DecodeString(strings.TrimRight(s.Keys.P256dh, "="))
	if err != nil || len(pub) != 65 {
		return errors.New("keys.p256dh must be a base64url P-256 public key")
	}
	if _, err := ecdh.P256().NewPublicKey(pub); err != nil {
		return errors.New("keys.p256dh is not a point on the P-256 curve")
	}
	auth, err := b64.DecodeString(strings.TrimRight(s.Keys.Auth, "="))
	if err != nil || len(auth) != 16 {
		return errors.New("keys.auth must be 16 bytes, base64url")
	}
	if len(s.Label) > 80 || strings.ContainsAny(s.Label, "\r\n\x00") {
		return errors.New("label is too long")
	}
	if s.Added < 0 {
		return errors.New("added is not a time")
	}
	return nil
}

// Encode is the form a subscription is stored in.
func (s Subscription) Encode() string {
	b, _ := json.Marshal(s)
	return string(b)
}

// ---- keys ----

// GenerateKey makes a VAPID key and returns it PEM-encoded.
func GenerateKey() ([]byte, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}

// ParseKey reads a PEM EC private key on P-256.
func ParseKey(b []byte) (*ecdsa.PrivateKey, error) {
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, errors.New("webpush: key is not PEM")
	}
	k, err := x509.ParseECPrivateKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("webpush: %w", err)
	}
	if k.Curve != elliptic.P256() {
		return nil, errors.New("webpush: key must be on curve P-256")
	}
	return k, nil
}

// FromEnv reads the key from OPENDUTY_WEBPUSH_KEY_FILE (a path) or OPENDUTY_WEBPUSH_KEY (the PEM itself,
// for platforms that hand out secrets as environment variables), plus OPENDUTY_WEBPUSH_SUBJECT and,
// optionally, OPENDUTY_WEBPUSH_EXTRA_HOSTS. It returns nil, nil when Web Push is not configured, and an
// error when it is configured badly, so a mistake does not quietly turn the channel off.
func FromEnv(blockPrivate bool) (*Config, error) {
	file, inline := os.Getenv("OPENDUTY_WEBPUSH_KEY_FILE"), os.Getenv("OPENDUTY_WEBPUSH_KEY")
	var pemBytes []byte
	switch {
	case file == "" && inline == "":
		return nil, nil
	case file != "" && inline != "":
		return nil, errors.New("webpush: set OPENDUTY_WEBPUSH_KEY_FILE or OPENDUTY_WEBPUSH_KEY, not both")
	case file != "":
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("webpush: %w", err)
		}
		pemBytes = b
	default:
		pemBytes = []byte(inline)
	}
	key, err := ParseKey(pemBytes)
	if err != nil {
		return nil, err
	}
	c := &Config{Key: key, Subject: os.Getenv("OPENDUTY_WEBPUSH_SUBJECT"), BlockPrivate: blockPrivate}
	if err := ValidSubject(c.Subject); err != nil {
		return nil, err
	}
	if h := os.Getenv("OPENDUTY_WEBPUSH_EXTRA_HOSTS"); h != "" {
		c.ExtraHosts = strings.Split(h, ",")
	}
	return c, nil
}

// ValidSubject checks the VAPID contact: push services use it to reach you if your server misbehaves.
func ValidSubject(s string) error {
	switch {
	case strings.HasPrefix(s, "mailto:") && len(s) > len("mailto:a@b") && strings.Contains(s, "@"):
		return nil
	case strings.HasPrefix(s, "https://") && len(s) > len("https://a"):
		return nil
	}
	return errors.New("webpush: OPENDUTY_WEBPUSH_SUBJECT must be a mailto: address or an https URL")
}

// ---- encryption (RFC 8291) ----

// Encrypt encrypts plaintext for the subscription with a fresh key and salt.
func Encrypt(plaintext []byte, s Subscription) ([]byte, error) {
	asPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, err
	}
	return encrypt(plaintext, s, asPriv, salt)
}

func encrypt(plaintext []byte, s Subscription, asPriv *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(plaintext) > MaxPayload {
		return nil, fmt.Errorf("webpush: payload is %d bytes, the limit is %d", len(plaintext), MaxPayload)
	}
	uaPubBytes, err := b64.DecodeString(strings.TrimRight(s.Keys.P256dh, "="))
	if err != nil {
		return nil, errors.New("webpush: bad p256dh")
	}
	uaPub, err := ecdh.P256().NewPublicKey(uaPubBytes)
	if err != nil {
		return nil, errors.New("webpush: bad p256dh")
	}
	auth, err := b64.DecodeString(strings.TrimRight(s.Keys.Auth, "="))
	if err != nil || len(auth) != 16 {
		return nil, errors.New("webpush: bad auth secret")
	}
	secret, err := asPriv.ECDH(uaPub)
	if err != nil {
		return nil, err
	}
	asPub := asPriv.PublicKey().Bytes()

	// IKM = HKDF(salt=auth, ikm=ecdh, info="WebPush: info" 0x00 ua_public as_public), 32 bytes.
	keyInfo := "WebPush: info\x00" + string(uaPubBytes) + string(asPub)
	ikm, err := hkdf.Key(sha256.New, secret, auth, keyInfo, 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	sealed := gcm.Seal(nil, nonce, append(append([]byte{}, plaintext...), 0x02), nil) // 0x02: last record

	var out bytes.Buffer
	out.Write(salt)
	_ = binary.Write(&out, binary.BigEndian, uint32(recordSize))
	out.WriteByte(byte(len(asPub)))
	out.Write(asPub)
	out.Write(sealed)
	return out.Bytes(), nil
}

// ---- VAPID (RFC 8292) ----

// vapid builds the Authorization header for a push service origin.
func (c *Config) vapid(origin string) (string, error) {
	hdr := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, _ := json.Marshal(map[string]any{"aud": origin, "exp": c.now().Add(12 * time.Hour).Unix(), "sub": c.Subject})
	signing := hdr + "." + b64.EncodeToString(claims)
	h := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, c.Key, h[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return "vapid t=" + signing + "." + b64.EncodeToString(sig) + ", k=" + c.PublicKey(), nil
}

// ---- sending ----

// httpClient is the client used when Config.Client is nil: bounded, no redirects, and optionally unable
// to reach private addresses (checked when dialling, so DNS rebinding does not get around it).
func (c *Config) httpClient() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	d := &net.Dialer{Timeout: 10 * time.Second}
	if c.BlockPrivate {
		d.Control = func(_, address string, _ syscall.RawConn) error { return denyAddress(address) }
	}
	return &http.Client{
		Timeout:       15 * time.Second,
		Transport:     &http.Transport{DialContext: d.DialContext, MaxIdleConns: 10, IdleConnTimeout: 60 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// denyAddress refuses a connection to anything but a public unicast address. It runs at dial time, on the
// address actually being connected to, so a name that resolves to a private address, or changes what it
// resolves to between the check and the connection, gets no further.
func denyAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return errors.New("webpush: destination address is not allowed")
	}
	return nil
}

// Send encrypts payload for the subscription and posts it. urgency is the Web Push Urgency header value
// (very-low, low, normal or high); ttl is how long the push service may hold the message if the device
// is offline.
func (c *Config) Send(ctx context.Context, s Subscription, payload []byte, urgency string, ttl time.Duration) error {
	// The subscription came out of the database, but it was written by a user: check it again.
	if err := c.Validate(s); err != nil {
		return fmt.Errorf("%w: %v", ErrRejected, err)
	}
	body, err := Encrypt(payload, s)
	if err != nil {
		return err
	}
	u, _ := url.Parse(s.Endpoint)
	auth, err := c.vapid(u.Scheme + "://" + u.Host)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.Itoa(int(ttl.Seconds())))
	req.Header.Set("Urgency", urgency)
	req.Header.Set("Authorization", auth)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return ErrGone
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return &StatusError{Host: u.Host, Code: resp.StatusCode, Retryable: true}
	default:
		return fmt.Errorf("%w (%s answered HTTP %d)", ErrRejected, u.Host, resp.StatusCode)
	}
}
