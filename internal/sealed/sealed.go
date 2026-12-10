// Package sealed encrypts small values with a key derived from the instance's
// signing secret. It protects two things at rest or in transit through the
// browser: the TOTP seeds in the database, and the short-lived state cookie of
// the single sign-on flow.
//
// Values are AES-256-GCM sealed with the purpose as additional data, so a value
// sealed for one use cannot be opened for another.
package sealed

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"time"
)

// ErrInvalid is returned for anything that cannot be opened: tampered, wrong
// purpose, wrong key, expired or truncated. The reason is deliberately not given.
var ErrInvalid = errors.New("sealed: invalid")

// Key derives a purpose-independent key from the signing secret. An empty secret
// yields nil, which Seal and Open refuse, so a deployment without a secret cannot
// seal anything with a guessable key.
func Key(secret []byte) []byte {
	if len(secret) == 0 {
		return nil
	}
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("openduty/sealed/v1"))
	return m.Sum(nil)
}

func gcm(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, ErrInvalid
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// Seal encrypts plain for purpose. A non-zero ttl makes the value stop opening
// after that long; the expiry is inside the authenticated data, so it cannot be
// extended.
func Seal(key []byte, purpose string, plain []byte, ttl time.Duration, now time.Time) ([]byte, error) {
	g, err := gcm(key)
	if err != nil {
		return nil, err
	}
	var exp int64
	if ttl > 0 {
		exp = now.Add(ttl).Unix()
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	msg := binary.BigEndian.AppendUint64(nil, uint64(exp))
	msg = append(msg, plain...)
	return g.Seal(nonce, nonce, msg, []byte(purpose)), nil
}

// Open reverses Seal.
func Open(key []byte, purpose string, sealed []byte, now time.Time) ([]byte, error) {
	g, err := gcm(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < g.NonceSize()+8+g.Overhead() {
		return nil, ErrInvalid
	}
	nonce, ct := sealed[:g.NonceSize()], sealed[g.NonceSize():]
	msg, err := g.Open(nil, nonce, ct, []byte(purpose))
	if err != nil || len(msg) < 8 {
		return nil, ErrInvalid
	}
	if exp := int64(binary.BigEndian.Uint64(msg[:8])); exp != 0 && now.Unix() > exp {
		return nil, ErrInvalid
	}
	return msg[8:], nil
}
