package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/openduty/openduty/internal/twilio"
)

// TwilioAPI holds one operator's credentials for a Twilio-compatible
// provider. Point Base at a SignalWire space URL to use SignalWire instead.
type TwilioAPI struct {
	Cfg        Config
	SID, Token string
	From       string // E.164 number (or messaging service) owned by the operator
	Base       string // default https://api.twilio.com
}

func (t TwilioAPI) base() string {
	if t.Base != "" {
		return strings.TrimRight(t.Base, "/")
	}
	return "https://api.twilio.com"
}

func (t TwilioAPI) call(ctx context.Context, resource string, form url.Values) (string, error) {
	if t.SID == "" || t.Token == "" || t.From == "" {
		return "", Permanent{fmt.Errorf("SMS/voice provider is not configured")}
	}
	req, err := http.NewRequestWithContext(ctx, "POST", t.base()+"/2010-04-01/Accounts/"+url.PathEscape(t.SID)+"/"+resource+".json", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(t.SID, t.Token)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	body, err := post(ctx, t.Cfg.client(), req)
	if err != nil {
		return "", redact(redact(err, t.Token), t.SID)
	}
	var r struct{ SID string }
	_ = json.Unmarshal(body, &r)
	return r.SID, nil
}

// SMS sends a text with reply instructions (contact kind "sms").
type SMS struct{ API TwilioAPI }

func (SMS) Kind() string { return "sms" }

func (s SMS) Send(ctx context.Context, d Delivery) (string, error) {
	body := smsBody(s.API.Cfg, d.Message)
	return s.API.call(ctx, "Messages", url.Values{"To": {d.Address}, "From": {s.API.From}, "Body": {body}})
}

// smsBody is the text of an SMS alert, with the reply instructions that let the
// recipient acknowledge, snooze or resolve by replying. Shared by every provider.
func smsBody(cfg Config, m Message) string {
	// An incident page is kept to one SMS; a message that has no incident (a reminder, a status
	// update) may take two, because it can carry a link.
	limit := 110
	if m.IncidentID == "" {
		limit = 320
	}
	body := trim(m.Body, limit)
	if len(cfg.Signer.Secret) > 0 && m.IncidentID != "" {
		c := cfg.Signer.SMSCode(m.IncidentID)
		body += fmt.Sprintf("\nReply ACK %s, SNZ %s (1h) or RES %s", c, c, c)
	}
	return body
}

// Voice places a call that reads the incident and takes a keypress (contact kind "voice").
type Voice struct{ API TwilioAPI }

func (Voice) Kind() string { return "voice" }

// GatherURL is where the keypress is posted. It carries the three signed action
// tokens; core picks the one the digit selects.
func GatherURL(base string, m Message) string {
	q := url.Values{"a": {m.AckToken}, "s": {m.Snooze1hToken}, "r": {m.ResolveToken}}
	return strings.TrimRight(base, "/") + "/webhooks/voice?" + q.Encode()
}

func (v Voice) Send(ctx context.Context, d Delivery) (string, error) {
	m := d.Message
	say := "OpenDuty alert. " + trim(m.Title, 200) + "."
	var twiml string
	if m.AckToken != "" {
		say += " Press 1 to acknowledge, 2 to snooze for one hour, or 3 to resolve."
		twiml = `<Response><Gather input="dtmf" numDigits="1" timeout="10" method="POST" action="` + twilio.Esc(GatherURL(v.API.Cfg.BaseURL, m)) + `"><Say>` +
			twilio.Esc(say) + `</Say></Gather><Say>No input received. Goodbye.</Say></Response>`
	} else {
		twiml = `<Response><Say>` + twilio.Esc(say) + `</Say></Response>`
	}
	return v.API.call(ctx, "Calls", url.Values{"To": {d.Address}, "From": {v.API.From}, "Twiml": {twiml}})
}
