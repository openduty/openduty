package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/smtp"
	"net/url"
	"strings"

	"github.com/openduty/openduty/internal/relay"
)

const maxResponse = 64 << 10

// post sends a request and returns the (bounded) body. 4xx other than 429 are
// permanent (bad address, revoked token); 5xx and 429 are retried.
func post(ctx context.Context, c *http.Client, req *http.Request) ([]byte, error) {
	resp, err := c.Do(req.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return body, nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return body, fmt.Errorf("%s: HTTP %d", req.URL.Host, resp.StatusCode)
	default:
		return body, Permanent{fmt.Errorf("%s: HTTP %d: %s", req.URL.Host, resp.StatusCode, trim(string(body), 200))}
	}
}

func trim(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func jsonReq(ctx context.Context, method, url string, v any) (*http.Request, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	r, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "openduty-notify")
	return r, nil
}

// ---- webhook (contact kind "webhook"; address = URL) ----

type Webhook struct {
	Cfg    Config
	Secret string // optional: HMAC-SHA256 of the body in X-OpenDuty-Signature
}

func (Webhook) Kind() string { return "webhook" }

func (w Webhook) Send(ctx context.Context, d Delivery) (string, error) {
	u, err := url.Parse(d.Address)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", Permanent{fmt.Errorf("invalid webhook address")}
	}
	body := map[string]any{
		"event": "incident.notify", "incident_id": d.Message.IncidentID, "title": d.Message.Title,
		"urgency": d.Message.Urgency, "url": d.Message.ViewURL, "ack_url": d.Message.AckURL,
		"snooze_url": d.Message.Snooze1hURL, "resolve_url": d.Message.ResolveURL,
		"notification_id": d.Notification.ID,
	}
	req, err := jsonReq(ctx, "POST", d.Address, body)
	if err != nil {
		return "", err
	}
	if w.Secret != "" {
		b, _ := json.Marshal(body)
		m := hmac.New(sha256.New, []byte(w.Secret))
		m.Write(b)
		req.Header.Set("X-OpenDuty-Signature", "sha256="+hex.EncodeToString(m.Sum(nil)))
	}
	_, err = post(ctx, w.Cfg.client(), req)
	return "", err
}

// ---- Slack incoming webhook (contact kind "slack_dm"; address = webhook URL) ----

type Slack struct{ Cfg Config }

func (Slack) Kind() string { return "slack_dm" }

func (s Slack) Send(ctx context.Context, d Delivery) (string, error) {
	u, err := url.Parse(d.Address)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", Permanent{fmt.Errorf("slack address must be an https webhook URL")}
	}
	m := d.Message
	elements := []map[string]any{}
	if m.AckToken != "" {
		// One tap, no laptop: interactive buttons handled by core's Slack endpoint.
		elements = append(elements,
			map[string]any{"type": "button", "action_id": "ack", "value": m.AckToken, "style": "primary", "text": map[string]any{"type": "plain_text", "text": "Acknowledge"}},
			map[string]any{"type": "button", "action_id": "snooze1h", "value": m.Snooze1hToken, "text": map[string]any{"type": "plain_text", "text": "Snooze 1h"}},
			map[string]any{"type": "button", "action_id": "resolve", "value": m.ResolveToken, "style": "danger", "text": map[string]any{"type": "plain_text", "text": "Resolve"}},
		)
	}
	elements = append(elements, map[string]any{"type": "button", "action_id": "open", "url": m.ViewURL, "text": map[string]any{"type": "plain_text", "text": "Open"}})
	payload := map[string]any{
		"text": m.Body,
		"blocks": []any{
			map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": fmt.Sprintf(":rotating_light: *%s* — %s", strings.ToUpper(m.Urgency), m.Title)}},
			map[string]any{"type": "actions", "elements": elements},
		},
	}
	req, err := jsonReq(ctx, "POST", d.Address, payload)
	if err != nil {
		return "", err
	}
	_, err = post(ctx, s.Cfg.client(), req)
	return "", err
}

// ---- Telegram (address = chat id) ----

type Telegram struct {
	Cfg     Config
	Token   string
	APIBase string // default https://api.telegram.org
}

func (Telegram) Kind() string { return "telegram" }

func (t Telegram) Send(ctx context.Context, d Delivery) (string, error) {
	if t.Token == "" {
		return "", Permanent{fmt.Errorf("telegram bot token not configured")}
	}
	base := t.APIBase
	if base == "" {
		base = "https://api.telegram.org"
	}
	m := d.Message
	payload := map[string]any{"chat_id": d.Address, "text": fmt.Sprintf("%s\n%s", m.Body, m.ViewURL), "disable_web_page_preview": true}
	if m.ShortAck != "" {
		payload["reply_markup"] = map[string]any{"inline_keyboard": [][]map[string]string{{
			{"text": "Acknowledge", "callback_data": m.ShortAck},
			{"text": "Snooze 1h", "callback_data": m.ShortSnooze},
			{"text": "Resolve", "callback_data": m.ShortResolve},
		}}}
	}
	req, err := jsonReq(ctx, "POST", base+"/bot"+t.Token+"/sendMessage", payload)
	if err != nil {
		return "", err
	}
	body, err := post(ctx, t.Cfg.client(), req)
	if err != nil {
		// Never leak the bot token into logs/timeline.
		return "", redact(err, t.Token)
	}
	var r struct {
		Result struct {
			MessageID int64 `json:"message_id"`
		} `json:"result"`
	}
	_ = json.Unmarshal(body, &r)
	return fmt.Sprint(r.Result.MessageID), nil
}

