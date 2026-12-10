package twilio

import (
	"net/url"
	"strings"
	"testing"
)

// A regression vector for the documented algorithm (HMAC-SHA1 over URL + sorted
// name/value pairs). The expected value was computed by this implementation and
// matches the example I recall from the provider's docs, but it was not checked
// against a live provider.
func TestSignatureRegressionVector(t *testing.T) {
	form := url.Values{"CallSid": {"CA1234567890ABCDE"}, "Caller": {"+12349013030"}, "Digits": {"1234"}, "From": {"+12349013030"}, "To": {"+18005551212"}}
	got := Signature("12345", "https://mycompany.com/myapp.php?foo=1&bar=2", form)
	if got != "0/KCTR6DLpKmkAf8muzZqo1nDgQ=" {
		t.Fatalf("signature %q", got)
	}
	if !Valid("12345", "https://mycompany.com/myapp.php?foo=1&bar=2", form, got) {
		t.Fatal("valid signature rejected")
	}
	if Valid("", "u", form, got) || Valid("12345", "https://other", form, got) {
		t.Fatal("accepted a bad signature or empty token")
	}
}

func TestParseReply(t *testing.T) {
	ok := map[string]Command{
		"ACK":        {Action: "ack"},
		" ack 4f7k ": {Action: "ack", Code: "4F7K"},
		"4F7K snz":   {Action: "snooze", Code: "4F7K"},
		"3":          {Action: "resolve"},
		"Resolve":    {Action: "resolve"},
	}
	for in, want := range ok {
		if got, good := ParseReply(in); !good || got != want {
			t.Errorf("%q: %+v %v", in, got, good)
		}
	}
	for _, in := range []string{"", "thanks, will look", "ack please", "ack ack", "ack 4F7K now", "hello"} {
		if _, good := ParseReply(in); good {
			t.Errorf("%q parsed as a command", in)
		}
	}
}

func TestEscapingKeepsTwiMLWellFormed(t *testing.T) {
	out := Message(`</Message><Dial>+1900</Dial> & "x"`)
	if strings.Contains(out, "<Dial>") {
		t.Fatalf("injection: %s", out)
	}
}
