package broadcast

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
)

func TestEIP712Vectors(t *testing.T) {
	data, err := os.ReadFile("testdata/eip712.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		PrivateKey, PublicKey, Address string
		Vectors                        []struct{ Network, Digest, Signature, WrongDomain string }
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	decode := func(s string) []byte {
		t.Helper()
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	address, err := EthereumAddress(decode(fixture.PublicKey))
	if err != nil || address != strings.ToLower(fixture.Address) {
		t.Fatalf("address %s: %v", address, err)
	}
	if len(fixture.Vectors) != 2 {
		t.Fatal("missing vectors")
	}
	for _, v := range fixture.Vectors {
		t.Run(v.Network, func(t *testing.T) {
			a := opening(t)
			a.Network = v.Network
			if !bytes.Equal(eip712Digest(a), decode(v.Digest)) {
				t.Fatal("digest mismatch")
			}
			sig, err := SignEIP712(a, decode(fixture.PrivateKey))
			if err != nil || !bytes.Equal(sig, decode(v.Signature)) {
				t.Fatalf("signature mismatch: %v", err)
			}
			if err := VerifyEIP712(a, fixture.Address, sig); err != nil {
				t.Fatal(err)
			}
			if VerifyEIP712(a, address, decode(v.WrongDomain)) == nil {
				t.Fatal("accepted domain version 2")
			}
			if a.CheckNext(nil, a.IssuedAt) != nil || a.CheckNext(&a, a.IssuedAt) == nil || a.CheckNext(nil, a.ExpiresAt) == nil {
				t.Fatal("incorrect live replay or expiry check")
			}
		})
	}
}

func TestEIP712RejectsInvalidInputs(t *testing.T) {
	a := opening(t)
	key := bytes.Repeat([]byte{1}, 32)
	pub := secp256k1.PrivKeyFromBytes(key).PubKey()
	address, err := EthereumAddress(pub.SerializeCompressed())
	if err != nil {
		t.Fatal(err)
	}
	sig, err := SignEIP712(a, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyEIP712(a, address, sig); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{nil, key[:31], append(key, 1), make([]byte, 32), bytes.Repeat([]byte{255}, 32)} {
		if _, err := SignEIP712(a, bad); err == nil {
			t.Error("accepted invalid key")
		}
	}
	for _, bad := range [][]byte{pub.SerializeUncompressed(), make([]byte, 33)} {
		if _, err := EthereumAddress(bad); err == nil {
			t.Error("accepted invalid compressed key")
		}
	}
	for _, bad := range []string{address[2:], "0x" + strings.Repeat("a", 40), "0x" + strings.Repeat("z", 40)} {
		if VerifyEIP712(a, bad, sig) == nil {
			t.Error("accepted wrong address")
		}
	}
	high := bytes.Clone(sig)
	var s secp256k1.ModNScalar
	s.SetByteSlice(high[32:64])
	s.Negate().PutBytesUnchecked(high[32:64])
	high[64] = 55 - high[64]
	corrupt := bytes.Clone(sig)
	corrupt[0] ^= 1
	for _, bad := range [][]byte{nil, sig[:64], append(bytes.Clone(sig), 0), append(bytes.Clone(sig[:64]), 29), append(make([]byte, 64), 27), high, corrupt} {
		if VerifyEIP712(a, address, bad) == nil {
			t.Errorf("accepted signature %x", bad)
		}
	}
	for _, change := range []func(*Announcement){
		func(b *Announcement) { b.Issuer = "https://other.example.org" },
		func(b *Announcement) { b.Network = "eip155:1" },
		func(b *Announcement) { b.Summary += "!" },
		func(b *Announcement) { b.ExpiresAt++ },
	} {
		b := a
		change(&b)
		if _, err := b.Canonical(); err != nil {
			t.Fatal(err)
		}
		if VerifyEIP712(b, address, sig) == nil {
			t.Errorf("accepted tampered announcement %+v", b)
		}
	}
	a.Summary = "Authorization: Bearer abcdef12345678"
	if _, err := SignEIP712(a, key); err == nil {
		t.Fatal("signed possible credential")
	}
}
