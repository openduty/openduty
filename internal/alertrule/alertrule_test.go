package alertrule

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func payload(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

var sample = func(t *testing.T) Alert {
	return Alert{Source: "alertmanager", Severity: "Critical", Summary: "High error rate on checkout-api", Urgency: "high", DedupKey: "k1",
		Payload: payload(t, `{"labels":{"alertname":"HighErrorRate","cluster":"eu-1","env":"prod"},"items":[{"n":"a"},{"n":"b"}],"count":7}`)}
}

func TestConditionOperators(t *testing.T) {
	a := sample(t)
	cases := []struct {
		name string
		c    Condition
		want bool
	}{
		{"eq ignores case", Condition{"severity", "eq", "critical"}, true},
		{"eq differs", Condition{"severity", "eq", "warning"}, false},
		{"ne", Condition{"severity", "ne", "warning"}, true},
		{"ne same value", Condition{"severity", "ne", "CRITICAL"}, false},
		{"contains ignores case", Condition{"summary", "contains", "ERROR RATE"}, true},
		{"contains miss", Condition{"summary", "contains", "latency"}, false},
		{"not_contains", Condition{"summary", "not_contains", "latency"}, true},
		{"not_contains hit", Condition{"summary", "not_contains", "checkout"}, false},
		{"regex", Condition{"summary", "regex", `^High .* on checkout-\w+$`}, true},
		{"regex is case sensitive", Condition{"summary", "regex", `^high`}, false},
		{"regex can opt out", Condition{"summary", "regex", `(?i)^high`}, true},
		{"payload path eq", Condition{"$.labels.cluster", "eq", "eu-1"}, true},
		{"payload path wrong", Condition{"$.labels.cluster", "eq", "us-1"}, false},
		{"payload index", Condition{"$.items[1].n", "eq", "b"}, true},
		{"payload number as text", Condition{"$.count", "eq", "7"}, true},
		{"exists present", Condition{"$.labels.env", "exists", ""}, true},
		{"exists absent", Condition{"$.labels.team", "exists", ""}, false},
		{"missing field: eq is false", Condition{"$.labels.team", "eq", "x"}, false},
		{"missing field: ne is true", Condition{"$.labels.team", "ne", "x"}, true},
		{"missing field: not_contains is true", Condition{"$.labels.team", "not_contains", "x"}, true},
		{"builtin exists", Condition{"dedup_key", "exists", ""}, true},
		{"unknown operator never matches", Condition{"source", "approx", "x"}, false},
	}
	for _, c := range cases {
		if got := c.c.holds(a); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
	empty := Alert{Source: "x"}
	if (Condition{"summary", "exists", ""}).holds(empty) {
		t.Error("an empty builtin field does not exist")
	}
}

func TestRuleNeedsEveryConditionAndNoConditionsMatchesAll(t *testing.T) {
	a := sample(t)
	both := Rule{Conditions: []Condition{{"severity", "eq", "critical"}, {"$.labels.env", "eq", "prod"}}}
	if !both.Matches(a) {
		t.Fatal("both hold")
	}
	one := Rule{Conditions: []Condition{{"severity", "eq", "critical"}, {"$.labels.env", "eq", "staging"}}}
	if one.Matches(a) {
		t.Fatal("one fails, so the rule does not match")
	}
	if !(Rule{}).Matches(a) {
		t.Fatal("no conditions matches everything")
	}
}

func TestFirstMatchOrderEnabledAndExpiry(t *testing.T) {
	a := sample(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	match := []Condition{{"source", "eq", "alertmanager"}}
	rules := []Rule{
		{ID: "off", Enabled: false, Conditions: match},
		{ID: "expired", Enabled: true, Conditions: match, ExpiresAt: &past},
		{ID: "miss", Enabled: true, Conditions: []Condition{{"source", "eq", "nope"}}},
		{ID: "first", Enabled: true, Conditions: match, ExpiresAt: &future},
		{ID: "second", Enabled: true, Conditions: match},
	}
	if r := FirstMatch(rules, a, now); r == nil || r.ID != "first" {
		t.Fatalf("got %+v", r)
	}
	if r := FirstMatch(rules[:3], a, now); r != nil {
		t.Fatalf("disabled, expired and non-matching rules must be skipped, got %s", r.ID)
	}
	if FirstMatch(nil, a, now) != nil {
		t.Fatal("no rules")
	}
	// A rule expiring exactly now is no longer active.
	at := now
	if (Rule{Enabled: true, ExpiresAt: &at}).Active(now) {
		t.Fatal("expires_at is exclusive")
	}
}

func TestGroupKey(t *testing.T) {
	a := sample(t)
	r := Rule{GroupBy: []string{"$.labels.alertname", "$.labels.cluster"}}
	k := r.GroupKey(a)
	if len(k) != 32 || k != r.GroupKey(a) {
		t.Fatalf("stable and fixed length: %q", k)
	}
	b := sample(t)
	b.Summary, b.DedupKey = "something else entirely", "k2" // not in group_by
	if r.GroupKey(b) != k {
		t.Fatal("fields outside group_by must not change the key")
	}
	c := sample(t)
	c.Payload = payload(t, `{"labels":{"alertname":"HighErrorRate","cluster":"us-1"}}`)
	if r.GroupKey(c) == k {
		t.Fatal("a different cluster is a different group")
	}
	// Length prefixes: ("a","bc") must differ from ("ab","c").
	x := Rule{GroupBy: []string{"source", "severity"}}
	if x.GroupKey(Alert{Source: "a", Severity: "bc"}) == x.GroupKey(Alert{Source: "ab", Severity: "c"}) {
		t.Fatal("field boundaries must be part of the key")
	}
	// Alerts missing a field group together, and apart from those that have it.
	if x.GroupKey(Alert{Source: "a"}) != x.GroupKey(Alert{Source: "a"}) || x.GroupKey(Alert{Source: "a"}) == x.GroupKey(Alert{Source: "a", Severity: "x"}) {
		t.Fatal("missing fields")
	}
	if (Rule{GroupBy: []string{"source"}}).GroupKey(Alert{Source: "a"}) == (Rule{GroupBy: []string{"severity"}}).GroupKey(Alert{Severity: "a"}) {
		// Same value, different field: allowed to collide only if the keys are equal by construction.
		// They are, because the key is over values, which is why a rule's id is part of the fingerprint.
		t.Log("keys are over values; the rule id keeps rules apart")
	}
}

func TestValidate(t *testing.T) {
	ok := func(r Rule) Rule { r.Name = "r"; return r }
	cond := []Condition{{"severity", "eq", "info"}}
	good := []Rule{
		ok(Rule{Action: "suppress", Conditions: cond}),
		ok(Rule{Action: "apply", SetUrgency: "low"}),
		ok(Rule{Action: "apply", SetSeverity: "warning", Conditions: cond}),
		ok(Rule{Action: "apply", RouteServiceID: "svc-b", ServiceID: "svc-a"}),
		ok(Rule{Action: "apply", GroupBy: []string{"source", "$.labels.cluster"}}),
		ok(Rule{Action: "apply", SetUrgency: "high", Conditions: []Condition{{"$.labels.team", "exists", ""}, {"summary", "regex", `^disk .* full$`}}}),
	}
	for i, r := range good {
		if err := r.Validate(); err != nil {
			t.Errorf("good[%d]: %v", i, err)
		}
	}
	long := strings.Repeat("a", 81)
	many := make([]Condition, MaxConditions+1)
	for i := range many {
		many[i] = Condition{"source", "eq", "x"}
	}
	bad := map[string]Rule{
		"empty name":                 {Name: "", Action: "suppress", Conditions: cond},
		"blank name":                 {Name: "  ", Action: "suppress", Conditions: cond},
		"long name":                  {Name: long, Action: "suppress", Conditions: cond},
		"unknown action":             ok(Rule{Action: "delete", Conditions: cond}),
		"suppress with no condition": ok(Rule{Action: "suppress"}),
		"suppress that also routes":  ok(Rule{Action: "suppress", Conditions: cond, RouteServiceID: "x"}),
		"suppress that also groups":  ok(Rule{Action: "suppress", Conditions: cond, GroupBy: []string{"source"}}),
		"apply that does nothing":    ok(Rule{Action: "apply", Conditions: cond}),
		"bad urgency":                ok(Rule{Action: "apply", SetUrgency: "medium"}),
		"bad severity":               ok(Rule{Action: "apply", SetSeverity: "fatal"}),
		"route to itself":            ok(Rule{Action: "apply", ServiceID: "s", RouteServiceID: "s"}),
		"too many group fields":      ok(Rule{Action: "apply", GroupBy: []string{"source", "severity", "summary", "urgency", "dedup_key", "$.a"}}),
		"group field twice":          ok(Rule{Action: "apply", GroupBy: []string{"source", "source"}}),
		"group field unknown":        ok(Rule{Action: "apply", GroupBy: []string{"colour"}}),
		"group path invalid":         ok(Rule{Action: "apply", GroupBy: []string{"$.a[*]"}}),
		"too many conditions":        ok(Rule{Action: "suppress", Conditions: many}),
		"unknown field":              ok(Rule{Action: "suppress", Conditions: []Condition{{"colour", "eq", "x"}}}),
		"bad payload path":           ok(Rule{Action: "suppress", Conditions: []Condition{{"$.a[?(@.b)]", "eq", "x"}}}),
		"unknown operator":           ok(Rule{Action: "suppress", Conditions: []Condition{{"source", "like", "x"}}}),
		"missing value":              ok(Rule{Action: "suppress", Conditions: []Condition{{"source", "eq", ""}}}),
		"exists with a value":        ok(Rule{Action: "suppress", Conditions: []Condition{{"source", "exists", "x"}}}),
		"invalid regex":              ok(Rule{Action: "suppress", Conditions: []Condition{{"summary", "regex", "("}}}),
		"overlong regex":             ok(Rule{Action: "suppress", Conditions: []Condition{{"summary", "regex", strings.Repeat("a", 257)}}}),
		"overlong value":             ok(Rule{Action: "suppress", Conditions: []Condition{{"summary", "eq", strings.Repeat("a", 513)}}}),
	}
	for name, r := range bad {
		if err := r.Validate(); err == nil {
			t.Errorf("%s should be rejected", name)
		}
	}
}

func TestRegexCannotHangTheEngine(t *testing.T) {
	// A classic catastrophic pattern against a long input. RE2 is linear time.
	r := Rule{Conditions: []Condition{{"summary", "regex", `^(a+)+$`}}}
	a := Alert{Summary: strings.Repeat("a", 4000) + "!"}
	done := make(chan bool, 1)
	go func() { done <- r.Matches(a) }()
	select {
	case m := <-done:
		if m {
			t.Fatal("must not match")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("regex evaluation did not finish")
	}
}
