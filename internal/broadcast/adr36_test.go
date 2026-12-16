package broadcast

import (
	"encoding/hex"
	"testing"
)

func TestADR36(t *testing.T) {
	key, pub, addr, digest, sig := signingFixture(t, "adr36")
	got, err := CosmosAddress(pub, "cosmos")
	if err != nil || got != addr {
		t.Fatal(got, err)
	}
	a := opening(t)
	b, _ := a.Canonical()
	if hex.EncodeToString(adr36Digest(b, addr)) != digest {
		t.Fatal("amino digest")
	}
	checkSigner(t, key, sig, func(a Announcement, k []byte) ([]byte, error) { return SignADR36(a, k, "cosmos") }, func(a Announcement, s []byte) error { return VerifyADR36(a, addr, pub, s) })
	raw, _ := hex.DecodeString(sig)
	other, _ := CosmosAddress(pub, "osmo")
	if VerifyADR36(a, other, pub, raw) == nil || VerifyADR36(a, addr, pub[1:], raw) == nil {
		t.Fatal("signer substitution")
	}
}
