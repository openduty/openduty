package checks

import (
	"encoding/json"
	"testing"
)

// Check configuration is typed in by users and replayed to the runners: validation must never panic on any shape.
func FuzzValidateConfig(f *testing.F) {
	for _, k := range []string{"http", "tcp", "dns", "tls", "ping", "heartbeat", "browser", "journey", "host", "", "nope"} {
		f.Add(k, `{}`)
		f.Add(k, `{"url":"https://x.test","steps":[{"do":"goto"}],"timeout":"5s","port":"x","interval":1e400}`)
		f.Add(k, `{"steps":5}`)
	}
	f.Fuzz(func(t *testing.T, kind, cfg string) {
		var m map[string]any
		if json.Unmarshal([]byte(cfg), &m) != nil {
			return
		}
		_ = ValidateConfig(kind, m)
	})
}
