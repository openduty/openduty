package checks

import (
	"strings"
	"testing"
)

func TestValidateJourney(t *testing.T) {
	step := func(m map[string]any) map[string]any { return m }
	login := step(map[string]any{"name": "login", "method": "POST", "url": "/login", "body": `{"p":"{{secret.pw}}"}`, "extract": map[string]any{"token": "json:$.token"}})
	cfg := func(steps ...any) map[string]any { return map[string]any{"steps": steps} }
	good := []map[string]any{
		cfg(login),
		cfg(login, step(map[string]any{"url": "/me", "headers": map[string]any{"Authorization": "Bearer {{var.token}}"}, "expect_status": []any{200.0}, "json_path": "$.a", "json_equals": "x", "max_ms": 500.0, "timeout_ms": 2000.0})),
		cfg(step(map[string]any{"url": "https://example.com/x"})),
		cfg(step(map[string]any{"url": "/x", "headers": map[string]any{"X-Api-Key": "{{secret.key}}"}})),
		cfg(step(map[string]any{"url": "/x", "extract": map[string]any{"s": "header:X-Session"}})),
	}
	for i, c := range good {
		if err := ValidateConfig("journey", c); err != nil {
			t.Errorf("good %d: %v", i, err)
		}
	}
	long := make([]any, 11)
	for i := range long {
		long[i] = step(map[string]any{"url": "/x"})
	}
	bad := []struct {
		name string
		cfg  map[string]any
		want string
	}{
		{"no steps", map[string]any{}, "1-10 steps"},
		{"empty", cfg(), "1-10 steps"},
		{"too many", map[string]any{"steps": long}, "1-10 steps"},
		{"not object", cfg("x"), "must be an object"},
		{"unknown key", cfg(step(map[string]any{"url": "/x", "keywrod": "a"})), "not an option for a journey step"},
		{"no url", cfg(step(map[string]any{"name": "a"})), "url is required"},
		{"relative url", cfg(step(map[string]any{"url": "login"})), "path starting with /"},
		{"credentials in url", cfg(step(map[string]any{"url": "https://u:p@example.com/"})), "path starting with /"},
		{"bad method", cfg(step(map[string]any{"url": "/x", "method": "FETCH"})), "method must be one of"},
		{"bad status", cfg(step(map[string]any{"url": "/x", "expect_status": []any{99.0}})), "not an HTTP status code"},
		{"status not list", cfg(step(map[string]any{"url": "/x", "expect_status": 200.0})), "list of 1-20"},
		{"equals without path", cfg(step(map[string]any{"url": "/x", "json_equals": "a"})), "needs json_path"},
		{"equals object", cfg(step(map[string]any{"url": "/x", "json_path": "$.a", "json_equals": map[string]any{}})), "string, number or true/false"},
		{"timeout range", cfg(step(map[string]any{"url": "/x", "timeout_ms": 0.0})), "from 1 to 60000"},
		{"max_ms range", cfg(step(map[string]any{"url": "/x", "max_ms": 60001.0})), "from 1 to 60000"},
		{"literal credential", cfg(step(map[string]any{"url": "/x", "headers": map[string]any{"Authorization": "Bearer abc"}})), "looks like a credential"},
		{"literal api key", cfg(step(map[string]any{"url": "/x", "headers": map[string]any{"X-Api-Key": "abc"}})), "looks like a credential"},
		{"host header", cfg(step(map[string]any{"url": "/x", "headers": map[string]any{"Host": "evil"}})), "Host header"},
		{"header line break", cfg(step(map[string]any{"url": "/x", "headers": map[string]any{"X-A": "a\nb"}})), "invalid"},
		{"var before extract", cfg(step(map[string]any{"url": "/x?t={{var.token}}"})), "no earlier step extracts"},
		{"var in same step", cfg(step(map[string]any{"url": "/x", "headers": map[string]any{"X-A": "{{var.t}}"}, "extract": map[string]any{"t": "json:$.t"}})), "no earlier step extracts"},
		{"var in body", cfg(step(map[string]any{"url": "/x", "body": "{{var.nope}}"})), "no earlier step extracts"},
		{"extract source", cfg(step(map[string]any{"url": "/x", "extract": map[string]any{"t": "cookie:sid"}})), "must be like"},
		{"extract name", cfg(step(map[string]any{"url": "/x", "extract": map[string]any{"1bad": "json:$.t"}})), "must be like"},
		{"extract empty", cfg(step(map[string]any{"url": "/x", "extract": map[string]any{}})), "1-10 variables"},
		{"top level typo", map[string]any{"steps": cfg(step(map[string]any{"url": "/x"}))["steps"], "stepz": 1.0}, "not an option for journey"},
	}
	for _, c := range bad {
		err := ValidateConfig("journey", c.cfg)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want it to mention %q", c.name, err, c.want)
		}
	}
	// The variable is available to every later step, not only the next one.
	if err := ValidateConfig("journey", cfg(login, step(map[string]any{"url": "/a"}), step(map[string]any{"url": "/b?t={{var.token}}"}))); err != nil {
		t.Fatal(err)
	}
	// Other kinds do not take steps.
	if err := ValidateConfig("http", cfg(login)); err == nil {
		t.Fatal("http must not accept steps")
	}
	if MinProtocol("journey") != 4 || MinProtocol("http") != 0 {
		t.Fatal("a journey needs an agent that speaks protocol 4")
	}
}

func TestJourneySecretVariables(t *testing.T) {
	s := Secrets{Vars: map[string]string{"pw": "hunter2-hunter2", "api_key": "k-123"}}
	if s.Empty() {
		t.Fatal("variables are secrets")
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	sum := s.Summary()
	if names := sum["var_names"].([]string); len(names) != 2 || names[0] != "api_key" || names[1] != "pw" {
		t.Fatalf("%v", sum)
	}
	for _, v := range sum {
		if strings.Contains(strings.ToLower(strings.TrimSpace(strings.Join(toStrings(v), ","))), "hunter2") {
			t.Fatal("summary reveals a value")
		}
	}
	m := s.Merge(map[string]any{"steps": []any{}})
	if m["secret_vars"].(map[string]any)["pw"] != "hunter2-hunter2" {
		t.Fatalf("%v", m)
	}
	if _, has := (Secrets{}).Merge(map[string]any{})["secret_vars"]; has {
		t.Fatal("no variables, no secret_vars")
	}
	for name, v := range map[string]Secrets{
		"bad name":   {Vars: map[string]string{"1x": "a"}},
		"dash":       {Vars: map[string]string{"a-b": "a"}},
		"empty":      {Vars: map[string]string{"a": ""}},
		"line break": {Vars: map[string]string{"a": "x\ny"}},
		"too long":   {Vars: map[string]string{"a": strings.Repeat("x", 4097)}},
	} {
		if v.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	many := Secrets{Vars: map[string]string{}}
	for i := 0; i < 11; i++ {
		many.Vars[string(rune('a'+i))+"x"] = "v"
	}
	if many.Validate() == nil {
		t.Fatal("more than 10 variables accepted")
	}
}

func toStrings(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case string:
		return []string{x}
	}
	return nil
}
