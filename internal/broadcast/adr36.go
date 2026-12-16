package broadcast

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/cosmos/btcutil/bech32"
	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"golang.org/x/crypto/ripemd160"
)

var cosmosPrefix = regexp.MustCompile(`^[a-z][a-z0-9]{0,50}$`)

func CosmosAddress(compressedPubKey []byte, prefix string) (string, error) {
	pub, err := parseCosmosKey(compressedPubKey)
	if err != nil {
		return "", err
	}
	return cosmosAddress(pub, prefix)
}

func parseCosmosKey(compressedPubKey []byte) (*secp256k1.PublicKey, error) {
	if len(compressedPubKey) != secp256k1.PubKeyBytesLenCompressed {
		return nil, errors.New("expected compressed secp256k1 public key")
	}
	return secp256k1.ParsePubKey(compressedPubKey)
}

func cosmosAddress(pub *secp256k1.PublicKey, prefix string) (string, error) {
	if !cosmosPrefix.MatchString(prefix) {
		return "", errors.New("invalid Cosmos address prefix")
	}
	hash := sha256.Sum256(pub.SerializeCompressed())
	h := ripemd160.New()
	h.Write(hash[:])
	return bech32.EncodeFromBase256(prefix, h.Sum(nil))
}

func adr36Bytes(payload []byte, address string) []byte {
	const doc = `{"account_number":"0","chain_id":"","fee":{"amount":[],"gas":"0"},"memo":"","msgs":[{"type":"sign/MsgSignData","value":{"data":"%s","signer":"%s"}}],"sequence":"0"}`
	return fmt.Appendf(nil, doc, base64.StdEncoding.EncodeToString(payload), address)
}

func SignADR36(a Announcement, privateKey []byte, prefix string) ([]byte, error) {
	payload, err := a.PublicationBytes()
	if err != nil {
		return nil, err
	}
	var key secp256k1.PrivateKey
	defer key.Zero()
	if len(privateKey) != secp256k1.PrivKeyBytesLen || key.Key.SetByteSlice(privateKey) || key.Key.IsZero() {
		return nil, errors.New("invalid secp256k1 private key")
	}
	address, err := cosmosAddress(key.PubKey(), prefix)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(adr36Bytes(payload, address))
	return ecdsa.SignCompact(&key, hash[:], true)[1:], nil
}

// VerifyADR36 authenticates canonical bytes. Call CheckNext separately for live acceptance.
func VerifyADR36(a Announcement, address string, compressedPubKey, signature []byte) error {
	payload, err := a.Canonical()
	if err != nil {
		return err
	}
	var r, s secp256k1.ModNScalar
	if len(signature) != 64 || r.SetByteSlice(signature[:32]) || s.SetByteSlice(signature[32:]) || r.IsZero() || s.IsZero() || s.IsOverHalfOrder() {
		return errors.New("invalid ADR-36 signature encoding")
	}
	if len(address) > 90 {
		return errors.New("invalid Cosmos address")
	}
	sep := strings.LastIndexByte(address, '1')
	if sep < 1 {
		return errors.New("invalid Cosmos address")
	}
	pub, err := parseCosmosKey(compressedPubKey)
	if err != nil {
		return err
	}
	expected, err := cosmosAddress(pub, address[:sep])
	if err != nil || address != expected {
		return errors.New("Cosmos address does not match public key")
	}
	hash := sha256.Sum256(adr36Bytes(payload, address))
	if !ecdsa.NewSignature(&r, &s).Verify(hash[:], pub) {
		return errors.New("invalid ADR-36 signature")
	}
	return nil
}
