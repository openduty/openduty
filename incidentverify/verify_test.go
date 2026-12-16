package incidentverify_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"github.com/openduty/openduty/incidentverify"
)

func TestVerify(t *testing.T) {
	read := func(path string) []byte {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	load := func(path string, dst any) {
		if err := json.Unmarshal(read(path), dst); err != nil {
			t.Fatal(err)
		}
	}
	var trust incidentverify.Snapshot
	load("testdata/trust.json", &trust)
	const shared = "../internal/broadcast/testdata/"
	var eth struct {
		PublicKey string
		Vectors   []struct{ Network, Signature, WrongDomain string }
	}
	var adr struct{ PublicKey, Signature []byte }
	load(shared+"eip712.json", &eth)
	load(shared+"adr36.json", &adr)
	raw := read(shared + "opened.json")
	open := read("testdata/open.json")
	update := read("testdata/update.json")
	var a incidentverify.Announcement
	load(shared+"opened.json", &a)
	if trust.Keys[0].PublicKey != eth.PublicKey || trust.Keys[1].PublicKey != hex.EncodeToString(adr.PublicKey) {
		t.Fatal("fixture key mismatch")
	}
	envelope := func(payload []byte, id string, sig []byte) []byte {
		b, err := json.Marshal(map[string]any{"payload": json.RawMessage(payload), "key_id": id, "signature": sig})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	check := func(code string, r incidentverify.Result) {
		t.Helper()
		if r.Code != code {
			t.Fatalf("want %s, got %+v", code, r)
		}
	}
	for _, v := range eth.Vectors {
		for code, s := range map[string]string{"ok": v.Signature, "invalid_signature": v.WrongDomain} {
			sig, err := hex.DecodeString(s)
			if err != nil {
				t.Fatal(err)
			}
			payload := bytes.Replace(raw, []byte(a.Network), []byte(v.Network), 1)
			check(code, incidentverify.Verify(trust, v.Network, a.IssuedAt, envelope(payload, trust.Keys[0].ID, sig)))
		}
	}
	check("ok", incidentverify.Verify(trust, a.Network, a.IssuedAt, envelope(raw, trust.Keys[1].ID, adr.Signature)))
	verify := func(events ...[]byte) incidentverify.Result {
		return incidentverify.Verify(trust, a.Network, a.ExpiresAt, events...)
	}
	check("ok", verify(open, update))
	check("invalid_history", verify(update))
	check("invalid_history", verify(open, open))
	r := verify(open)
	check("expired", r)
	if !r.Authentic || r.Fresh {
		t.Fatal(r)
	}
	check("not_yet_valid", incidentverify.Verify(trust, a.Network, a.IssuedAt-1, open))
	check("wrong_network", incidentverify.Verify(trust, "eip155:1", a.IssuedAt, open))
	check("invalid_signature", verify(bytes.Replace(open, []byte("RPC"), []byte("rpc"), 1)))
	check("invalid_envelope", verify(bytes.Replace(open, []byte(`"schema"`), []byte(` "schema"`), 1)))
	check("invalid_envelope", verify(bytes.Replace(open, []byte(`"key_id"`), []byte(`"key_id":"","key_id"`), 1)))
	timestamp := "2026-12-16T00:00:00Z"
	trust.Keys[1].RetiredAt = &timestamp
	check("retired_key", verify(open))
	check("ok", verify(open, update))
	trust.Keys[1].RevokedAt = &timestamp
	check("revoked_key", verify(open, update))
	trust.Keys = trust.Keys[:1]
	check("unknown_key", verify(open))
}
