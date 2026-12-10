package vonage

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The expected values below were computed by a separate Python implementation of
// the algorithm in Vonage's documentation, not by this package.
func sample() url.Values {
	return url.Values{"msisdn": {"15550001"}, "to": {"15559990000"}, "text": {"ACK AB&C=D"}, "messageId": {"0A0000000123ABCD1"},
		"message-timestamp": {"2026-12-10 10:00:00"}, "timestamp": {"1789000000"}, "nonce": {"abc"}, "type": {"text"}}
}

var want = map[string]string{
	"md5hash": "0f3d75ad9c7e85872a94a62c3b802296",
	"md5":     "f34fb2fe4d994a4168fa17c9d15e3b6f",
	"sha1":    "e8b5c889bafbb7a9ed5de8de45f6124363459b65",
	"sha256":  "92c9b38d92dcb7222b8858302013c532c9dfeae5d524ea8f51d40d66b3abf362",
	"sha512":  "9eb844dca8ee05f11cd8d943ae3cbea80c837c2b82ce002e426106f288c2af836bae84fdc7bdb2615bde0f7ca46483630f289b66d0498523eba37c615f1bbada",
}

func TestSMSSignatureMatchesReferenceVectorsForEveryMethod(t *testing.T) {
	for m, w := range want {
		got, err := SMSSignature("sig-secret", m, sample())
		if err != nil || got != w {
			t.Fatalf("%s: got %s err %v", m, got, err)
		}
	}
	if g, _ := SMSSignature("sig-secret", "", sample()); g != want["md5hash"] {
		t.Fatal("the default method is md5hash")
	}
	if _, err := SMSSignature("s", "crc32", sample()); err == nil {
		t.Fatal("unknown method accepted")
	}
	// An existing sig parameter is not part of what is signed.
	p := sample()
	p.Set("sig", "anything")
	if g, _ := SMSSignature("sig-secret", "sha256", p); g != want["sha256"] {
		t.Fatal("sig was included in its own signature")
	}
}

func TestValidSMSFailsClosed(t *testing.T) {
	now := time.Unix(1789000000, 0).Add(time.Minute)
	signed := func(mut func(url.Values)) url.Values {
		p := sample()
		if mut != nil {
			mut(p)
		}
		sig, _ := SMSSignature("sig-secret", "sha256", p)
		p.Set("sig", sig)
		return p
	}
	if !ValidSMS("sig-secret", "sha256", signed(nil), now) {
		t.Fatal("a correctly signed, recent message was rejected")
	}
	if !ValidSMS("sig-secret", "sha256", func() url.Values { p := signed(nil); p.Set("sig", strings.ToUpper(p.Get("sig"))); return p }(), now) {
		t.Fatal("hex case must not matter")
	}
	bad := map[string]bool{
		"wrong secret":      !ValidSMS("other", "sha256", signed(nil), now),
		"wrong method":      !ValidSMS("sig-secret", "sha512", signed(nil), now),
		"no secret set":     !ValidSMS("", "sha256", signed(nil), now),
		"tampered text":     !ValidSMS("sig-secret", "sha256", func() url.Values { p := signed(nil); p.Set("text", "RES"); return p }(), now),
		"no sig":            !ValidSMS("sig-secret", "sha256", sample(), now),
		"stale":             !ValidSMS("sig-secret", "sha256", signed(nil), now.Add(10*time.Minute)),
		"from the future":   !ValidSMS("sig-secret", "sha256", signed(nil), now.Add(-30*time.Minute)),
		"no timestamp":      !ValidSMS("sig-secret", "sha256", signed(func(p url.Values) { p.Del("timestamp") }), now),
		"non-numeric stamp": !ValidSMS("sig-secret", "sha256", signed(func(p url.Values) { p.Set("timestamp", "yesterday") }), now),
		"unknown method":    !ValidSMS("sig-secret", "crc32", signed(nil), now),
		"added parameter":   !ValidSMS("sig-secret", "sha256", func() url.Values { p := signed(nil); p.Set("extra", "1"); return p }(), now),
	}
	for name, rejected := range bad {
		if !rejected {
			t.Errorf("%s was accepted", name)
		}
	}
}

