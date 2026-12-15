package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCloudflareEmailSendsOneJSONRequest(t *testing.T) {
	var path, auth, ctype string
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth, ctype = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &got)
		io.WriteString(w, `{"success":true,"errors":[],"messages":[],"result":{"message_id":"m-1","delivered":["you@example.com"],"permanent_bounces":[],"queued":[]}}`)
	}))
	defer srv.Close()
	cfg := testCfg(srv)
	c := CloudflareEmail{Cfg: cfg, Account: "acc123", Token: "tok-secret", From: "noreply@example.com", APIBase: srv.URL}
	d := delivery(cfg, "you@example.com", "high")
	d.Message.UnsubscribeURL = "https://od.example/unsub/abc"
	ref, err := c.Send(context.Background(), d)
	if err != nil || ref != "m-1" {
		t.Fatalf("ref=%q err=%v", ref, err)
	}
	if path != "/client/v4/accounts/acc123/email/sending/send" || auth != "Bearer tok-secret" || ctype != "application/json" {
		t.Errorf("path=%q auth=%q type=%q", path, auth, ctype)
	}
	if got["from"] != "noreply@example.com" || got["to"] != "you@example.com" || !strings.HasPrefix(got["subject"].(string), "[OpenDuty HIGH]") || !strings.Contains(got["text"].(string), "View: ") {
		t.Errorf("body = %v", got)
	}
	h, _ := got["headers"].(map[string]any)
	if h["List-Unsubscribe"] != "<https://od.example/unsub/abc>" || h["List-Unsubscribe-Post"] != "List-Unsubscribe=One-Click" {
		t.Errorf("headers = %v", got["headers"])
	}
}

func TestCloudflareEmailErrorsAreClassifiedAndNeverShowTheToken(t *testing.T) {
	status, body := 200, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	defer srv.Close()
	cfg := testCfg(srv)
	c := CloudflareEmail{Cfg: cfg, Account: "a", Token: "tok-secret", From: "n@example.com", APIBase: srv.URL}
	send := func() error {
		_, err := c.Send(context.Background(), delivery(cfg, "you@example.com", "low"))
		return err
	}

	status, body = 403, `{"success":false,"errors":[{"code":10204,"message":"sender not configured tok-secret"}],"result":null}`
	if err := send(); !isPermanent(err) || strings.Contains(err.Error(), "tok-secret") {
		t.Errorf("403 must be permanent and must not echo the token: %v", err)
	}
	status, body = 429, `{"success":false,"errors":[{"code":10004,"message":"throttled"}]}`
	if err := send(); err == nil || isPermanent(err) {
		t.Errorf("429 must be retried, got %v", err)
	}
	status, body = 503, `{}`
	if err := send(); err == nil || isPermanent(err) {
		t.Errorf("5xx must be retried, got %v", err)
	}
	status, body = 200, `{"success":true,"result":{"message_id":"x","permanent_bounces":["you@example.com"]}}`
	if err := send(); !isPermanent(err) {
		t.Errorf("a permanent bounce must not be retried: %v", err)
	}
	status, body = 200, `{"success":false,"errors":[{"code":10001,"message":"bad"}]}`
	if err := send(); !isPermanent(err) {
		t.Errorf("success:false must be refused: %v", err)
	}
}

func TestCloudflareEmailRefusesBadAddressesAndMissingConfig(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()
	cfg := testCfg(srv)
	c := CloudflareEmail{Cfg: cfg, Account: "a", Token: "t", From: "n@example.com", APIBase: srv.URL}
	for _, addr := range []string{"a@b.com\r\nBcc: x@y.com", "a@b.com,c@d.com", "nobody", "<a@b.com>"} {
		if _, err := c.Send(context.Background(), delivery(cfg, addr, "low")); !isPermanent(err) {
			t.Errorf("%q must be refused: %v", addr, err)
		}
	}
	if _, err := (CloudflareEmail{Cfg: cfg, APIBase: srv.URL}).Send(context.Background(), delivery(cfg, "a@b.com", "low")); !isPermanent(err) {
		t.Error("an unconfigured adapter must refuse")
	}
	if called {
		t.Error("nothing should have been sent")
	}
}

func TestFromEnvEmailProviders(t *testing.T) {
	t.Setenv("OPENDUTY_CLOUDFLARE_EMAIL_ACCOUNT_ID", "acc")
	t.Setenv("OPENDUTY_CLOUDFLARE_EMAIL_API_TOKEN", "tok")
	t.Setenv("OPENDUTY_SMTP_FROM", "n@example.com")
	if _, ok := FromEnv(Config{})["email"].(CloudflareEmail); !ok {
		t.Fatal("Cloudflare credentials must enable the email kind")
	}
	t.Setenv("OPENDUTY_SMTP_ADDR", "mail:25")
	if _, ok := FromEnv(Config{})["email"].(SMTP); !ok {
		t.Fatal("SMTP wins when both are configured")
	}
}
