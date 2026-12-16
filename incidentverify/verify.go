// Package incidentverify verifies signed incident histories offline.
package incidentverify

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"regexp"

	"github.com/openduty/openduty/internal/broadcast"
)

type Snapshot struct {
	Issuer string `json:"issuer"`
	Keys   []Key  `json:"keys"`
}

type Key struct {
	ID        string  `json:"key_id"`
	Issuer    string  `json:"issuer"`
	Scheme    string  `json:"scheme"`
	PublicKey string  `json:"public_key"`
	Prefix    string  `json:"cosmos_prefix,omitempty"`
	RetiredAt *string `json:"retired_at,omitempty"`
	RevokedAt *string `json:"revoked_at,omitempty"`
}

type Announcement = broadcast.Announcement

type Result struct {
	Authentic bool          `json:"authentic"`
	Fresh     bool          `json:"fresh"`
	Code      string        `json:"code"`
	Latest    *Announcement `json:"latest,omitempty"`
}

var keyID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

// Verify checks one incident from opening through the last supplied envelope.
// Only code "ok" permits live use. now is Unix seconds.
func Verify(trusted Snapshot, network string, now int64, envelopes ...[]byte) Result {
	if !broadcast.ValidIssuer(trusted.Issuer) || trusted.Keys == nil {
		return Result{Code: "invalid_trust"}
	}
	keys := make(map[string]Key)
	for _, k := range trusted.Keys {
		if !keyID.MatchString(k.ID) || k.Issuer != trusted.Issuer || keys[k.ID].ID != "" {
			return Result{Code: "invalid_trust"}
		}
		keys[k.ID] = k
	}
	seen := make(map[string]bool)
	var prev *Announcement
	var key Key
	for _, raw := range envelopes {
		a, id, sig := parse(raw)
		if a.Schema == "" {
			return Result{Code: "invalid_envelope"}
		}
		if a.Issuer != trusted.Issuer {
			return Result{Code: "wrong_issuer"}
		}
		if a.Network != network {
			return Result{Code: "wrong_network"}
		}
		key = keys[id]
		if key.ID == "" {
			return Result{Code: "unknown_key"}
		}
		if key.RevokedAt != nil {
			return Result{Code: "revoked_key"}
		}
		if !key.verify(a, sig) {
			return Result{Code: "invalid_signature"}
		}
		// Check continuity at issuance so expired predecessors remain usable.
		if seen[a.EventID] || a.CheckNext(prev, a.IssuedAt) != nil {
			return Result{Code: "invalid_history"}
		}
		seen[a.EventID] = true
		prev = &a
	}
	if prev == nil {
		return Result{Code: "missing_history"}
	}
	r := Result{Authentic: true, Latest: prev, Code: "ok"}
	switch {
	case now < prev.IssuedAt:
		r.Code = "not_yet_valid"
	case now >= prev.ExpiresAt:
		r.Code = "expired"
	default:
		r.Fresh = true
	}
	if key.RetiredAt != nil {
		r.Code = "retired_key"
	}
	return r
}

func (k Key) verify(a Announcement, encoded string) bool {
	sig, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || base64.StdEncoding.EncodeToString(sig) != encoded {
		return false
	}
	pub, err := hex.DecodeString(k.PublicKey)
	if err != nil {
		return false
	}
	switch k.Scheme {
	case "eip712":
		addr, err := broadcast.EthereumAddress(pub)
		return k.Prefix == "" && err == nil && broadcast.VerifyEIP712(a, addr, sig) == nil
	case "adr36":
		addr, err := broadcast.CosmosAddress(pub, k.Prefix)
		return err == nil && broadcast.VerifyADR36(a, addr, pub, sig) == nil
	}
	return false
}

func parse(raw []byte) (Announcement, string, string) {
	invalid := Announcement{}
	if !json.Valid(raw) {
		return invalid, "", ""
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, _ := d.Token(); tok != json.Delim('{') {
		return invalid, "", ""
	}
	var payload json.RawMessage
	var id, sig string
	fields := map[string]any{"payload": &payload, "key_id": &id, "signature": &sig}
	for d.More() {
		tok, _ := d.Token()
		name, _ := tok.(string)
		if fields[name] == nil || d.Decode(fields[name]) != nil {
			return invalid, "", ""
		}
		delete(fields, name)
	}
	a, err := broadcast.Parse(payload)
	if len(fields) != 0 || err != nil {
		return invalid, "", ""
	}
	return a, id, sig
}
