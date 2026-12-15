package notify

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/relay"
)

func testCfg(srv *httptest.Server) Config {
	c := Config{BaseURL: "https://od.example.com", Signer: ackurl.Signer{Secret: []byte("sek")}}
	if srv != nil {
		c.HTTP = srv.Client()
	}
	return c
}

func delivery(cfg Config, addr, urgency string) Delivery {
	n := Notification{ID: "n1", OrgID: "o1", IncidentID: "i1", UserID: "u1", Urgency: urgency}
	return Delivery{Notification: n, Address: addr, Message: cfg.BuildMessage(n, "DB is down", time.Now())}
}

func isPermanent(err error) bool { var p Permanent; return errors.As(err, &p) }

func TestBuildMessageLinksVerify(t *testing.T) {
	cfg := testCfg(nil)
	m := cfg.BuildMessage(Notification{OrgID: "o", IncidentID: "i", UserID: "u", Urgency: "high"}, "t", time.Unix(1000, 0))
	tok := strings.TrimPrefix(m.AckURL, "https://od.example.com/a/")
	c, err := cfg.Signer.Verify(tok, time.Unix(1000, 0))
	if err != nil || c.Action != ackurl.Ack || c.IncidentID != "i" || c.OrgID != "o" {
		t.Fatalf("%+v %v", c, err)
	}
	if m.ViewURL != "https://od.example.com/incidents/i" {
		t.Fatal(m.ViewURL)
	}
	// Without a signing secret there are no action links at all.
	if m2 := (Config{BaseURL: "x"}).BuildMessage(Notification{}, "t", time.Now()); m2.AckURL != "" || m2.ShortAck != "" {
		t.Fatal("links minted without a secret")
	}
}

func TestContactWebhookIsNotAnIncident(t *testing.T) {
	received := make(chan map[string]any, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		received <- body
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	cfg := testCfg(srv)
	d := Delivery{Notification: Notification{ID: "test-1", Purpose: "contact_test"}, Address: srv.URL, Message: Message{Body: "OpenDuty test"}}
	if _, err := (Webhook{Cfg: cfg}).Send(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if body := <-received; body["event"] != "contact.test" || body["message"] != d.Message.Body || body["incident"] != nil || body["actions"] != nil {
		t.Fatalf("unexpected test webhook: %v", body)
	}
}

func TestWebhookSignatureAndStatusClassification(t *testing.T) {
	var gotSig, gotTS, gotDelivery string
	var raw []byte
	var body map[string]any
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig, gotTS, gotDelivery = r.Header.Get("X-OpenDuty-Signature"), r.Header.Get("X-OpenDuty-Timestamp"), r.Header.Get("X-OpenDuty-Delivery")
		raw, _ = io.ReadAll(r.Body)
		json.Unmarshal(raw, &body)
		w.WriteHeader(status)
	}))
	defer srv.Close()
	cfg := testCfg(srv)
	w := Webhook{Cfg: cfg, Secret: "shh"}
	if _, err := w.Send(context.Background(), delivery(cfg, srv.URL, "high")); err != nil {
		t.Fatal(err)
	}
	inc, _ := body["incident"].(map[string]any)
	act, _ := body["actions"].(map[string]any)
	if body["version"] != float64(1) || body["delivery_id"] != "n1" || gotDelivery != "n1" || inc["id"] != "i1" || act["ack_url"] == "" {
		t.Fatalf("body=%v", body)
	}
	// The receiver-side check accepts what we sent, and rejects tampering and replays.
	now := time.Now()
	if err := VerifyWebhook("shh", gotTS, gotSig, raw, now, time.Minute); err != nil {
		t.Fatal(err)
	}
	if VerifyWebhook("shh", gotTS, gotSig, append([]byte("x"), raw...), now, time.Minute) == nil {
		t.Fatal("tampered body accepted")
	}
	if VerifyWebhook("other", gotTS, gotSig, raw, now, time.Minute) == nil {
		t.Fatal("wrong secret accepted")
	}
	if VerifyWebhook("shh", gotTS, gotSig, raw, now.Add(time.Hour), time.Minute) == nil {
		t.Fatal("stale (replayed) request accepted")
	}
	status = 503
	if _, err := w.Send(context.Background(), delivery(cfg, srv.URL, "high")); err == nil || isPermanent(err) {
		t.Fatalf("5xx must be retryable: %v", err)
	}
	status = 429
	if _, err := w.Send(context.Background(), delivery(cfg, srv.URL, "high")); err == nil || isPermanent(err) {
		t.Fatalf("429 must be retryable: %v", err)
	}
	status = 404
	if _, err := w.Send(context.Background(), delivery(cfg, srv.URL, "high")); !isPermanent(err) {
		t.Fatalf("404 must be permanent: %v", err)
	}
	if _, err := w.Send(context.Background(), delivery(cfg, "ftp://x", "high")); !isPermanent(err) {
		t.Fatalf("bad scheme must be permanent: %v", err)
	}
}

