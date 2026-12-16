package broadcast

import (
	"bytes"
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
)

func TestOneKeyAcrossSchemes(t *testing.T) {
	a := opening(t)
	key := bytes.Repeat([]byte{1}, 32)
	pub := secp256k1.PrivKeyFromBytes(key).PubKey().SerializeCompressed()
	eth, err := EthereumAddress(pub)
	if err != nil {
		t.Fatal(err)
	}
	cosmos, err := CosmosAddress(pub, "cosmos")
	if err != nil {
		t.Fatal(err)
	}
	eip, err := SignEIP712(a, key)
	if err != nil {
		t.Fatal(err)
	}
	adr, err := SignADR36(a, key, "cosmos")
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyEIP712(a, eth, eip); err != nil {
		t.Fatal(err)
	}
	if err := VerifyADR36(a, cosmos, pub, adr); err != nil {
		t.Fatal(err)
	}
}