func redact(err error, secret string) error {
	if secret == "" || err == nil {
		return err
	}
	msg := strings.ReplaceAll(err.Error(), secret, "***")
	if _, ok := err.(Permanent); ok {
		return Permanent{fmt.Errorf("%s", msg)}
	}
	return fmt.Errorf("%s", msg)
}

// ---- SMTP (contact kind "email") ----

type SMTP struct {
	Addr, From, Username, Password string
	Send_                          func(addr string, a smtp.Auth, from string, to []string, msg []byte) error // test seam
}

func (SMTP) Kind() string { return "email" }

func (s SMTP) Send(ctx context.Context, d Delivery) (string, error) {
	if s.Addr == "" || s.From == "" {
		return "", Permanent{fmt.Errorf("SMTP is not configured")}
	}
	if strings.ContainsAny(d.Address, "\r\n,;<>") || !strings.Contains(d.Address, "@") {
		return "", Permanent{fmt.Errorf("invalid email address")}
	}
	m := d.Message
	subject := strings.NewReplacer("\r", " ", "\n", " ").Replace(fmt.Sprintf("[OpenDuty %s] %s", strings.ToUpper(m.Urgency), m.Title))
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\nSubject: %s\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n", s.From, d.Address, subject)
	fmt.Fprintf(&b, "%s\r\n\r\nView: %s\r\n", m.Body, m.ViewURL)
	if m.AckURL != "" {
		fmt.Fprintf(&b, "Acknowledge: %s\r\nSnooze 1h: %s\r\nResolve: %s\r\n", m.AckURL, m.Snooze1hURL, m.ResolveURL)
	}
	var auth smtp.Auth
	if s.Username != "" {
		host := s.Addr
		if i := strings.LastIndex(host, ":"); i >= 0 {
			host = host[:i]
		}
		auth = smtp.PlainAuth("", s.Username, s.Password, host)
	}
	send := s.Send_
	if send == nil {
		send = smtp.SendMail
	}
	if err := send(s.Addr, auth, s.From, []string{d.Address}, []byte(b.String())); err != nil {
		return "", redact(err, s.Password)
	}
	return "", nil
}

// ---- Pushover (address = user key) ----

type Pushover struct {
	Cfg     Config
	Token   string
	APIBase string // default https://api.pushover.net
}

func (Pushover) Kind() string { return "pushover" }

func (p Pushover) Send(ctx context.Context, d Delivery) (string, error) {
	if p.Token == "" {
		return "", Permanent{fmt.Errorf("pushover app token not configured")}
	}
	base := p.APIBase
	if base == "" {
		base = "https://api.pushover.net"
	}
	m := d.Message
	form := url.Values{"token": {p.Token}, "user": {d.Address}, "title": {m.Title}, "message": {m.Body},
		"url": {m.ViewURL}, "url_title": {"Open incident"}}
	if m.Urgency == "high" {
		// Emergency priority: repeats until acknowledged in the app, i.e. wakes people up.
		form.Set("priority", "2")
		form.Set("retry", "60")
		form.Set("expire", "3600")
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/1/messages.json", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	body, err := post(ctx, p.Cfg.client(), req)
	if err != nil {
		return "", redact(err, p.Token)
	}
	var r struct{ Request string }
	_ = json.Unmarshal(body, &r)
	return r.Request, nil
}

// ---- ntfy (address = topic URL, e.g. https://ntfy.example.com/oncall) ----

type Ntfy struct{ Cfg Config }

func (Ntfy) Kind() string { return "ntfy" }

func (n Ntfy) Send(ctx context.Context, d Delivery) (string, error) {
	u, err := url.Parse(d.Address)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.Trim(u.Path, "/") == "" {
		return "", Permanent{fmt.Errorf("ntfy address must be a topic URL")}
	}
	m := d.Message
	req, err := http.NewRequestWithContext(ctx, "POST", d.Address, strings.NewReader(m.Body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Title", m.Title)
	req.Header.Set("Tags", "rotating_light")
	req.Header.Set("Click", m.ViewURL)
	if m.Urgency == "high" {
		req.Header.Set("Priority", "5") // urgent: bypasses Do Not Disturb on the ntfy app
	}
	if m.AckToken != "" {
		// http actions POST straight from the notification: one tap, no browser.
		req.Header.Set("Actions", fmt.Sprintf("http, Acknowledge, %s, method=POST, clear=true; http, Snooze 1h, %s, method=POST, clear=true",
			m.AckURL, m.Snooze1hURL))
	}
	body, err := post(ctx, n.Cfg.client(), req)
	if err != nil {
		return "", err
	}
	var r struct{ ID string }
	_ = json.Unmarshal(body, &r)
	return r.ID, nil
}

// ---- Push, via the push relay (address = opaque device handle) ----

// Push delivers through a relay (internal/relay). Only the incident id and
// urgency leave this instance; the app fetches the details from the instance
// itself. A failure is an ordinary delivery failure: push is never a user's
// only contact method, so the next rule in their plan covers it.
type Push struct{ Client *relay.Client }

func (Push) Kind() string { return "push" }

func (p Push) Send(ctx context.Context, d Delivery) (string, error) {
	if p.Client == nil {
		return "", Permanent{fmt.Errorf("push relay is not configured")}
	}
	err := p.Client.Push(ctx, d.Address, d.Message.IncidentID, d.Message.Urgency)
	switch {
	case err == nil:
		return "", nil
	case errors.Is(err, relay.ErrDeviceGone):
		return "", Permanent{fmt.Errorf("push device is no longer registered")}
	}
	return "", err
}
