package broadcast

import (
	"encoding/hex"
	"errors"
	"strings"

	secp "github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"golang.org/x/crypto/sha3"
)

func keccak(parts ...[]byte) []byte {
	h := sha3.NewLegacyKeccak256()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

func eip712Digest(payload []byte) []byte {
	domain := keccak(keccak([]byte("EIP712Domain(string name,string version)")), keccak([]byte("OpenDuty")), keccak([]byte("1")))
	message := keccak(keccak([]byte("Incident(bytes announcement)")), keccak(payload))
	return keccak([]byte{0x19, 1}, domain, message)
}

func EthereumAddress(compressedPubKey []byte) (string, error) {
	pub, err := parseCompressed(compressedPubKey)
	if err != nil {
		return "", err
	}
	return "0x" + hex.EncodeToString(keccak(pub.SerializeUncompressed()[1:])[12:]), nil
}

func SignEIP712(a Announcement, privateKey []byte) ([]byte, error) {
	b, err := a.PublicationBytes()
	if err != nil {
		return nil, err
	}
	key, err := signingKey(privateKey)
	if err != nil {
		return nil, err
	}
	defer key.Zero()
	sig := ecdsa.SignCompact(key, eip712Digest(b), false)
	if sig[0] > 28 {
		return nil, errors.New("unsupported recovery id")
	}
	return append(sig[1:], sig[0]), nil
}

func VerifyEIP712(a Announcement, address string, signature []byte) error {
	b, err := a.Canonical()
	if err != nil {
		return err
	}
	if _, err := parseSignature(signature, 65); err != nil {
		return err
	}
	if signature[64] != 27 && signature[64] != 28 {
		return errors.New("invalid recovery id")
	}
	pub, _, err := ecdsa.RecoverCompact(append([]byte{signature[64]}, signature[:64]...), eip712Digest(b))
	if err != nil {
		return err
	}
	got, err := EthereumAddress(pub.SerializeCompressed())
	if err != nil || got != strings.ToLower(address) {
		return errors.New("wrong Ethereum signer")
	}
	return nil
}

func parseCompressed(raw []byte) (*secp.PublicKey, error) {
	if len(raw) != 33 {
		return nil, errors.New("expected compressed public key")
	}
	return secp.ParsePubKey(raw)
}

func signingKey(raw []byte) (*secp.PrivateKey, error) {
	var d secp.ModNScalar
	defer d.Zero()
	if len(raw) != 32 || d.SetByteSlice(raw) || d.IsZero() {
		return nil, errors.New("invalid signing key")
	}
	return secp.NewPrivateKey(&d), nil
}

func parseSignature(raw []byte, size int) (*ecdsa.Signature, error) {
	var r, s secp.ModNScalar
	if len(raw) != size || r.SetByteSlice(raw[:32]) || r.IsZero() || s.SetByteSlice(raw[32:64]) || s.IsZero() || s.IsOverHalfOrder() {
		return nil, errors.New("invalid signature")
	}
	return ecdsa.NewSignature(&r, &s), nil
}
