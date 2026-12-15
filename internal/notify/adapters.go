package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"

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
//
// This is the stable delivery contract (version 1, see guides/integrations.md).
// Anything OpenDuty has no built-in adapter for (Signal bridges, SMS gateways,
// in-house chat) can be a small receiver of this request.

// WebhookVersion is the payload version. Fields are only ever added.
const WebhookVersion = 1

type Webhook struct {
	Cfg    Config
	Secret string // when set, requests are signed (see SignWebhook)
	Now    func() time.Time
}

func (Webhook) Kind() string { return "webhook" }

// SignWebhook returns the X-OpenDuty-Signature value: v1=hex(HMAC-SHA256(secret, timestamp + "." + body)).
// Binding the timestamp lets a receiver reject replays of a captured request.
func SignWebhook(secret, timestamp string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(timestamp))
	m.Write([]byte("."))
	m.Write(body)
	return "v1=" + hex.EncodeToString(m.Sum(nil))
}

// VerifyWebhook is the receiver-side check: a valid signature, from within tolerance of now.
func VerifyWebhook(secret, timestamp, signature string, body []byte, now time.Time, tolerance time.Duration) error {
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return errors.New("bad timestamp")
	}
	if d := now.Sub(time.Unix(ts, 0)); d > tolerance || d < -tolerance {
		return errors.New("timestamp outside tolerance")
	}
	if !hmac.Equal([]byte(SignWebhook(secret, timestamp, body)), []byte(signature)) {
		return errors.New("signature mismatch")
	}
	return nil
}

func (w Webhook) Send(ctx context.Context, d Delivery) (string, error) {
	u, err := url.Parse(d.Address)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", Permanent{fmt.Errorf("invalid webhook address")}
	}
	m := d.Message
	body := map[string]any{
		"version":     WebhookVersion,
		"event":       "incident.notify",
		"delivery_id": d.Notification.ID, // identical on every retry: receivers dedupe on it
		"incident": map[string]any{
			"id": m.IncidentID, "title": m.Title, "urgency": m.Urgency, "url": m.ViewURL,
		},
		"actions": map[string]any{"ack_url": m.AckURL, "snooze_url": m.Snooze1hURL, "resolve_url": m.ResolveURL},
	}
	if d.Notification.Purpose == "contact_test" {
		body["event"] = "contact.test"
		body["message"] = m.Body
		delete(body, "incident")
		delete(body, "actions")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", d.Address, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	ts := strconv.FormatInt(now().Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "openduty-notify")
	req.Header.Set("X-OpenDuty-Delivery", d.Notification.ID)
	req.Header.Set("X-OpenDuty-Timestamp", ts)
	if w.Secret != "" {
		req.Header.Set("X-OpenDuty-Signature", SignWebhook(w.Secret, ts, raw))
	}
	resp, err := post(ctx, w.Cfg.client(), req)
	if err != nil {
		return "", err
	}
	// A receiver may answer {"ref": "..."} to record its own message id on the timeline.
	var ack struct {
		Ref string `json:"ref"`
	}
	_ = json.Unmarshal(resp, &ack)
	return trim(ack.Ref, 200), nil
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

// emailContent is what every email adapter sends: a one-line subject, the plain-text body, and the one-click
// unsubscribe address (empty when the message has none or it could not be placed safely in a header).
func emailContent(d Delivery) (subject, text, unsub string) {
	m := d.Message
	oneLine := strings.NewReplacer("\r", " ", "\n", " ")
	subject = oneLine.Replace(fmt.Sprintf("[OpenDuty %s] %s", strings.ToUpper(m.Urgency), m.Title))
	if m.Subject != "" {
		subject = oneLine.Replace(m.Subject)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\r\n\r\nView: %s\r\n", m.Body, m.ViewURL)
	if m.AckURL != "" {
		fmt.Fprintf(&b, "Acknowledge: %s\r\nSnooze 1h: %s\r\nResolve: %s\r\n", m.AckURL, m.Snooze1hURL, m.ResolveURL)
	}
	if u := m.UnsubscribeURL; u != "" && !strings.ContainsAny(u, "\r\n<>") {
		unsub = u
	}
	return subject, b.String(), unsub
}

func validEmailAddress(a string) bool {
	return !strings.ContainsAny(a, "\r\n,;<>") && strings.Contains(a, "@")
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
	if !validEmailAddress(d.Address) {
		return "", Permanent{fmt.Errorf("invalid email address")}
	}
	subject, text, unsub := emailContent(d)
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\nSubject: %s\r\n", s.From, d.Address, subject)
	if unsub != "" {
		// One-click unsubscribe (RFC 8058): the mail client can POST to this address by itself.
		fmt.Fprintf(&b, "List-Unsubscribe: <%s>\r\nList-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n", unsub)
	}
	fmt.Fprintf(&b, "Content-Type: text/plain; charset=utf-8\r\n\r\n")
	b.WriteString(text)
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
		if smtpImplicitTLS(s.Addr) {
			send = sendImplicitTLS
		}
	}
	if err := send(s.Addr, auth, s.From, []string{d.Address}, []byte(b.String())); err != nil {
		return "", redact(err, s.Password)
	}
	return "", nil
}

// smtpImplicitTLS reports whether the address is on port 465, where the connection is TLS from the first byte
// (SMTPS) rather than upgraded with STARTTLS. smtp.SendMail only does the latter.
func smtpImplicitTLS(addr string) bool {
	_, port, err := net.SplitHostPort(addr)
	return err == nil && port == "465"
}

// smtpRootCAs is nil (the system roots) except in tests.
var smtpRootCAs *x509.CertPool

// sendImplicitTLS is smtp.SendMail for a server that expects TLS immediately. The certificate is always verified
// against the host name in addr.
func sendImplicitTLS(addr string, a smtp.Auth, from string, to []string, msg []byte) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	d := net.Dialer{Timeout: 20 * time.Second}
	conn, err := tls.DialWithDialer(&d, "tcp", addr, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, RootCAs: smtpRootCAs})
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(60 * time.Second))
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if a != nil {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("smtp: server does not support AUTH")
		}
		if err := c.Auth(a); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, r := range to {
		if err := c.Rcpt(r); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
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
		"url": {m.ViewURL}, "url_title": {linkTitle(m)}}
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

// linkTitle labels the link in a message: an incident, or the on-call page for a reminder.
func linkTitle(m Message) string {
	if m.IncidentID == "" {
		return "Open OpenDuty"
	}
	return "Open incident"
}
