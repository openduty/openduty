package notify

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/vonage"
)

// VonageAPI holds one operator's Vonage credentials. SMS needs only the API key
// and secret; voice also needs a Voice application id and its private key.
type VonageAPI struct {
	Cfg         Config
	Key, Secret string
	From        string // number or alphanumeric sender id owned by the operator
	AppID       string
	PrivateKey  *rsa.PrivateKey
	SMSBase     string // default https://rest.nexmo.com
	VoiceBase   string // default https://api.nexmo.com
}

func (v VonageAPI) smsBase() string {
	if v.SMSBase != "" {
		return strings.TrimRight(v.SMSBase, "/")
	}
	return "https://rest.nexmo.com"
}

func (v VonageAPI) voiceBase() string {
	if v.VoiceBase != "" {
		return strings.TrimRight(v.VoiceBase, "/")
	}
	return "https://api.nexmo.com"
}

// digits is the number the way Vonage wants it: E.164 without the plus sign.
func digits(n string) string { return strings.TrimPrefix(strings.TrimSpace(n), "+") }

func (v VonageAPI) scrub(err error) error {
	for _, s := range []string{v.Secret, v.Key} {
		err = redact(err, s)
	}
	return err
}

// Vonage answers 200 even when it refuses a message, so the per-message status is
// the real result. These codes are worth retrying; every other non-zero status is
// a problem a retry cannot fix (bad credentials, bad number, no balance, barred).
var vonageRetry = map[string]bool{"1": true, "5": true}

// VonageSMS sends a text with reply instructions (contact kind "sms").
type VonageSMS struct{ API VonageAPI }

func (VonageSMS) Kind() string { return "sms" }

func (s VonageSMS) Send(ctx context.Context, d Delivery) (string, error) {
	a := s.API
	if a.Key == "" || a.Secret == "" || a.From == "" {
		return "", Permanent{fmt.Errorf("SMS provider is not configured")}
	}
	form := url.Values{"api_key": {a.Key}, "api_secret": {a.Secret}, "from": {digits(a.From)}, "to": {digits(d.Address)}, "text": {smsBody(a.Cfg, d.Message)}}
	req, err := http.NewRequestWithContext(ctx, "POST", a.smsBase()+"/sms/json", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	body, err := post(ctx, a.Cfg.client(), req)
	if err != nil {
		return "", a.scrub(err)
	}
	var r struct {
		Messages []struct {
			Status    string `json:"status"`
			MessageID string `json:"message-id"`
			ErrorText string `json:"error-text"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &r) != nil || len(r.Messages) == 0 {
		return "", fmt.Errorf("vonage: unreadable response")
	}
	m := r.Messages[0]
	if m.Status != "0" {
		e := fmt.Errorf("vonage: message refused (status %s: %s)", m.Status, trim(m.ErrorText, 120))
		if vonageRetry[m.Status] {
			return "", a.scrub(e)
		}
		return "", a.scrub(Permanent{e})
	}
	return m.MessageID, nil
}

// VonageVoice places a call that reads the incident and takes one keypress
// (contact kind "voice").
type VonageVoice struct{ API VonageAPI }

func (VonageVoice) Kind() string { return "voice" }

// VonageGatherURL is where the keypress event is posted. Like the other
// providers it carries our three signed action tokens; core picks the one the
// digit selects.
func VonageGatherURL(base string, m Message) string {
	q := url.Values{"a": {m.AckToken}, "s": {m.Snooze1hToken}, "r": {m.ResolveToken}}
	return strings.TrimRight(base, "/") + "/webhooks/vonage/voice?" + q.Encode()
}

func (v VonageVoice) Send(ctx context.Context, d Delivery) (string, error) {
	a := v.API
	if a.AppID == "" || a.PrivateKey == nil || a.From == "" {
		return "", Permanent{fmt.Errorf("Voice provider is not configured")}
	}
	m := d.Message
	say := "OpenDuty alert. " + trim(m.Title, 200) + "."
	ncco := []map[string]any{}
	if m.AckToken != "" {
		say += " Press 1 to acknowledge, 2 to snooze for one hour, or 3 to resolve."
		ncco = append(ncco,
			map[string]any{"action": "talk", "text": say, "bargeIn": true},
			map[string]any{"action": "input", "type": []string{"dtmf"}, "dtmf": map[string]any{"maxDigits": 1, "timeOut": 10},
				"eventUrl": []string{VonageGatherURL(a.Cfg.BaseURL, m)}, "eventMethod": "POST"})
	} else {
		ncco = append(ncco, map[string]any{"action": "talk", "text": say})
	}
	tok, err := vonage.SignRS256(a.AppID, a.PrivateKey, time.Now())
	if err != nil {
		return "", err
	}
	req, err := jsonReq(ctx, "POST", a.voiceBase()+"/v1/calls", map[string]any{
		"to":   []map[string]string{{"type": "phone", "number": digits(d.Address)}},
		"from": map[string]string{"type": "phone", "number": digits(a.From)},
		"ncco": ncco,
	})
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	body, err := post(ctx, a.Cfg.client(), req)
	if err != nil {
		return "", a.scrub(redact(err, tok))
	}
	var r struct{ UUID string }
	_ = json.Unmarshal(body, &r)
	return r.UUID, nil
}
