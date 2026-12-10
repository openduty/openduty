package mapping

import (
	"strings"
	"testing"
)

func apply(t *testing.T, c Config, body string) Alert {
	t.Helper()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	a, err := c.Apply([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestTemplatePathsIndexesAndMissingFields(t *testing.T) {
	c := Config{Summary: "{{$.alert.name}} on {{$.hosts[1]}} ({{$['odd key']}}) {{$.missing.deeper}}", DedupKey: "$.alert.id"}
	a := apply(t, c, `{"alert":{"name":"Disk full","id":42},"hosts":["a","b"],"odd key":"x"}`)
	if a.Summary != "Disk full on b (x) " || a.DedupKey != "42" || a.Action != "trigger" {
		t.Fatalf("%+v", a)
	}
}

func TestSeverityMapActionResolveAndIgnore(t *testing.T) {
	c := Config{
		Summary: "$.title", DedupKey: "$.id", Severity: "$.priority",
		SeverityMap: map[string]string{"P1": "critical", "P3": "warning"},
		Action:      "$.state", ResolveWhen: []string{"OK", "Recovered"}, IgnoreWhen: []string{"test"},
	}
	if a := apply(t, c, `{"title":"t","id":"1","priority":"p1","state":"alert"}`); a.Severity != "critical" || a.Action != "trigger" {
		t.Fatalf("%+v", a)
	}
	if a := apply(t, c, `{"title":"t","id":"1","priority":"p9","state":"alert"}`); a.Severity != "error" {
		t.Fatalf("unmapped severity must use the default: %+v", a)
	}
	if a := apply(t, c, `{"id":"1","state":"recovered"}`); a.Action != "resolve" || a.DedupKey != "1" {
		t.Fatalf("%+v", a)
	}
	if a := apply(t, c, `{"state":"TEST"}`); !a.Ignored {
		t.Fatalf("%+v", a)
	}
	// A source that already uses our names needs no map.
	if a := apply(t, Config{Summary: "$.t", Severity: "$.s"}, `{"t":"x","s":"Warning"}`); a.Severity != "warning" {
		t.Fatalf("%+v", a)
	}
}

func TestBadPayloadsAreReportedNotGuessed(t *testing.T) {
	c := Config{Summary: "$.title", DedupKey: "$.id", Action: "$.s", ResolveWhen: []string{"ok"}}
	if _, err := c.Apply([]byte(`not json`)); err == nil {
		t.Fatal("invalid JSON accepted")
	}
	if _, err := c.Apply([]byte(`{"id":"1"}`)); err == nil || !strings.Contains(err.Error(), "summary") {
		t.Fatalf("empty summary must be an error: %v", err)
	}
	if _, err := c.Apply([]byte(`{"s":"ok"}`)); err == nil || !strings.Contains(err.Error(), "dedup") {
		t.Fatalf("a resolve that cannot find its incident must be an error: %v", err)
	}
}

func TestValidateRejectsUnsupportedSyntaxAndBadValues(t *testing.T) {
	bad := []Config{
		{},
		{Summary: "$.a[?(@.x==1)]"}, // filters
		{Summary: "$.a[*]"},         // wildcards
		{Summary: "$..a"},           // recursive descent
		{Summary: "{{$.a"},          // unclosed
		{Summary: "$.a", ResolveWhen: []string{"ok"}}, // needs action
		{Summary: "$.a", SeverityMap: map[string]string{"x": "catastrophic"}},
		{Summary: "$." + strings.Repeat("a", 300)},
	}
	for i, c := range bad {
		if c.Validate() == nil {
			t.Fatalf("config %d accepted: %+v", i, c)
		}
	}
}

func TestOutputIsBounded(t *testing.T) {
	a := apply(t, Config{Summary: "$.t"}, `{"t":"`+strings.Repeat("x", 100000)+`"}`)
	if len(a.Summary) != 1024 {
		t.Fatalf("%d", len(a.Summary))
	}
}

func TestTemplateWithNoResolvedFieldIsEmpty(t *testing.T) {
	c := Config{Summary: "{{$.a}} is {{$.b}}"}
	if _, err := c.Apply([]byte(`{"x":1}`)); err == nil {
		t.Fatal("a template that resolved nothing produced an alert")
	}
}
