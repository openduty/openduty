package totp

import (
	"strings"
	"testing"
	"time"
)

// RFC 6238 Appendix B, SHA-1, secret "12345678901234567890", truncated to six digits.
func TestRFC6238Vectors(t *testing.T) {
	secret := []byte("12345678901234567890")
	for _, c := range []struct {
		unix int64
		want string
	}{
		{59, "287082"}, {1111111109, "081804"}, {1111111111, "050471"},
		{1234567890, "005924"}, {2000000000, "279037"}, {20000000000, "353130"},
	} {
		if got := Code(secret, Step(time.Unix(c.unix, 0))); got != c.want {
			t.Errorf("t=%d: %s, want %s", c.unix, got, c.want)
		}
	}
}

func TestMatchWindowAndReplay(t *testing.T) {
	secret := []byte("12345678901234567890")
	now := time.Unix(1234567890, 0)
	step := Step(now)
	cur, prev, next, far := Code(secret, step), Code(secret, step-1), Code(secret, step+1), Code(secret, step+2)
	wrong := "000000"
	for wrong == cur || wrong == prev || wrong == next {
		wrong = Code([]byte(wrong), 0) // any other six digits
	}

	for name, c := range map[string]struct {
		code string
		want int64
		ok   bool
	}{
		"current":          {cur, step, true},
		"one step late":    {prev, step - 1, true},
		"one step early":   {next, step + 1, true},
		"two steps ahead":  {far, 0, false},
		"two steps behind": {Code(secret, step-2), 0, false},
		"wrong":            {"000000", 0, false},
		"too short":        {cur[:5], 0, false},
		"too long":         {cur + "0", 0, false},
		"empty":            {"", 0, false},
		"letters":          {"abcdef", 0, false},
	} {
		if got, ok := Match(secret, c.code, now, 0); ok != c.ok || (ok && got != c.want) {
			t.Errorf("%s: step %d ok=%v, want %d ok=%v", name, got, ok, c.want, c.ok)
		}
	}
	// Replay: once a step was accepted, that step and every earlier one are refused.
	if _, ok := Match(secret, cur, now, step); ok {
		t.Error("the accepted step was accepted again")
	}
	if _, ok := Match(secret, prev, now, step); ok {
		t.Error("an older step was accepted after a newer one")
	}
	if s, ok := Match(secret, next, now, step); !ok || s != step+1 {
		t.Errorf("a later step must still work: %d %v", s, ok)
	}
	// A different secret never matches.
	if _, ok := Match([]byte("another secret value"), cur, now, 0); ok {
		t.Error("code accepted for the wrong secret")
	}
}

func TestSecretAndURI(t *testing.T) {
	a, _ := NewSecret()
	b, _ := NewSecret()
	if len(a) != SecretBytes || string(a) == string(b) {
		t.Fatal("secrets must be 20 random bytes")
	}
	enc := EncodeSecret(a)
	if strings.ContainsAny(enc, "=\n ") || len(enc) != 32 {
		t.Fatalf("encoded form: %q", enc)
	}
	u := URI("Open Duty", "ann+x@example.test", a)
	for _, want := range []string{"otpauth://totp/Open%20Duty:ann+x@example.test?", "secret=" + enc, "issuer=Open+Duty", "digits=6", "period=30", "algorithm=SHA1"} {
		if !strings.Contains(u, want) {
			t.Errorf("%q missing from %s", want, u)
		}
	}
}

func TestNormalizeAndIsCode(t *testing.T) {
	for in, want := range map[string]string{" 123 456 ": "123456", "123-456": "123456", "\t12 34-56\n": "123456", "abcd-efgh": "abcdefgh"} {
		if got := Normalize(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	for s, want := range map[string]bool{"123456": true, "000000": true, "12345": false, "1234567": false, "12345a": false, "": false, "١٢٣٤٥٦": false} {
		if IsCode(s) != want {
			t.Errorf("IsCode(%q) != %v", s, want)
		}
	}
}