func TestSlackButtonsCarrySignedTokens(t *testing.T) {
	var p map[string]any
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &p)
	}))
	defer srv.Close()
	cfg := testCfg(srv)
	if _, err := (Slack{Cfg: cfg}).Send(context.Background(), delivery(cfg, srv.URL+"/hook", "high")); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(p)
	for _, want := range []string{`"action_id":"ack"`, `"action_id":"snooze1h"`, `"action_id":"resolve"`, "DB is down"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("missing %s in %s", want, raw)
		}
	}
	if _, err := (Slack{Cfg: cfg}).Send(context.Background(), delivery(cfg, "http://insecure/hook", "high")); !isPermanent(err) {
		t.Fatal("non-https slack address must be rejected")
	}
}

func TestTelegramKeyboardFitsLimitsAndTokenNeverLeaks(t *testing.T) {
	var path string
	var p map[string]any
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &p)
		if fail {
			w.WriteHeader(400)
			io.WriteString(w, "bad request for "+r.URL.Path) // echoes the token-bearing path
			return
		}
		io.WriteString(w, `{"ok":true,"result":{"message_id":77}}`)
	}))
	defer srv.Close()
	cfg := testCfg(srv)
	tg := Telegram{Cfg: cfg, Token: "123:SECRET", APIBase: srv.URL}
	ref, err := tg.Send(context.Background(), delivery(cfg, "555", "high"))
	if err != nil || ref != "77" || path != "/bot123:SECRET/sendMessage" || p["chat_id"] != "555" {
		t.Fatalf("ref=%q err=%v path=%s p=%v", ref, err, path, p)
	}
	kb := p["reply_markup"].(map[string]any)["inline_keyboard"].([]any)[0].([]any)
	for _, b := range kb {
		if cd := b.(map[string]any)["callback_data"].(string); len(cd) > 64 {
			t.Errorf("callback_data %d bytes", len(cd))
		}
	}
	fail = true
	_, err = tg.Send(context.Background(), delivery(cfg, "555", "high"))
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("bot token leaked in error: %v", err)
	}
	if _, err := (Telegram{Cfg: cfg}).Send(context.Background(), delivery(cfg, "1", "high")); !isPermanent(err) {
		t.Fatal("missing token must be permanent")
	}
}

func TestPushoverEmergencyPriorityOnlyForHighUrgency(t *testing.T) {
	var form url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		form = r.PostForm
		io.WriteString(w, `{"status":1,"request":"req-1"}`)
	}))
	defer srv.Close()
	cfg := testCfg(srv)
	po := Pushover{Cfg: cfg, Token: "apptok", APIBase: srv.URL}
	ref, err := po.Send(context.Background(), delivery(cfg, "userkey", "high"))
	if err != nil || ref != "req-1" || form.Get("priority") != "2" || form.Get("retry") == "" || form.Get("user") != "userkey" {
		t.Fatalf("ref=%q err=%v form=%v", ref, err, form)
	}
	if _, err := po.Send(context.Background(), delivery(cfg, "userkey", "low")); err != nil || form.Get("priority") != "" {
		t.Fatalf("low urgency must not use emergency priority: %v %v", err, form)
	}
}

