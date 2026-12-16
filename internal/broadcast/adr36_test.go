package broadcast

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

func TestADR36CosmJS(t *testing.T) {
	var v struct {
		Address, SignBytes   string
		PublicKey, Signature []byte
	}
	b, err := os.ReadFile("testdata/adr36.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	a := opening(t)
	payload, err := a.PublicationBytes()
	if err != nil || string(adr36Bytes(payload, v.Address)) != v.SignBytes {
		t.Fatalf("sign bytes mismatch: %v", err)
	}
	addr, err := CosmosAddress(v.PublicKey, "cosmos")
	if err != nil || addr != v.Address {
		t.Fatalf("address %q: %v", addr, err)
	}
	key := bytes.Repeat([]byte{1}, 32)
	sig, err := SignADR36(a, key, "cosmos")
	if err != nil || !bytes.Equal(sig, v.Signature) {
		t.Fatalf("signature mismatch: %v", err)
	}
	if err := VerifyADR36(a, v.Address, v.PublicKey, v.Signature); err != nil {
		t.Fatal(err)
	}
	if err := a.CheckNext(nil, a.IssuedAt); err != nil {
		t.Fatal(err)
	}
	if a.CheckNext(&a, a.IssuedAt) == nil || a.CheckNext(nil, a.ExpiresAt) == nil {
		t.Fatal("accepted replay or expired event")
	}

	for _, change := range []func(*Announcement){
		func(a *Announcement) { a.Network = "cosmos:cosmoshub-5" },
		func(a *Announcement) { a.Network = "eip155:1" },
		func(a *Announcement) { a.Issuer = "https://status.example.org/other" },
		func(a *Announcement) { a.Summary += "!" },
	} {
		altered := a
		change(&altered)
		if VerifyADR36(altered, addr, v.PublicKey, sig) == nil {
			t.Fatalf("accepted alteration: %+v", altered)
		}
	}
	other, err := CosmosAddress(v.PublicKey, "osmo")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "cosmos", strings.ToUpper(addr), addr[:len(addr)-1] + "x", other, strings.Repeat("a", 91)} {
		if VerifyADR36(a, bad, v.PublicKey, sig) == nil {
			t.Errorf("accepted address %q", bad)
		}
	}
	var s secp256k1.ModNScalar
	s.SetByteSlice(sig[32:])
	high := bytes.Clone(sig)
	s.Negate().PutBytesUnchecked(high[32:])
	for i, bad := range [][]byte{nil, sig[:63], append(bytes.Clone(sig), 0), make([]byte, 64), bytes.Repeat([]byte{255}, 64), high} {
		if VerifyADR36(a, addr, v.PublicKey, bad) == nil {
			t.Errorf("accepted signature %d", i)
		}
	}
	a.Network = "eip155:1"
	sig, err = SignADR36(a, key, "cosmos")
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyADR36(a, addr, v.PublicKey, sig); err != nil {
		t.Fatal(err)
	}
}

func TestADR36Inputs(t *testing.T) {
	a := opening(t)
	key := bytes.Repeat([]byte{1}, 32)
	pub := secp256k1.PrivKeyFromBytes(key).PubKey()
	for _, bad := range [][]byte{key[:31], append(key, 0), make([]byte, 32), bytes.Repeat([]byte{255}, 32)} {
		if _, err := SignADR36(a, bad, "cosmos"); err == nil {
			t.Error("accepted invalid private key")
		}
	}
	for _, bad := range [][]byte{nil, pub.SerializeUncompressed(), append([]byte{2}, bytes.Repeat([]byte{255}, 32)...)} {
		if _, err := CosmosAddress(bad, "cosmos"); err == nil {
			t.Error("accepted invalid public key")
		}
	}
	for _, bad := range []string{"", "Cosmos", "co smos", strings.Repeat("a", 52)} {
		if _, err := SignADR36(a, key, bad); err == nil {
			t.Errorf("accepted prefix %q", bad)
		}
	}
	a.Summary = "Authorization: Bearer abcdef12345678"
	if _, err := SignADR36(a, key, "cosmos"); err == nil {
		t.Error("signed possible credential")
	}
}

func TestADR36HistoricalBinding(t *testing.T) {
	a := opening(t)
	a.Summary = "Authorization: Bearer abcdef12345678"
	payload, err := a.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	key := secp256k1.PrivKeyFromBytes(bytes.Repeat([]byte{1}, 32))
	addr, err := CosmosAddress(key.PubKey().SerializeCompressed(), "cosmos")
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(adr36Bytes(payload, addr))
	for _, signer := range []*secp256k1.PrivateKey{key, secp256k1.PrivKeyFromBytes(bytes.Repeat([]byte{2}, 32))} {
		sig := ecdsa.SignCompact(signer, hash[:], true)[1:]
		err := VerifyADR36(a, addr, signer.PubKey().SerializeCompressed(), sig)
		if signer == key && err != nil {
			t.Fatal(err)
		}
		if signer != key && err == nil {
			t.Fatal("accepted signature claiming another key's address")
		}
	}
}
