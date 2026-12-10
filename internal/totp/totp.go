// Package totp implements time-based one-time passwords (RFC 6238, HMAC-SHA1,
// six digits, thirty-second steps), the variant every authenticator app supports.
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 specifies HMAC-SHA1; the key, not the hash, carries the strength.
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	// Period is the length of one time step.
	Period = 30
	// Digits is the length of a code.
	Digits = 6
	// SecretBytes is the size of a new secret: 160 bits, as RFC 4226 recommends.
	SecretBytes = 20
	// Skew is how many steps either side of now are accepted, to forgive a slow
	// clock or a slow typist.
	Skew = 1
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewSecret returns a random secret.
func NewSecret() ([]byte, error) {
	s := make([]byte, SecretBytes)
	if _, err := rand.Read(s); err != nil {
		return nil, err
	}
	return s, nil
}

// EncodeSecret is the text form authenticator apps take.
func EncodeSecret(secret []byte) string { return b32.EncodeToString(secret) }

// Step is the time step t falls in.
func Step(t time.Time) int64 { return t.Unix() / Period }

// Code is the code for a time step.
func Code(secret []byte, step int64) string {
	m := hmac.New(sha1.New, secret)
	var c [8]byte
	binary.BigEndian.PutUint64(c[:], uint64(step))
	m.Write(c[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	n := (uint32(sum[off]&0x7f) << 24) | uint32(sum[off+1])<<16 | uint32(sum[off+2])<<8 | uint32(sum[off+3])
	return fmt.Sprintf("%0*d", Digits, n%1_000_000)
}

// Match reports which step, if any, the code is valid for around t. Only steps
// after afterStep are considered, so a code that was already accepted cannot be
// used again: pass the last accepted step.
func Match(secret []byte, code string, t time.Time, afterStep int64) (step int64, ok bool) {
	if len(code) != Digits {
		return 0, false
	}
	now := Step(t)
	// Every candidate is compared, whatever the outcome, so timing does not say
	// which step matched.
	for d := int64(-Skew); d <= Skew; d++ {
		s := now + d
		if subtle.ConstantTimeCompare([]byte(Code(secret, s)), []byte(code)) == 1 && s > afterStep && !ok {
			step, ok = s, true
		}
	}
	return step, ok
}

// URI is the otpauth:// address an authenticator app reads from a QR code.
func URI(issuer, account string, secret []byte) string {
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	q := url.Values{}
	q.Set("secret", EncodeSecret(secret))
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", fmt.Sprint(Digits))
	q.Set("period", fmt.Sprint(Period))
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// Normalize strips the spaces and dashes people type into a code.
func Normalize(s string) string {
	return strings.NewReplacer(" ", "", "-", "", "\t", "").Replace(strings.TrimSpace(s))
}

// IsCode reports whether s looks like a TOTP code rather than a recovery code.
func IsCode(s string) bool {
	if len(s) != Digits {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
