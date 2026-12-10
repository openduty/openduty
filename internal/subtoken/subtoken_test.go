package subtoken

import (
	"bytes"
	"strings"
	"testing"
)

const id = "0b9f3c1e-2a4d-4e6b-8c7d-1f2e3a4b5c6d"

var key = []byte("a-test-secret")

func TestRoundTripAndPurposeSeparation(t *testing.T) {
	tok := Sign(key, Confirm, id)
	if tok == "" || !strings.HasPrefix(tok, id+".") {
		t.Fatalf("token %q", tok)
	}
	if got, ok := Verify(key, Confirm, tok); !ok || got != id {
		t.Fatalf("verify: %q %v", got, ok)
	}
	if _, ok := Verify(key, Unsubscribe, tok); ok {
		t.Fatal("a confirm link must not unsubscribe")
	}
	if Sign(key, Confirm, id) == Sign(key, Unsubscribe, id) {
		t.Fatal("the two purposes share a MAC")
	}
	if Sign(key, Confirm, id) != tok {
		t.Fatal("not deterministic")
	}
}

func TestVerifyRejectsAnythingElse(t *testing.T) {
	tok := Sign(key, Confirm, id)
	other := "1b9f3c1e-2a4d-4e6b-8c7d-1f2e3a4b5c6d"
	for name, bad := range map[string]string{
		"empty":            "",
		"no mac":           id + ".",
		"no dot":           id + "-" + tok[len(id)+1:],
		"another id":       other + tok[len(id):],
		"altered mac":      tok[:len(tok)-1] + flipLast(tok),
		"truncated":        tok[:len(tok)-1],
		"extended":         tok + "A",
		"whitespace":       " " + tok,
		"upper-case id":    strings.ToUpper(id) + tok[len(id):],
		"not a uuid":       strings.Repeat("x", 36) + tok[len(id):],
		"wrong secret":     Sign([]byte("another-secret"), Confirm, id),
		"mac for other id": id + "." + Sign(key, Confirm, other)[len(other)+1:],
	} {
		if _, ok := Verify(key, Confirm, bad); ok {
			t.Errorf("%s: accepted %q", name, bad)
		}
	}
}

func flipLast(s string) string {
	if s[len(s)-1] == 'A' {
		return "B"
	}
	return "A"
}

func TestNoSecretMeansNoTokens(t *testing.T) {
	if Sign(nil, Confirm, id) != "" || Sign([]byte{}, Confirm, id) != "" {
		t.Fatal("signed without a secret")
	}
	if _, ok := Verify(nil, Confirm, Sign(key, Confirm, id)); ok {
		t.Fatal("verified without a secret")
	}
	if _, ok := Verify([]byte{}, Confirm, id+"."+strings.Repeat("A", 22)); ok {
		t.Fatal("verified with an empty secret")
	}
	if Sign(key, Confirm, "not-a-uuid") != "" {
		t.Fatal("signed something that is not an id")
	}
}

func TestHashSeparatesKindsAndSecrets(t *testing.T) {
	a := Hash(key, "ip", "203.0.113.9")
	if !bytes.Equal(a, Hash(key, "ip", "203.0.113.9")) {
		t.Fatal("not deterministic")
	}
	if bytes.Equal(a, Hash(key, "addr", "203.0.113.9")) {
		t.Fatal("kinds collide")
	}
	if bytes.Equal(a, Hash([]byte("other"), "ip", "203.0.113.9")) {
		t.Fatal("secrets collide")
	}
	if bytes.Equal(a, Hash(key, "ip", "203.0.113.10")) {
		t.Fatal("values collide")
	}
	if len(a) != 32 {
		t.Fatal(len(a))
	}
}

func TestSignOnlyAcceptsLowerCaseHexIds(t *testing.T) {
	for _, bad := range []string{strings.Repeat("x", 36), strings.ToUpper(id), "0b9f3c1e-2a4d-4e6b-8c7d-1f2e3a4b5c6", id + "0", "0b9f3c1e_2a4d_4e6b_8c7d_1f2e3a4b5c6d"} {
		if Sign(key, Confirm, bad) != "" {
			t.Errorf("signed %q", bad)
		}
	}
}

func TestAMACMadeWithAnEmptyKeyIsNeverAccepted(t *testing.T) {
	forged := id + "." + mac(nil, Confirm, id)
	if _, ok := Verify(nil, Confirm, forged); ok {
		t.Fatal("accepted a token when no secret is configured")
	}
	if _, ok := Verify([]byte{}, Confirm, forged); ok {
		t.Fatal("accepted a token when the secret is empty")
	}
}

func TestMACIsAtLeast128Bits(t *testing.T) {
	tok := Sign(key, Confirm, id)
	if n := len(tok) - len(id) - 1; n != 22 { // 16 bytes in unpadded base64url
		t.Fatalf("MAC text is %d characters", n)
	}
}
