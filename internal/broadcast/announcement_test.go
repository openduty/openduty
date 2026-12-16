package broadcast

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"testing"
)

const openedHash = "ec12ffc957b3519ecc4c05ebe8b4f70b7ceacdbb56415f92abffa272039b8223"

func opening(t *testing.T) Announcement {
	t.Helper()
	b, err := os.ReadFile("testdata/opened.json")
	if err != nil {
		t.Fatal(err)
	}
	a, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestCanonical(t *testing.T) {
	a := opening(t)
	b, err := a.PublicationBytes()
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(b)) != openedHash || a.Summary != "Zürich & 東京 <RPC> 🚨" {
		t.Fatalf("golden vector mismatch: %v", err)
	}
	for _, bad := range [][]byte{
		append(bytes.Clone(b), '\n'),
		bytes.Replace(b, []byte(`"sequence":1`), []byte(`"sequence":1,"sequence":1`), 1),
		bytes.Replace(b, []byte(`"event":`), []byte(`"note":"private","event":`), 1),
		bytes.Replace(b, []byte(`\u0026`), []byte("&"), 1),
		bytes.Replace(b, []byte("東京"), []byte{0xff}, 1),
		bytes.Repeat([]byte("x"), 8193),
	} {
		if _, err := Parse(bad); err == nil {
			t.Error("accepted malformed or noncanonical bytes")
		}
	}
}

func TestPublication(t *testing.T) {
	a := opening(t)
	a.Network = "eip155:1"
	if _, err := a.PublicationBytes(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Announcement){
		func(a *Announcement) { a.Issuer = "https://user@status.example.org" },
		func(a *Announcement) { a.Issuer = "https://status.example.org?org=other" },
		func(a *Announcement) { a.Network = "eip155:01" },
		func(a *Announcement) { a.Sequence = 1 << 53 },
		func(a *Announcement) { a.Summary = strings.Repeat("x", 1025) },
		func(a *Announcement) { a.Summary = "private\ntext" },
		func(a *Announcement) { a.Summary = "Authorization: Bearer abcdef12345678" },
		func(a *Announcement) { a.Status = "operational" },
		func(a *Announcement) { a.ExpiresAt = a.IssuedAt },
	} {
		x := a
		change(&x)
		if _, err := x.PublicationBytes(); err == nil {
			t.Error("invalid announcement accepted")
		}
	}
}

func TestContinuity(t *testing.T) {
	a := opening(t)
	if a.CheckNext(nil, a.IssuedAt) != nil || a.CheckNext(nil, a.IssuedAt-1) == nil || a.CheckNext(nil, a.ExpiresAt) == nil {
		t.Fatal("validity boundaries")
	}
	b := a
	b.EventID = "ab7c6c12-dd3c-47ac-a59b-e668ff450ec7"
	b.Sequence = 2
	b.Event = "updated"
	b.PreviousEventHash = openedHash
	b.IssuedAt = a.ExpiresAt
	b.ExpiresAt = b.IssuedAt + 60
	if err := b.CheckNext(&a, b.IssuedAt); err != nil {
		t.Fatal(err)
	}
	if b.CheckNext(nil, b.IssuedAt) == nil || b.CheckNext(&b, b.IssuedAt) == nil {
		t.Fatal("accepted gap or replay")
	}
	altered := a
	altered.Summary = "modified"
	if b.CheckNext(&altered, b.IssuedAt) == nil {
		t.Fatal("accepted altered predecessor")
	}
	other := b
	other.Issuer = "https://status.example.org/other"
	if other.CheckNext(&a, b.IssuedAt) == nil {
		t.Fatal("cross-issuer transition")
	}
	b.Event = "resolved"
	b.Status = "operational"
	if err := b.CheckNext(&a, b.IssuedAt); err != nil {
		t.Fatal(err)
	}
	c := b
	c.EventID = "6c0290e3-c6ab-4c18-a8e3-dc49792216ef"
	c.Sequence++
	raw, _ := b.Canonical()
	c.PreviousEventHash = fmt.Sprintf("%x", sha256.Sum256(raw))
	if c.CheckNext(&b, b.IssuedAt) == nil {
		t.Fatal("accepted event after resolution")
	}
}