const refJWT = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJpYXQiOiAxNzg5MDAwMDAwLCAianRpIjogImoxIiwgImlzcyI6ICJWb25hZ2UiLCAiYXBpX2tleSI6ICJrMSIsICJwYXlsb2FkX2hhc2giOiAiMDAifQ.m3KazWMmvMPcBk2ietsVc1aTSvn-Iy7kFpW4GRoJrPU"

func TestVerifyHS256AcceptsReferenceTokenAndRejectsEverythingElse(t *testing.T) {
	now := time.Unix(1789000000, 0).Add(time.Minute)
	c, err := VerifyHS256(refJWT, "sig-secret", now)
	if err != nil || c.APIKey != "k1" || c.Issuer != "Vonage" {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := VerifyHS256(refJWT, "other", now); err == nil {
		t.Fatal("wrong secret")
	}
	if _, err := VerifyHS256(refJWT, "", now); err == nil {
		t.Fatal("empty secret must never validate")
	}
	if _, err := VerifyHS256(refJWT, "sig-secret", now.Add(time.Hour)); err == nil {
		t.Fatal("stale token")
	}
	parts := strings.Split(refJWT, ".")
	// alg=none with no signature, and a tampered payload under the original signature.
	none := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." + parts[1] + "."
	if _, err := VerifyHS256(none, "sig-secret", now); err == nil {
		t.Fatal("alg none accepted")
	}
	evil := base64.RawURLEncoding.EncodeToString([]byte(`{"iat":1789000060,"iss":"x"}`))
	if _, err := VerifyHS256(parts[0]+"."+evil+"."+parts[2], "sig-secret", now); err == nil {
		t.Fatal("tampered payload accepted")
	}
	// A token that names another algorithm is refused even when its HMAC is valid.
	rs := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	signing := rs + "." + parts[1]
	mac := hmac.New(sha256.New, []byte("sig-secret"))
	mac.Write([]byte(signing))
	if _, err := VerifyHS256(signing+"."+base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), "sig-secret", now); err == nil {
		t.Fatal("a token claiming RS256 was accepted by the HS256 verifier")
	}
	for _, junk := range []string{"", "a.b", "a.b.c.d", "!!!.???.***"} {
		if _, err := VerifyHS256(junk, "sig-secret", now); err == nil {
			t.Fatalf("%q accepted", junk)
		}
	}
}

func TestSignRS256ProducesAVerifiableApplicationToken(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	parsed, err := ParsePrivateKey(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1789000000, 0)
	tok, err := SignRS256("app-1", parsed, now)
	if err != nil {
		t.Fatal(err)
	}
	p := strings.Split(tok, ".")
	var hdr struct{ Alg, Typ string }
	var cl struct {
		AppID string `json:"application_id"`
		Iat   int64  `json:"iat"`
		Exp   int64  `json:"exp"`
		Jti   string `json:"jti"`
	}
	hb, _ := base64.RawURLEncoding.DecodeString(p[0])
	cb, _ := base64.RawURLEncoding.DecodeString(p[1])
	json.Unmarshal(hb, &hdr)
	json.Unmarshal(cb, &cl)
	if hdr.Alg != "RS256" || cl.AppID != "app-1" || cl.Iat != now.Unix() || cl.Exp <= cl.Iat || len(cl.Jti) != 32 {
		t.Fatalf("%+v %+v", hdr, cl)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(p[2])
	h := sha256.Sum256([]byte(p[0] + "." + p[1]))
	if rsa.VerifyPKCS1v15(&key.PublicKey, 5 /* crypto.SHA256 */, h[:], sig) != nil {
		t.Fatal("signature does not verify against the public key")
	}
	if _, err := ParsePrivateKey([]byte("not pem")); err == nil {
		t.Fatal("garbage accepted")
	}
}
