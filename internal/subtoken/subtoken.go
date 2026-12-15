// Package subtoken signs the links sent to status page subscribers. A link carries the subscriber's
// id and a keyed MAC for one purpose (confirm or unsubscribe), so nothing is stored to check it and a
// confirm link cannot be used to unsubscribe, or the other way round.
package subtoken

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strings"
)

const (
	Confirm     = "confirm"
	Unsubscribe = "unsub"
	// VerifyAccount confirms the email address of an account that registered itself. It is a purpose of its own, so a
	// subscription link can never confirm an account and the reverse.
	VerifyAccount = "acctverify"
	macBytes      = 16
	uuidLen       = 36
)

func mac(secret []byte, purpose, id string) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("openduty status subscriber v1|" + purpose + "|" + id))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:macBytes])
}

// Sign returns "<id>.<mac>", or "" if there is no secret or id is not a UUID.
func Sign(secret []byte, purpose, id string) string {
	if len(secret) == 0 || !isUUID(id) {
		return ""
	}
	return id + "." + mac(secret, purpose, id)
}

// Verify returns the subscriber id inside a token that Sign produced for the same purpose.
func Verify(secret []byte, purpose, token string) (id string, ok bool) {
	if len(secret) == 0 || len(token) != uuidLen+1+base64.RawURLEncoding.EncodedLen(macBytes) || token[uuidLen] != '.' {
		return "", false
	}
	id = token[:uuidLen]
	if !isUUID(id) {
		return "", false
	}
	return id, hmac.Equal([]byte(token[uuidLen+1:]), []byte(mac(secret, purpose, id)))
}

// Hash is a keyed hash of a value (a client address, a subscriber's address) for rate limiting, so
// neither is kept in the clear. The kind keeps the two apart.
func Hash(secret []byte, kind, value string) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("openduty status limits v1|" + kind + "|" + value))
	return m.Sum(nil)
}

func isUUID(s string) bool {
	if len(s) != uuidLen {
		return false
	}
	for i, c := range s {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f'):
			return false
		}
	}
	return !strings.ContainsAny(s, "\x00")
}
