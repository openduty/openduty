package hosted

import (
	"strings"
	"testing"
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
