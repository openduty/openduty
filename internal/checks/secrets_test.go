package checks

import (
	"bytes"
	"strings"
	"testing"
)

func testBox(t *testing.T) *Box {
	t.Helper()
	b, err := NewBox(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSecretsRoundTripAreBoundToTheirCheckAndNeverPlaintext(t *testing.T) {
	b := testBox(t)
	in := Secrets{BearerToken: "tok-very-secret", Headers: map[string]string{"X-Api-Key": "k-123"}}
	blob, err := b.Seal("check-1", in)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(blob, []byte("tok-very-secret")) || bytes.Contains(blob, []byte("k-123")) {
		t.Fatal("ciphertext contains the secret")
	}
	out, err := b.Open("check-1", blob)
	if err != nil || out.BearerToken != "tok-very-secret" || out.Headers["X-Api-Key"] != "k-123" {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := b.Open("check-2", blob); err == nil {
		t.Fatal("a ciphertext copied onto another check opened")
	}
	other, _ := NewBox(bytes.Repeat([]byte{8}, 32))
	if _, err := other.Open("check-1", blob); err == nil {
		t.Fatal("opened with the wrong key")
	}
	if _, err := (*Box)(nil).Seal("c", in); err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("a missing key must say so, not store plaintext: %v", err)
	}
	// Same input, different ciphertext (fresh nonce).
	blob2, _ := b.Seal("check-1", in)
	if bytes.Equal(blob, blob2) {
		t.Fatal("nonce reused")
	}
}

func TestSummaryRevealsNamesNotValues(t *testing.T) {
	s := Secrets{BasicAuth: &BasicAuth{Username: "u", Password: "hunter2"}, Headers: map[string]string{"X-Token": "abc"}}
	sum := s.Summary()
	if sum["basic_auth"] != true || sum["bearer_token"] != false {
		t.Fatalf("%v", sum)
	}
	if got := sum["header_names"].([]string); len(got) != 1 || got[0] != "X-Token" {
		t.Fatalf("%v", got)
	}
}

func TestMergeDoesNotMutateAndMarksSecretHeaders(t *testing.T) {
	cfg := map[string]any{"headers": map[string]any{"Accept": "json"}, "keyword": "ok"}
	out := (Secrets{Headers: map[string]string{"X-Api-Key": "k"}, BearerToken: "t"}).Merge(cfg)
	if _, leaked := cfg["bearer_token"]; leaked {
		t.Fatal("input config mutated")
	}
	h := out["headers"].(map[string]any)
	if h["Accept"] != "json" || h["X-Api-Key"] != "k" || out["bearer_token"] != "t" || out["keyword"] != "ok" {
		t.Fatalf("%v", out)
	}
	if names := out["secret_headers"].([]any); len(names) != 1 || names[0] != "X-Api-Key" {
		t.Fatalf("%v", names)
	}
}

func TestSecretsValidation(t *testing.T) {
	bad := []Secrets{
		{BasicAuth: &BasicAuth{Username: "", Password: "p"}},
		{BasicAuth: &BasicAuth{Username: "a:b", Password: "p"}},
		{BearerToken: "x\r\nInjected: 1"},
		{BearerToken: "t", BasicAuth: &BasicAuth{Username: "u", Password: "p"}},
		{Headers: map[string]string{"Bad Name": "v"}},
		{Headers: map[string]string{"X-A": "v\r\nX-B: 1"}},
		{BearerToken: "t", Headers: map[string]string{"Authorization": "x"}},
	}
	for i, s := range bad {
		if s.Validate() == nil {
			t.Fatalf("secrets %d accepted: %+v", i, s)
		}
	}
	if err := (Secrets{BasicAuth: &BasicAuth{Username: "u", Password: "p"}, Headers: map[string]string{"X-Api-Key": "k"}}).Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestBoxFromEnvPrefersExplicitKeyAndNeedsOneOfThem(t *testing.T) {
	if b, err := BoxFromEnv("", ""); b != nil || err != nil {
		t.Fatalf("no key and no signing secret must disable secrets, got %v %v", b, err)
	}
	if _, err := BoxFromEnv("not-base64!!", "s"); err == nil {
		t.Fatal("bad key accepted")
	}
	a, _ := BoxFromEnv("", "signing")
	b, _ := BoxFromEnv("", "signing")
	blob, _ := a.Seal("c", Secrets{BearerToken: "t"})
	if _, err := b.Open("c", blob); err != nil {
		t.Fatalf("derived key must be stable across restarts: %v", err)
	}
}

func TestConfigValidationRejectsTyposSecretsInConfigAndBadAssertions(t *testing.T) {
	ok := map[string]any{"method": "post", "keyword": "ok", "expect_status": []any{float64(200), float64(204)},
		"json_path": "$.status", "json_equals": "up", "headers": map[string]any{"Accept": "application/json"}, "follow_redirects": false}
	if err := ValidateConfig("http", ok); err != nil {
		t.Fatal(err)
	}
	bad := []struct {
		kind string
		cfg  map[string]any
		want string
	}{
		{"http", map[string]any{"keywrod": "x"}, "not an option"},
		{"tcp", map[string]any{"keyword": "x"}, "not an option"},
		{"http", map[string]any{"expect_status": []any{float64(99)}}, "not an HTTP status"},
		{"http", map[string]any{"expect_status": "200"}, "list"},
		{"http", map[string]any{"method": "TRACE"}, "method"},
		{"http", map[string]any{"json_equals": "x"}, "json_path"},
		{"http", map[string]any{"headers": map[string]any{"Authorization": "Bearer abc"}}, "secrets.headers"},
		{"http", map[string]any{"headers": map[string]any{"X-Api-Key": "abc"}}, "secrets.headers"},
		{"http", map[string]any{"headers": map[string]any{"Cookie": "s=1"}}, "secrets.headers"},
		{"http", map[string]any{"headers": map[string]any{"Host": "evil"}}, "Host"},
		{"http", map[string]any{"headers": map[string]any{"X-A": "v\r\nX-B: 1"}}, "invalid"},
		{"http", map[string]any{"keyword": strings.Repeat("a", 600)}, "keyword"},
		{"http", map[string]any{"follow_redirects": "no"}, "true or false"},
	}
	for i, c := range bad {
		err := ValidateConfig(c.kind, c.cfg)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("case %d: want error containing %q, got %v", i, c.want, err)
		}
	}
}
