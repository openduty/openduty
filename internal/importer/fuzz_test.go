package importer

import "testing"

// Exports come from another system and from people; a bad file is an error, never a crash.
func FuzzParseExports(f *testing.F) {
	for _, s := range []string{"", "{}", "[]", "null", `{"users":[{}]}`, `{"schedules":[{"shifts":null}]}`, `{"escalation_chains":[{"steps":[1]}]}`, "\x00", `{"data":{"user":5}}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		_, _ = ParseGrafanaOnCall(b)
		_, _ = ParseOpsgenie(b)
	})
}
