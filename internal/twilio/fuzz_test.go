package twilio

import "testing"

// An inbound text can say anything; it must never panic and an accepted command is always one we know.
func FuzzParseReply(f *testing.F) {
	for _, s := range []string{"ack", "A", "snooze k3", "resolve ABC", "", "   ", "1 2 3", "éè", "ACK ACK ACK", "\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		c, ok := ParseReply(s)
		if ok && c.Action != "ack" && c.Action != "snooze" && c.Action != "resolve" {
			t.Fatalf("%q parsed to unknown action %q", s, c.Action)
		}
	})
}
