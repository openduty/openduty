package hosted

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseCatalog(t *testing.T) {
	tokA, tokB := "tokA-secret", "tokB-secret"
	c, err := Parse(" eu-west|Frankfurt|" + HashToken(tokA) + " ; us-east|Virginia, US|" + HashToken(tokB) + ";")
	if err != nil || len(c) != 2 {
		t.Fatalf("%v %v", c, err)
	}
	if l, ok := c.Get("us-east"); !ok || l.Name != "Virginia, US" {
		t.Fatalf("%+v", l)
	}
	if _, ok := c.Get("nowhere"); ok {
		t.Fatal("unknown location found")
	}
	if l, ok := c.ByToken(tokA); !ok || l.Slug != "eu-west" {
		t.Fatalf("%+v", l)
	}
	if l, ok := c.ByToken(tokB); !ok || l.Slug != "us-east" {
		t.Fatalf("%+v", l)
	}
	for _, bad := range []string{"", "x", HashToken(tokA), "eu-west", strings.ToUpper(tokA)} {
		if _, ok := c.ByToken(bad); ok {
			t.Errorf("%q was accepted as a token", bad)
		}
	}
	if empty, err := Parse(""); err != nil || len(empty) != 0 {
		t.Fatalf("%v %v", empty, err)
	}
	var none Catalog
	if _, ok := none.ByToken("anything"); ok {
		t.Fatal("an empty catalog accepted a token")
	}
}

func TestParseRejectsMistakes(t *testing.T) {
	h := HashToken("t")
	for name, v := range map[string]string{
		"two fields":   "eu-west|Frankfurt",
		"four fields":  "eu-west|Frankfurt|" + h + "|x",
		"upper slug":   "EU|Frankfurt|" + h,
		"short slug":   "e|Frankfurt|" + h,
		"long slug":    strings.Repeat("a", 25) + "|F|" + h,
		"slug symbols": "eu_west|Frankfurt|" + h,
		"leading dash": "-eu|Frankfurt|" + h,
		"blank name":   "eu-west| |" + h,
		"long name":    "eu-west|" + strings.Repeat("n", 41) + "|" + h,
		"name newline": "eu-west|a\nb|" + h,
		"short hash":   "eu-west|Frankfurt|abcd",
		"not hex":      "eu-west|Frankfurt|" + strings.Repeat("z", 64),
		"raw token":    "eu-west|Frankfurt|sometoken",
		"duplicate":    "eu-west|A|" + h + ";eu-west|B|" + h,
		"long hash":    "eu-west|Frankfurt|" + h + h,
	} {
		if _, err := Parse(v); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A configuration that (by mistake) holds the hash of the empty string must not let an empty bearer token in.
func TestAnEmptyTokenIsNeverAccepted(t *testing.T) {
	c, err := Parse("eu-west|Frankfurt|" + HashToken(""))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.ByToken(""); ok {
		t.Fatal("an empty token was accepted")
	}
}

func TestParseLimits(t *testing.T) {
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	l, err := ParseLimits(get(nil))
	if err != nil || l != (Limits{}) || l.With() != Defaults {
		t.Fatalf("%+v %v", l, err)
	}
	l, err = ParseLimits(get(map[string]string{"OPENDUTY_HOSTED_MAX_LOCATIONS": " 30 ", "OPENDUTY_HOSTED_MAX_CHECKS": "100", "OPENDUTY_HOSTED_MAX_DOMAINS": "1000"}))
	if err != nil || l != (Limits{30, 100, 1000}) {
		t.Fatalf("%+v %v", l, err)
	}
	if got := (Limits{Locations: 7}).With(); got.Locations != 7 || got.Checks != Defaults.Checks || got.Domains != Defaults.Domains {
		t.Fatalf("%+v", got)
	}
	for _, env := range []string{"OPENDUTY_HOSTED_MAX_LOCATIONS", "OPENDUTY_HOSTED_MAX_CHECKS", "OPENDUTY_HOSTED_MAX_DOMAINS"} {
		for _, bad := range []string{"0", "-1", "1001", "many", "1.5"} {
			if _, err := ParseLimits(get(map[string]string{env: bad})); err == nil || !strings.Contains(err.Error(), env) {
				t.Errorf("%s=%q: %v", env, bad, err)
			}
		}
	}
}

func TestSourceFirstLoadMustSucceed(t *testing.T) {
	if _, err := NewSource(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("a missing file was accepted")
	}
	p := filepath.Join(t.TempDir(), "bad")
	_ = os.WriteFile(p, []byte("x|y"), 0o600)
	if _, err := NewSource(p); err == nil {
		t.Fatal("a bad file was accepted")
	}
	// Comments, blank lines and ";" all work.
	p2 := filepath.Join(t.TempDir(), "ok")
	h := HashToken("a")
	_ = os.WriteFile(p2, []byte("# c\n\naa-1|A|"+h+";bb-2|B|"+HashToken("b")+"\n   # indented comment\ncc-3|C|"+HashToken("c")+"\n"), 0o600)
	s, err := NewSource(p2)
	if err != nil || len(s.Catalog()) != 3 {
		t.Fatalf("%v %v", s, err)
	}
}

func TestSourceNoticesAChangeOfSizeAndDoesNotLookTooOften(t *testing.T) {
	p := filepath.Join(t.TempDir(), "l")
	a, b := "aa-1|A|"+HashToken("a"), "bb-2|B|"+HashToken("b")
	_ = os.WriteFile(p, []byte(a+"\n"), 0o600)
	fixed := time.Unix(1_700_000_000, 0)
	_ = os.Chtimes(p, fixed, fixed)
	s, err := NewSource(p)
	if err != nil {
		t.Fatal(err)
	}
	s.Every = time.Hour
	_ = os.WriteFile(p, []byte(a+"\n"+b+"\n"), 0o600)
	_ = os.Chtimes(p, fixed, fixed) // same modification time, different size
	if n := len(s.Catalog()); n != 1 {
		t.Fatalf("looked at the file again within the interval: %d locations", n)
	}
	s.Every = time.Nanosecond
	if n := len(s.Catalog()); n != 2 {
		t.Fatalf("a change of size was not noticed: %d locations", n)
	}
}
