package checks

import (
	"encoding/json"
	"strings"
	"testing"
)

func decl(t *testing.T, schema string) Declaration {
	t.Helper()
	d, err := ParseDeclaration("probe", "Probe", "Host", "", schema, []string{"token"})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func cfg(s string) map[string]any {
	var m map[string]any
	_ = json.Unmarshal([]byte(s), &m)
	return m
}

const probeSchema = `{"type":"object","properties":{
  "count":{"type":"integer","minimum":1,"maximum":10},
  "mode":{"type":"string","enum":["fast","slow"]},
  "label":{"type":"string","minLength":2,"maxLength":5},
  "ratio":{"type":"number","minimum":0,"maximum":1},
  "tls":{"type":"boolean"}},"required":["count"]}`

func TestCustomConfigIsCheckedAgainstTheDeclaredSchema(t *testing.T) {
	d := decl(t, probeSchema)
	for _, ok := range []string{`{"count":1}`, `{"count":10,"mode":"slow","label":"ab","ratio":0.5,"tls":true}`} {
		if err := d.ValidateAgainst(cfg(ok)); err != nil {
			t.Errorf("%s should pass: %v", ok, err)
		}
	}
	for cfgJSON, want := range map[string]string{
		`{}`:                            "required",
		`{"count":0}`:                   "at least",
		`{"count":11}`:                  "at most",
		`{"count":1.5}`:                 "whole number",
		`{"count":"3"}`:                 "whole number",
		`{"count":1,"mode":"warp"}`:     "one of",
		`{"count":1,"label":"x"}`:       "at least 2",
		`{"count":1,"label":"toolong"}`: "at most 5",
		`{"count":1,"ratio":2}`:         "at most",
		`{"count":1,"tls":"yes"}`:       "true or false",
		`{"count":1,"extra":1}`:         "not an option",
	} {
		err := d.ValidateAgainst(cfg(cfgJSON))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want an error mentioning %q, got %v", cfgJSON, want, err)
		}
	}
}

func TestDeclarationsOutsideTheSupportedSubsetAreRefused(t *testing.T) {
	bad := map[string]string{
		"nested object":    `{"type":"object","properties":{"a":{"type":"object"}}}`,
		"array":            `{"type":"object","properties":{"a":{"type":"array"}}}`,
		"ref":              `{"type":"object","properties":{"a":{"$ref":"#/x","type":"string"}}}`,
		"pattern":          `{"type":"object","properties":{"a":{"type":"string","pattern":".*"}}}`,
		"top level oneOf":  `{"type":"object","oneOf":[]}`,
		"not an object":    `{"type":"string"}`,
		"not json":         `nope`,
		"required unknown": `{"type":"object","properties":{},"required":["x"]}`,
		"bad prop name":    `{"type":"object","properties":{"Bad-Name":{"type":"string"}}}`,
		"range on string":  `{"type":"object","properties":{"a":{"type":"string","minimum":1}}}`,
		"enum wrong type":  `{"type":"object","properties":{"a":{"type":"integer","enum":["x"]}}}`,
		"too large":        `{"type":"object","properties":{"a":{"type":"string","description":"` + strings.Repeat("x", 9000) + `"}}}`,
	}
	for name, s := range bad {
		if _, err := ParseDeclaration("k", "K", "", "", s, nil); err == nil {
			t.Errorf("%s should be refused", name)
		}
	}
	props := map[string]any{}
	for i := 0; i < 21; i++ {
		props["p"+strings.Repeat("a", i)] = map[string]any{"type": "string"}
	}
	b, _ := json.Marshal(map[string]any{"type": "object", "properties": props})
	if _, err := ParseDeclaration("k", "K", "", "", string(b), nil); err == nil {
		t.Error("more than 20 properties should be refused")
	}
	for _, name := range []string{"", "Upper", "1x", "has space", "custom:x", strings.Repeat("a", 33)} {
		if _, err := ParseDeclaration(name, "K", "", "", "", nil); err == nil {
			t.Errorf("kind name %q should be refused", name)
		}
	}
	if _, err := ParseDeclaration("k", "", "", "", "", nil); err == nil {
		t.Error("a title is required")
	}
	if _, err := ParseDeclaration("k", "K", "", "", "", []string{"a b"}); err == nil {
		t.Error("secret names are restricted")
	}
	if _, err := ParseDeclaration("k", "K", "", "", "", []string{"a", "a"}); err == nil {
		t.Error("repeated secret names are refused")
	}
	if d, err := ParseDeclaration("k", "K", "", "", "", nil); err != nil || d.Kind() != "custom:k" {
		t.Errorf("an empty schema means no options: %v %v", d, err)
	}
}
