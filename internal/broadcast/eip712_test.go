package broadcast

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	secp "github.com/decred/dcrd/dcrec/secp256k1/v4"
)

func signingFixture(t *testing.T, scheme string) ([]byte, []byte, string, string, string) {
	t.Helper()
	var v struct{ Address, Digest, Signature string }
	b, err := os.ReadFile("testdata/" + scheme + ".json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	key[31] = 1
	return key, secp.PrivKeyFromBytes(key).PubKey().SerializeCompressed(), v.Address, v.Digest, v.Signature
}

func TestEIP712(t *testing.T) {
	key, pub, addr, digest, sig := signingFixture(t, "eip712")
	got, err := EthereumAddress(pub)
	if err != nil || !bytes.EqualFold([]byte(got), []byte(addr)) {
		t.Fatal(got, err)
	}
	a := opening(t)
	b, _ := a.Canonical()
	if hex.EncodeToString(eip712Digest(b)) != digest {
		t.Fatal("typed data digest")
	}
	checkSigner(t, key, sig, SignEIP712, func(a Announcement, s []byte) error { return VerifyEIP712(a, addr, s) })
}

func checkSigner(t *testing.T, key []byte, expected string, sign func(Announcement, []byte) ([]byte, error), verify func(Announcement, []byte) error) {
	t.Helper()
	a := opening(t)
	for _, bad := range [][]byte{nil, make([]byte, 32), bytes.Repeat([]byte{255}, 32), append(key, 0)} {
		if _, err := sign(a, bad); err == nil {
			t.Fatal("accepted invalid scalar")
		}
	}
	sig, err := sign(a, key)
	if err != nil || hex.EncodeToString(sig) != expected {
		t.Fatalf("signature %x: %v", sig, err)
	}
	if verify(a, sig) != nil || a.CheckNext(nil, a.ExpiresAt) == nil || a.CheckNext(&a, a.IssuedAt) == nil {
		t.Fatal("signature, expiry or replay")
	}
	if verify(a, nil) == nil || verify(a, sig[:len(sig)-1]) == nil {
		t.Fatal("truncated signature")
	}
	high := bytes.Clone(sig)
	var scalar secp.ModNScalar
	scalar.SetByteSlice(sig[32:64])
	scalar.Negate().PutBytesUnchecked(high[32:64])
	if len(high) == 65 {
		high[64] = 55 - high[64]
	}
	if verify(a, high) == nil {
		t.Fatal("accepted high S")
	}
	changed := a
	changed.Summary = "Authorization: Bearer abcdef12345678"
	if _, err := sign(changed, key); err == nil {
		t.Fatal("signed restricted content")
	}
	changed = a
	changed.Issuer = "https://other.example.org"
	if verify(changed, sig) == nil {
		t.Fatal("issuer substitution")
	}
	a.Network = "eip155:1"
	if verify(a, sig) == nil {
		t.Fatal("network substitution")
	}
	sig, err = sign(a, key)
	if err != nil || verify(a, sig) != nil {
		t.Fatal("second network", err)
	}
	sig[len(sig)-1] ^= 1
	if verify(a, sig) == nil {
		t.Fatal("tampered signature")
	}
}
