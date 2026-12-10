package sealed

import (
	"bytes"
	"testing"
	"time"
)

func TestSealRoundTripAndBinding(t *testing.T) {
	key := Key([]byte("signing secret"))
	now := time.Unix(1_700_000_000, 0)
	box, err := Seal(key, "totp", []byte("seed"), 0, now)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(box, []byte("seed")) {
		t.Fatal("plaintext visible in the sealed value")
	}
	if got, err := Open(key, "totp", box, now); err != nil || string(got) != "seed" {
		t.Fatalf("%q %v", got, err)
	}
	// Never openable under another purpose, another key, or after tampering.
	if _, err := Open(key, "cookie", box, now); err == nil {
		t.Error("opened under another purpose")
	}
	if _, err := Open(Key([]byte("other")), "totp", box, now); err == nil {
		t.Error("opened under another key")
	}
	for i := range box {
		bad := bytes.Clone(box)
		bad[i] ^= 1
		if _, err := Open(key, "totp", bad, now); err == nil {
			t.Fatalf("flipping byte %d still opened", i)
		}
	}
	for _, n := range []int{0, 1, 11, 12, 30} {
		if _, err := Open(key, "totp", box[:n], now); err == nil {
			t.Errorf("a value cut to %d bytes opened", n)
		}
	}
	// Two seals of the same value differ.
	box2, _ := Seal(key, "totp", []byte("seed"), 0, now)
	if bytes.Equal(box, box2) {
		t.Error("nonce reused")
	}
}

func TestSealExpiry(t *testing.T) {
	key := Key([]byte("s"))
	now := time.Unix(1_700_000_000, 0)
	box, _ := Seal(key, "cookie", []byte("x"), 10*time.Minute, now)
	if _, err := Open(key, "cookie", box, now.Add(10*time.Minute)); err != nil {
		t.Errorf("at the deadline: %v", err)
	}
	if _, err := Open(key, "cookie", box, now.Add(10*time.Minute+time.Second)); err == nil {
		t.Error("opened after it expired")
	}
	forever, _ := Seal(key, "totp", []byte("x"), 0, now)
	if _, err := Open(key, "totp", forever, now.Add(100*365*24*time.Hour)); err != nil {
		t.Errorf("a value without a lifetime expired: %v", err)
	}
}

func TestNoSecretNoSealing(t *testing.T) {
	if Key(nil) != nil || Key([]byte{}) != nil {
		t.Fatal("an empty secret must not give a key")
	}
	if _, err := Seal(nil, "p", []byte("x"), 0, time.Now()); err == nil {
		t.Error("sealed without a key")
	}
	if _, err := Open(nil, "p", make([]byte, 64), time.Now()); err == nil {
		t.Error("opened without a key")
	}
	if len(Key([]byte("a"))) != 32 || bytes.Equal(Key([]byte("a")), Key([]byte("b"))) {
		t.Error("keys must be 32 bytes and depend on the secret")
	}
}
