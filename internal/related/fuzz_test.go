package related

import "testing"

// Stored alert payloads are whatever a sender posted.
func FuzzParseLabels(f *testing.F) {
	for _, s := range []string{`{}`, `{"labels":{"region":"eu"}}`, `{"labels":5}`, `[]`, `null`, ``, `{"labels":{"region":{"x":1}}}`, "\x00"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) { _ = ParseLabels(b) })
}
