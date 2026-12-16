package broadcast

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"golang.org/x/crypto/sha3"
)

const announcementType = "Announcement(string schema,string issuer,string event_id,string incident_id,uint64 sequence,string network,string service,string event,string severity,string status,string summary,uint64 issued_at,uint64 expires_at,string previous_event_hash)"

func keccak256(parts ...[]byte) []byte {
	h := sha3.NewLegacyKeccak256()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

func eip712Digest(a Announcement) []byte {
	str := func(s string) []byte { return keccak256([]byte(s)) }
	number := func(n int64) []byte {
		var word [32]byte
		binary.BigEndian.PutUint64(word[24:], uint64(n))
		return word[:]
	}
	domain := keccak256(str("EIP712Domain(string name,string version)"), str("OpenDuty Incident"), str("1"))
	message := keccak256(str(announcementType), str(a.Schema), str(a.Issuer), str(a.EventID),
		str(a.IncidentID), number(a.Sequence), str(a.Network), str(a.Service), str(a.Event),
		str(a.Severity), str(a.Status), str(a.Summary), number(a.IssuedAt), number(a.ExpiresAt), str(a.PreviousEventHash))
	return keccak256([]byte{0x19, 0x01}, domain, message)
}

// SignEIP712 returns R || S || V with V equal to 27 or 28.
func SignEIP712(a Announcement, privateKey []byte) ([]byte, error) {
	if _, err := a.PublicationBytes(); err != nil {
		return nil, err
	}
	var key secp256k1.PrivateKey
	defer key.Zero()
	if len(privateKey) != 32 || key.Key.SetByteSlice(privateKey) || key.Key.IsZero() {
		return nil, errors.New("invalid secp256k1 private key")
	}
	compact := ecdsa.SignCompact(&key, eip712Digest(a), false)
	if compact[0] > 28 {
		return nil, errors.New("unsupported Ethereum recovery ID")
	}
	return append(compact[1:], compact[0]), nil
}

// VerifyEIP712 requires a trusted address for the expected issuer and network.
// CheckNext handles live delivery and event continuity separately.
func VerifyEIP712(a Announcement, address string, signature []byte) error {
	if _, err := a.Canonical(); err != nil {
		return err
	}
	if len(address) != 42 || !strings.HasPrefix(address, "0x") {
		return errors.New("invalid Ethereum address")
	}
	var s secp256k1.ModNScalar
	if len(signature) != 65 || (signature[64] != 27 && signature[64] != 28) ||
		s.SetByteSlice(signature[32:64]) || s.IsOverHalfOrder() {
		return errors.New("invalid Ethereum signature")
	}
	compact := append([]byte{signature[64]}, signature[:64]...)
	pub, _, err := ecdsa.RecoverCompact(compact, eip712Digest(a))
	if err != nil {
		return err
	}
	if !strings.EqualFold(ethereumAddress(pub), address) {
		return errors.New("unexpected Ethereum signer")
	}
	return nil
}

// EthereumAddress derives a lowercase 0x address from a compressed secp256k1 key.
func EthereumAddress(compressedPubKey []byte) (string, error) {
	if len(compressedPubKey) != secp256k1.PubKeyBytesLenCompressed {
		return "", errors.New("expected compressed secp256k1 key")
	}
	pub, err := secp256k1.ParsePubKey(compressedPubKey)
	if err != nil {
		return "", err
	}
	return ethereumAddress(pub), nil
}

func ethereumAddress(pub *secp256k1.PublicKey) string {
	return "0x" + hex.EncodeToString(keccak256(pub.SerializeUncompressed()[1:])[12:])
}
