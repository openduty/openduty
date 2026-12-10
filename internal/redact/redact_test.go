package redact

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStringRedactsCommonCredentialShapes(t *testing.T) {
	secrets := []string{
		"AKIAIOSFODNN7EXAMPLE",
		"ghp_" + strings.Repeat("a1B2", 10),
		"github_pat_" + strings.Repeat("x", 50),
		"xoxb-1234567890-abcdefghij",
		"sk_live_" + strings.Repeat("Z9", 12),
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dBjftJeZ4CVPmB92K27uhbUJU1p1r",
		"odk_" + strings.Repeat("ab12", 12),
		"hunter2hunter2",
		"s3cr3tValue!",
	}
	inputs := []string{
		"api_key=%s used",
		"curl -H 'Authorization: Bearer %s' https://x",
		"password=%s",
		`{"msg":"token: %s"}`,
		"db_password: %s",
		"connect postgres://admin:%s@db.internal:5432/app",
		"X-Api-Key: %s",
		"Cookie: session=%s",
	}
	for _, in := range inputs {
		for _, sec := range secrets {
			out := String(strings.ReplaceAll(in, "%s", sec))
			if strings.Contains(out, sec) {
				t.Errorf("leaked %q in %q -> %q", sec, in, out)
			}
		}
	}
}

func TestStringRedactsPrivateKeyBlocks(t *testing.T) {
	in := "before\n-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\nabc\n-----END RSA PRIVATE KEY-----\nafter"
	out := String(in)
	if strings.Contains(out, "MIIEow") || !strings.Contains(out, "before") || !strings.Contains(out, "after") {
		t.Fatalf("%q", out)
	}
}

func TestOrdinaryTextIsLeftAlone(t *testing.T) {
	for _, s := range []string{
		"exit status 1: connection refused to 10.0.0.5:5432",
		"HTTP 503 from https://api.example.com/health after 3 retries",
		"free disk space is 2% on /var/lib/postgresql",
		"tokenizer finished in 12ms", // contains "token" as a prefix of another word, no assignment
	} {
		if got := String(s); got != s {
			t.Errorf("over-redacted %q -> %q", s, got)
		}
	}
}

func TestValueRedactsByKeyAndNestedStrings(t *testing.T) {
	out := string(JSON([]byte(`{"host":"db1","password":"p4ss","nested":{"API_KEY":"abc","list":[{"authorization":"Bearer zzzzzzzzzz"},"ok"]},"log":"token=abcdef123456 done"}`)))
	for _, leak := range []string{"p4ss", `"abc"`, "zzzzzzzzzz", "abcdef123456"} {
		if strings.Contains(out, leak) {
			t.Errorf("leaked %s in %s", leak, out)
		}
	}
	if !strings.Contains(out, "db1") || !strings.Contains(out, "ok") {
		t.Errorf("lost benign data: %s", out)
	}
	if got := string(JSON([]byte("not json password=hunter22222"))); strings.Contains(got, "hunter22222") {
		t.Errorf("non-JSON input leaked: %s", got)
	}
}

func TestTruncateKeepsValidUTF8(t *testing.T) {
	s := strings.Repeat("é", 10) // 2 bytes each
	for n := 0; n < 22; n++ {
		got := Truncate(s, n)
		if !utf8.ValidString(got) || len(got) > n || len(got) < n-1 {
			t.Fatalf("n=%d got %q (len %d)", n, got, len(got))
		}
	}
}
