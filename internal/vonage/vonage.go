// Package vonage holds the vendor-neutral pieces for Vonage SMS and Voice: the
// inbound SMS signature, and the two JWT directions the Voice API uses. There is
// no vendor SDK; credentials are the operator's own.
//
// Vonage differs from Twilio-compatible providers in ways that matter here: an
// inbound webhook cannot be answered with markup (replies are separate API calls),
// SMS webhooks are signed by a scheme of their own, and Voice webhooks carry a
// signed JWT instead of a signature header.
package vonage

import (
	"crypto"
	"crypto/hmac"
	"crypto/md5" //nolint:gosec // Vonage's documented default signature method is an MD5 hash
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec // documented "sha1" HMAC method
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"hash"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MaxAge is how old a signed webhook may be. Vonage documents no replay window
// of its own, so this is ours.
const MaxAge = 5 * time.Minute

// SMSSignature computes the inbound-SMS "sig" for params (any "sig" entry is
// ignored). method is md5hash (the default), md5, sha1, sha256 or sha512, as
// named in Vonage's examples. Per the documentation: sort by key, replace "&" and
// "=" inside values with "_", join as "&key=value...", then for md5hash append the
// secret and take the MD5 hex digest, and for the others use the secret as the
// HMAC key.
func SMSSignature(secret, method string, params url.Values) (string, error) {
	keys := make([]string, 0, len(params))
	for k := range params {
		if k != "sig" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		v := strings.NewReplacer("&", "_", "=", "_").Replace(params.Get(k))
		b.WriteString("&" + k + "=" + v)
	}
	var h func() hash.Hash
	switch method {
	case "", "md5hash":
		sum := md5.Sum([]byte(b.String() + secret)) //nolint:gosec
		return hex.EncodeToString(sum[:]), nil
	case "md5":
		h = md5.New //nolint:gosec
	case "sha1":
		h = sha1.New //nolint:gosec
	case "sha256":
		h = sha256.New
	case "sha512":
		h = sha512.New
	default:
		return "", errors.New("vonage: unknown signature method " + strconv.Quote(method))
	}
	m := hmac.New(h, []byte(secret))
	m.Write([]byte(b.String()))
	return hex.EncodeToString(m.Sum(nil)), nil
}

// ValidSMS reports whether an inbound SMS is authentic and recent. It fails
// closed: no secret, no sig, no timestamp, a stale timestamp or an unknown method
// all reject.
func ValidSMS(secret, method string, params url.Values, now time.Time) bool {
	got := params.Get("sig")
	if secret == "" || got == "" {
		return false
	}
	ts, err := strconv.ParseInt(params.Get("timestamp"), 10, 64)
	if err != nil {
		return false
	}
	if d := now.Sub(time.Unix(ts, 0)); d > MaxAge || d < -MaxAge {
		return false
	}
	want, err := SMSSignature(secret, method, params)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(got)), []byte(want)) == 1
}

// Claims are the fields of a Voice webhook JWT that we use.
type Claims struct {
	IssuedAt int64  `json:"iat"`
	ID       string `json:"jti"`
	Issuer   string `json:"iss"`
	APIKey   string `json:"api_key"`
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// VerifyHS256 checks a Voice webhook's bearer JWT: HS256 over the account's
// signature secret, and an issue time within MaxAge. The token's own algorithm
// claim is not trusted: anything but HS256 is rejected, so "none" or a swapped
// algorithm cannot bypass the check.
//
// The payload_hash claim is deliberately not enforced: Vonage's documentation does
// not say whether it covers the raw body. Our action tokens, which are signed by
// us and carried in the event URL, are what authorise an action.
func VerifyHS256(token, secret string, now time.Time) (Claims, error) {
	var c Claims
	if secret == "" {
		return c, errors.New("vonage: no signature secret configured")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return c, errors.New("vonage: malformed token")
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return c, errors.New("vonage: malformed token")
	}
	var hdr struct{ Alg string }
	if json.Unmarshal(hb, &hdr) != nil || hdr.Alg != "HS256" {
		return c, errors.New("vonage: token is not HS256")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return c, errors.New("vonage: malformed token")
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(parts[0] + "." + parts[1]))
	if subtle.ConstantTimeCompare(sig, m.Sum(nil)) != 1 {
		return c, errors.New("vonage: bad signature")
	}
	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(pb, &c) != nil || c.IssuedAt == 0 {
		return Claims{}, errors.New("vonage: malformed claims")
	}
	if d := now.Sub(time.Unix(c.IssuedAt, 0)); d > MaxAge || d < -MaxAge {
		return Claims{}, errors.New("vonage: token is not recent")
	}
	return c, nil
}

// ParsePrivateKey reads the application's private key (PKCS#8 or PKCS#1 PEM).
func ParsePrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	blk, _ := pem.Decode(pemBytes)
	if blk == nil {
		return nil, errors.New("vonage: private key is not PEM")
	}
	if k, err := x509.ParsePKCS8PrivateKey(blk.Bytes); err == nil {
		if rk, ok := k.(*rsa.PrivateKey); ok {
			return rk, nil
		}
		return nil, errors.New("vonage: private key is not RSA")
	}
	return x509.ParsePKCS1PrivateKey(blk.Bytes)
}

// SignRS256 makes the bearer JWT for the Voice API: application_id, iat, jti and
// a short expiry, signed RS256 with the application's private key.
func SignRS256(appID string, key *rsa.PrivateKey, now time.Time) (string, error) {
	var jti [16]byte
	if _, err := rand.Read(jti[:]); err != nil {
		return "", err
	}
	claims, _ := json.Marshal(map[string]any{
		"application_id": appID, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(), "jti": hex.EncodeToString(jti[:]),
	})
	signing := b64([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + b64(claims)
	h := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
	if err != nil {
		return "", err
	}
	return signing + "." + b64(sig), nil
}
