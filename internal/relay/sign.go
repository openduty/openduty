// Package relay is the optional push relay: a small, mostly stateless service
// that lets a self-hosted instance deliver push notifications through APNs and
// FCM without holding Apple or Google credentials itself.
//
// What the relay knows, and nothing more: an opaque instance id, that
// instance's Ed25519 public key and org id, and device tokens. The payload it
// sends is a fixed constant title plus urgency and incident id. Never incident
// text, service names, or anything from the alert.
package relay

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// Header names.
const (
	HeaderInstance  = "X-OD-Instance"
	HeaderTimestamp = "X-OD-Timestamp"
	HeaderSignature = "X-OD-Signature"
	HeaderNonce     = "X-OD-Nonce"
)

// MaxSkew is how far a request timestamp may be from the relay's clock.
const MaxSkew = 5 * time.Minute

var ErrBadSignature = errors.New("relay: bad signature")

// canonical is the exact byte string that is signed: method, path, timestamp
// and the SHA-256 of the body, so no part of the request can be altered.
func canonical(method, path, ts, nonce string, body []byte) []byte {
	h := sha256.Sum256(body)
	return []byte(method + "\n" + path + "\n" + ts + "\n" + nonce + "\n" + hex.EncodeToString(h[:]))
}

// SignRequest adds the instance id, timestamp and signature headers.
func SignRequest(req *http.Request, instanceID string, priv ed25519.PrivateKey, body []byte, now time.Time) {
	ts := strconv.FormatInt(now.Unix(), 10)
	nb := make([]byte, 12)
	_, _ = rand.Read(nb)
	nonce := hex.EncodeToString(nb) // makes every request unique, so two legitimate identical pushes in one second are not mistaken for a replay
	sig := ed25519.Sign(priv, canonical(req.Method, req.URL.Path, ts, nonce, body))
	req.Header.Set(HeaderNonce, nonce)
	req.Header.Set(HeaderInstance, instanceID)
	req.Header.Set(HeaderTimestamp, ts)
	req.Header.Set(HeaderSignature, base64.StdEncoding.EncodeToString(sig))
}

// VerifyRequest checks a signed request against pub and returns the signature
// (for replay detection).
func VerifyRequest(r *http.Request, pub ed25519.PublicKey, body []byte, now time.Time) (string, error) {
	ts := r.Header.Get(HeaderTimestamp)
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return "", ErrBadSignature
	}
	d := now.Sub(time.Unix(n, 0))
	if d < -MaxSkew || d > MaxSkew {
		return "", fmt.Errorf("%w: timestamp outside the allowed window", ErrBadSignature)
	}
	sigB64 := r.Header.Get(HeaderSignature)
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize || len(pub) != ed25519.PublicKeySize {
		return "", ErrBadSignature
	}
	if !ed25519.Verify(pub, canonical(r.Method, r.URL.Path, ts, r.Header.Get(HeaderNonce), body), sig) {
		return "", ErrBadSignature
	}
	return sigB64, nil
}
