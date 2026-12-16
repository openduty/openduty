package broadcast

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/cosmos/btcutil/bech32"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"golang.org/x/crypto/ripemd160"
)

var cosmosPrefix = regexp.MustCompile("^[a-z][a-z0-9]{0,50}$")

func CosmosAddress(compressedPubKey []byte, prefix string) (string, error) {
	if !cosmosPrefix.MatchString(prefix) {
		return "", errors.New("invalid Cosmos prefix")
	}
	if _, err := parseCompressed(compressedPubKey); err != nil {
		return "", err
	}
	hash := sha256.Sum256(compressedPubKey)
	h := ripemd160.New()
	h.Write(hash[:])
	return bech32.EncodeFromBase256(prefix, h.Sum(nil))
}

func adr36Digest(payload []byte, address string) []byte {
	doc := fmt.Sprintf(`{"account_number":"0","chain_id":"","fee":{"amount":[],"gas":"0"},"memo":"","msgs":[{"type":"sign/MsgSignData","value":{"data":"%s","signer":"%s"}}],"sequence":"0"}`, base64.StdEncoding.EncodeToString(payload), address)
	hash := sha256.Sum256([]byte(doc))
	return hash[:]
}

func SignADR36(a Announcement, privateKey []byte, prefix string) ([]byte, error) {
	b, err := a.PublicationBytes()
	if err != nil {
		return nil, err
	}
	key, err := signingKey(privateKey)
	if err != nil {
		return nil, err
	}
	defer key.Zero()
	address, err := CosmosAddress(key.PubKey().SerializeCompressed(), prefix)
	if err != nil {
		return nil, err
	}
	return ecdsa.SignCompact(key, adr36Digest(b, address), false)[1:], nil
}

func VerifyADR36(a Announcement, address string, compressedPubKey, signature []byte) error {
	b, err := a.Canonical()
	if err != nil {
		return err
	}
	i := strings.LastIndexByte(address, '1')
	if i < 1 {
		return errors.New("invalid Cosmos address")
	}
	got, err := CosmosAddress(compressedPubKey, address[:i])
	if err != nil || got != address {
		return errors.New("wrong Cosmos signer")
	}
	pub, err := parseCompressed(compressedPubKey)
	if err != nil {
		return err
	}
	sig, err := parseSignature(signature, 64)
	if err != nil {
		return err
	}
	if !sig.Verify(adr36Digest(b, address), pub) {
		return errors.New("invalid ADR-36 signature")
	}
	return nil
}
