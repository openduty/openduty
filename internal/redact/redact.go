// Package redact removes credential-shaped strings before anything is
// persisted, shown on a status page or placed in a prompt. One implementation
// is shared by evidence capture, status pages and inference. It errs towards
// over-redaction.
package redact

import (
	"encoding/json"
	"regexp"
	"unicode/utf8"
)

const Mask = "[REDACTED]"

type rule struct {
	re   *regexp.Regexp
	repl string
}

var rules = []rule{
	// PEM private keys (multi-line).
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`), Mask},
	// Credentials embedded in URLs: scheme://user:pass@host
	{regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.\-]*://)[^\s/:@]+:[^\s/@]+@`), "${1}" + Mask + "@"},
	// Authorization headers and bearer tokens.
	{regexp.MustCompile(`(?i)(authorization\s*[:=]\s*)(bearer|basic|token)?\s*[^\s"',;]+`), "${1}" + Mask},
	{regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=\-]{8,}`), "Bearer " + Mask},
	// Cookies.
	{regexp.MustCompile(`(?i)((?:set-)?cookie\s*:\s*)[^\r\n]+`), "${1}" + Mask},
	// Well-known token shapes.
	{regexp.MustCompile(`\b(?:AKIA|ASIA|AGPA|AIDA|AROA)[A-Z0-9]{16}\b`), Mask},                      // AWS access key ids
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}\b`), Mask},                                    // GitHub tokens
	{regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{40,}\b`), Mask},                                  // GitHub fine-grained PATs
	{regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}\b`), Mask},                                 // Slack tokens
	{regexp.MustCompile(`\b[sr]k_(?:live|test)_[A-Za-z0-9]{16,}\b`), Mask},                          // Stripe keys
	{regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}\b`), Mask},                                        // Google API keys
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\b`), Mask}, // JWTs
	{regexp.MustCompile(`\b(?:odk|odread|odwrite)_[0-9a-f]{32,}\b`), Mask},                          // OpenDuty ingest and inbox tokens
	// key=value / key: value for sensitive key names.
	{regexp.MustCompile(`(?i)\b((?:[a-z0-9_.\-]*(?:password|passwd|pwd|secret|token|(?:api|routing|integration|service)[ _-]?key|signature|access[_\-]?key|private[_\-]?key|credential)[a-z0-9_.\-]*)\s*[=:]\s*)("[^"]*"|'[^']*'|[^\s,;&"']+)`), "${1}" + Mask},
}

// String redacts credential-shaped substrings.
func String(s string) string {
	for _, r := range rules {
		s = r.re.ReplaceAllString(s, r.repl)
	}
	return s
}

var sensitiveKey = regexp.MustCompile(`(?i)(password|passwd|pwd|secret|token|(?:api|routing|integration|service)[ _-]?key|signature|authorization|cookie|credential|private[_\-]?key|access[_\-]?key)`)

// Value redacts a decoded JSON value in place of structure: values under
// sensitive-looking keys are replaced wholesale, and every other string is
// pattern-redacted.
func Value(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if sensitiveKey.MatchString(k) {
				out[String(k)] = Mask
			} else {
				out[String(k)] = Value(val)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = Value(val)
		}
		return out
	case string:
		return String(x)
	default:
		return v
	}
}

// JSON redacts a raw JSON document. Invalid JSON is treated as text.
func JSON(raw []byte) []byte {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return []byte(String(string(raw)))
	}
	b, err := json.Marshal(Value(v))
	if err != nil {
		return []byte(Mask)
	}
	return b
}

// Truncate cuts s to at most n bytes without splitting a UTF-8 rune.
func Truncate(s string, n int) string {
	if n < 0 {
		n = 0
	}
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