func TestNtfyUrgentPriorityAndOneTapActions(t *testing.T) {
	var h http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h = r.Header
		io.WriteString(w, `{"id":"abc"}`)
	}))
	defer srv.Close()
	cfg := testCfg(srv)
	ref, err := (Ntfy{Cfg: cfg}).Send(context.Background(), delivery(cfg, srv.URL+"/oncall", "high"))
	if err != nil || ref != "abc" || h.Get("Priority") != "5" || !strings.Contains(h.Get("Actions"), "method=POST") {
		t.Fatalf("ref=%q err=%v headers=%v", ref, err, h)
	}
	if _, err := (Ntfy{Cfg: cfg}).Send(context.Background(), delivery(cfg, srv.URL, "high")); !isPermanent(err) {
		t.Fatal("topic-less ntfy address must be rejected")
	}
}

func TestSMTPBuildsMessageAndRejectsHeaderInjection(t *testing.T) {
	var msg string
	var to []string
	s := SMTP{Addr: "mail:25", From: "od@example.com", Send_: func(addr string, a smtp.Auth, from string, rcpt []string, m []byte) error {
		msg, to = string(m), rcpt
		return nil
	}}
	cfg := testCfg(nil)
	d := delivery(cfg, "oncall@example.com", "high")
	d.Message.Title = "line1\r\nBcc: evil@x.com"
	if _, err := s.Send(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.SplitN(msg, "\r\n\r\n", 2)[0], "\r\nBcc:") || len(to) != 1 {
		t.Fatalf("header injection via title: %q", msg)
	}
	if !strings.Contains(msg, "Acknowledge: https://od.example.com/a/") {
		t.Fatalf("no ack link: %q", msg)
	}
	for _, bad := range []string{"a@b.com\r\nBcc: x@y.com", "a@b.com,c@d.com", "nodomain"} {
		if _, err := s.Send(context.Background(), delivery(cfg, bad, "high")); !isPermanent(err) {
			t.Errorf("address %q accepted", bad)
		}
	}
}

func TestBlockPrivateRefusesLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	_, err := NewHTTPClient(true).Get(srv.URL)
	if err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("loopback reachable with BlockPrivate: %v", err)
	}
	if resp, err := NewHTTPClient(false).Get(srv.URL); err != nil {
		t.Fatalf("self-hosted default must allow internal targets: %v", err)
	} else {
		resp.Body.Close()
	}
}

func TestPushAdapterSendsOnlyIncidentAndUrgencyAndMapsGoneToPermanent(t *testing.T) {
	var gone atomic.Bool
	var gotBody string
	// A fake relay that skips signature checking: we only look at what core sends.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		if r.Header.Get(relay.HeaderSignature) == "" || r.Header.Get(relay.HeaderInstance) != "inst-push-test" {
			w.WriteHeader(401)
			return
		}
		if gone.Load() {
			w.WriteHeader(404)
			return
		}
	}))
	defer srv.Close()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	p := Push{Client: &relay.Client{BaseURL: srv.URL, InstanceID: "inst-push-test", Key: priv}}
	d := Delivery{Address: "handle0123456789abcdef", Message: Message{IncidentID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", Urgency: "high",
		Title: "db password=hunter2 is down", Body: "secret body", ViewURL: "https://x/y"}}
	if _, err := p.Send(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(gotBody, "hunter2") || strings.Contains(gotBody, "secret") || strings.Contains(gotBody, "https://x") {
		t.Fatalf("incident text leaked to the relay: %s", gotBody)
	}
	if !strings.Contains(gotBody, "handle0123456789abcdef") || !strings.Contains(gotBody, "aaaaaaaa-bbbb") {
		t.Fatalf("body: %s", gotBody)
	}
	gone.Store(true)
	_, err := p.Send(context.Background(), d)
	var perm Permanent
	if !errors.As(err, &perm) {
		t.Fatalf("gone device should be permanent, got %v", err)
	}
	if _, err := (Push{}).Send(context.Background(), d); !errors.As(err, &perm) {
		t.Fatalf("unconfigured push should be permanent, got %v", err)
	}
}
