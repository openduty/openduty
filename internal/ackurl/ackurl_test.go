package ackurl

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSignVerifyRoundTrip(t *testing.T) {
	s := Signer{Secret: []byte("k")}
	now := time.Unix(1_000_000, 0)
	c := Claims{OrgID: "o", IncidentID: "i", UserID: "u", Action: Ack, Expires: now.Add(time.Hour)}
	tok := s.Sign(c)
	got, err := s.Verify(tok, now)
	if err != nil || got.IncidentID != "i" || got.Action != Ack || got.UserID != "u" || got.OrgID != "o" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestVerifyRejectsTamperExpiryWrongKeyAndGarbage(t *testing.T) {
	s := Signer{Secret: []byte("k")}
	now := time.Unix(1_000_000, 0)
	tok := s.Sign(Claims{OrgID: "o", IncidentID: "i", UserID: "u", Action: Ack, Expires: now.Add(time.Hour)})
	if _, err := s.Verify(tok, now.Add(2*time.Hour)); !errors.Is(err, ErrExpired) {
		t.Fatalf("expiry: %v", err)
	}
	if _, err := (Signer{Secret: []byte("other")}).Verify(tok, now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("wrong key: %v", err)
	}
	p, sig, _ := strings.Cut(tok, ".")
	if _, err := s.Verify(p+"x."+sig, now); !errors.Is(err, ErrInvalid) {
		t.Fatalf("tampered payload: %v", err)
	}
	for _, g := range []string{"", ".", "a.b", "nodot"} {
		if _, err := s.Verify(g, now); err == nil {
			t.Fatalf("garbage %q accepted", g)
		}
	}
	if _, err := (Signer{}).Verify(tok, now); err == nil {
		t.Fatal("empty secret accepted")
	}
}

func TestShortTagFitsTelegramAndBindsActionAndIncident(t *testing.T) {
	s := Signer{Secret: []byte("k")}
	inc := "123e4567-e89b-12d3-a456-426614174000"
	tag := s.ShortSign(inc, Resolve)
	if len(tag) > 64 {
		t.Fatalf("callback_data %d bytes > 64", len(tag))
	}
	i, a, err := s.ShortVerify(tag)
	if err != nil || i != inc || a != Resolve {
		t.Fatalf("%v %v %v", i, a, err)
	}
	// Changing the action while keeping the old signature must fail.
	forged := strings.Replace(tag, "resolve", "ack", 1)
	if _, _, err := s.ShortVerify(forged); err == nil {
		t.Fatal("forged action accepted")
	}
}
