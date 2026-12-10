// Package twilio holds the small, vendor-neutral pieces shared by outbound
// delivery and inbound webhooks for Twilio-compatible providers (Twilio and
// SignalWire use the same REST shape, signature scheme and TwiML). There is no
// vendor SDK: the credentials are the operator's own.
package twilio

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // the provider's documented signature scheme is HMAC-SHA1
	"crypto/subtle"
	"encoding/base64"
	"encoding/xml"
	"net/url"
	"sort"
	"strings"
)

// Signature computes the provider's request signature: HMAC-SHA1 over the full
// URL followed by every POST parameter, sorted by name, as name+value.
func Signature(authToken, fullURL string, form url.Values) string {
	keys := make([]string, 0, len(form))
	for k := range form {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(fullURL)
	for _, k := range keys {
		for _, v := range form[k] {
			b.WriteString(k)
			b.WriteString(v)
		}
	}
	m := hmac.New(sha1.New, []byte(authToken))
	m.Write([]byte(b.String()))
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// Valid compares a received signature in constant time. An empty token never validates.
func Valid(authToken, fullURL string, form url.Values, got string) bool {
	if authToken == "" || got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(Signature(authToken, fullURL, form)), []byte(got)) == 1
}

// Esc escapes text for inclusion in TwiML.
func Esc(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// Message is a TwiML response that replies to an inbound SMS.
func Message(text string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><Response><Message>` + Esc(text) + `</Message></Response>`
}

// Say is a TwiML response that speaks text and hangs up.
func Say(text string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><Response><Say>` + Esc(text) + `</Say><Hangup/></Response>`
}

// Command is what an SMS reply asks for.
type Command struct {
	Action string // ack | snooze | resolve
	Code   string // optional incident code (upper case)
}

var words = map[string]string{
	"A": "ack", "ACK": "ack", "ACKNOWLEDGE": "ack", "1": "ack",
	"S": "snooze", "SNZ": "snooze", "SNOOZE": "snooze", "2": "snooze",
	"R": "resolve", "RES": "resolve", "RESOLVE": "resolve", "3": "resolve",
}

// ParseReply understands "ACK", "ack 4F7K", "4F7K 1", "snooze". Anything with
// more than a command and a code is rejected, so chat never becomes an action by accident.
func ParseReply(body string) (Command, bool) {
	f := strings.Fields(strings.ToUpper(body))
	if len(f) == 0 || len(f) > 2 {
		return Command{}, false
	}
	var c Command
	for _, w := range f {
		if a, ok := words[w]; ok && c.Action == "" {
			c.Action = a
		} else if len(w) == 4 && c.Code == "" {
			c.Code = w
		} else {
			return Command{}, false
		}
	}
	return c, c.Action != ""
}
