// Package incident is the incident engine: fingerprinting and dedup, the
// state machine, escalation and flap control. It lives entirely in the core
// artifact and runs inside tenant transactions.
package incident

import (
	"crypto/sha256"
	"encoding/binary"
)

// Fingerprint identifies "the same problem": sha256 over the length-prefixed
// (service_id, source, dedup_key). Length prefixes make ("a","bc") and
// ("ab","c") distinct. agent_id is deliberately not part of it: a check
// failing from three regions is one incident.
func Fingerprint(serviceID, source, dedupKey string) []byte {
	h := sha256.New()
	for _, p := range []string{serviceID, source, dedupKey} {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(p)))
		h.Write(n[:])
		h.Write([]byte(p))
	}
	return h.Sum(nil)
}
