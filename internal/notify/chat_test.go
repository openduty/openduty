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

// capture serves a fixed reply and records the last request.
type capture struct {
	method, path, auth string
	body               map[string]any
	reply              string
	status             int
}

func (c *capture) server() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.method, c.path, c.auth = r.Method, r.URL.RequestURI(), r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		c.body = nil
		json.Unmarshal(b, &c.body)
		if c.status != 0 {
			w.WriteHeader(c.status)
		}
		io.WriteString(w, c.reply)
	}))
}

func TestDiscordEmbedLinksNoMentionsAndRecordsMessageID(t *testing.T) {
	c := &capture{reply: `{"id":"1122"}`}
	srv := c.server()
	defer srv.Close()
	cfg := testCfg(srv)
	// The adapter only talks to discord.com in production; the test points the
	// address check at the mock by using a Discord-shaped path on the mock host.
	d := Discord{Cfg: cfg}
	if _, err := d.Send(context.Background(), delivery(cfg, "https://example.com/api/webhooks/1/x", "high")); err == nil || !isPermanent(err) {
		t.Fatalf("a non-Discord host must be refused: %v", err)
	}
	for _, bad := range []string{"http://discord.com/api/webhooks/1/x", "https://discord.com.evil.io/api/webhooks/1/x", "https://discord.com/other", "https://u:p@discord.com/api/webhooks/1/x"} {
		if ValidDiscordAddress(bad) {
			t.Fatalf("accepted %q", bad)
		}
	}
	if !ValidDiscordAddress("https://discord.com/api/webhooks/123/abcDEF") {
		t.Fatal("rejected a real-shaped URL")
	}
	// Exercise the payload against the mock by calling through a client that rewrites the host.
	cfg.HTTP = &http.Client{Transport: rewrite(srv)}
	d = Discord{Cfg: cfg} // rebuilt: the first one holds the pre-rewrite client and would reach the real network
	ref, err := d.Send(context.Background(), delivery(cfg, "https://discord.com/api/webhooks/123/abc", "high"))
	if err != nil || ref != "1122" {
		t.Fatalf("%q %v", ref, err)
	}
	if !strings.HasSuffix(c.path, "?wait=true") {
		t.Fatalf("path %s", c.path)
	}
	am := c.body["allowed_mentions"].(map[string]any)
	if p := am["parse"].([]any); len(p) != 0 {
		t.Fatalf("alert text could @-mention: %v", am)
	}
	emb := c.body["embeds"].([]any)[0].(map[string]any)
	if !strings.Contains(emb["title"].(string), "HIGH") || !strings.Contains(emb["description"].(string), "/a/") {
		t.Fatalf("%v", emb)
	}
}

// rewrite sends every request to the mock server regardless of host.
func rewrite(srv *httptest.Server) http.RoundTripper {
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r2 := r.Clone(r.Context())
		r2.URL.Scheme, r2.URL.Host = "http", strings.TrimPrefix(srv.URL, "http://")
		return http.DefaultTransport.RoundTrip(r2)
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTeamsAdaptiveCardHasActionLinks(t *testing.T) {
	c := &capture{}
	srv := c.server()
	defer srv.Close()
	cfg := testCfg(srv)
	if _, err := (Teams{Cfg: cfg}).Send(context.Background(), delivery(cfg, srv.URL, "low")); err == nil {
		// httptest URL is http, not https: must be refused.
		t.Fatal("plain http accepted")
	}
	cfg.HTTP = &http.Client{Transport: rewrite(srv)}
	if _, err := (Teams{Cfg: cfg}).Send(context.Background(), delivery(cfg, "https://prod-1.westus.logic.azure.com/workflows/x", "low")); err != nil {
		t.Fatal(err)
	}
	att := c.body["attachments"].([]any)[0].(map[string]any)
	if att["contentType"] != "application/vnd.microsoft.card.adaptive" {
		t.Fatalf("%v", att)
	}
	acts := att["content"].(map[string]any)["actions"].([]any)
	if len(acts) != 4 || acts[0].(map[string]any)["type"] != "Action.OpenUrl" {
		t.Fatalf("%v", acts)
	}
}

func TestGoogleChatCardAndHostCheck(t *testing.T) {
	c := &capture{reply: `{"name":"spaces/A/messages/B"}`}
	srv := c.server()
	defer srv.Close()
	cfg := testCfg(srv)
	g := GoogleChat{Cfg: cfg}
	if _, err := g.Send(context.Background(), delivery(cfg, "https://evil.example/v1/spaces/A/messages?key=k", "high")); !isPermanent(err) {
		t.Fatalf("foreign host: %v", err)
	}
	cfg.HTTP = &http.Client{Transport: rewrite(srv)}
	ref, err := (GoogleChat{Cfg: cfg}).Send(context.Background(), delivery(cfg, "https://chat.googleapis.com/v1/spaces/A/messages?key=k&token=t", "high"))
	if err != nil || ref != "spaces/A/messages/B" {
		t.Fatalf("%q %v", ref, err)
	}
	if _, ok := c.body["cardsV2"]; !ok {
		t.Fatalf("%v", c.body)
	}
}

func TestMatrixIsIdempotentEscapesHTMLAndNeedsConfig(t *testing.T) {
	c := &capture{reply: `{"event_id":"$ev1"}`}
	srv := c.server()
	defer srv.Close()
	cfg := testCfg(srv)
	m := Matrix{Cfg: cfg, Homeserver: srv.URL, AccessToken: "tok"}
	dv := delivery(cfg, "!room:example.org", "high")
	dv.Message.Title = `<script>alert(1)</script>`
	ref, err := m.Send(context.Background(), dv)
	if err != nil || ref != "$ev1" {
		t.Fatalf("%q %v", ref, err)
	}
	if c.method != "PUT" || c.auth != "Bearer tok" || !strings.HasSuffix(c.path, "/send/m.room.message/n1") || !strings.Contains(c.path, "%21room:example.org") {
		t.Fatalf("%s %s %s", c.method, c.path, c.auth)
	}
	if fb := c.body["formatted_body"].(string); strings.Contains(fb, "<script>") {
		t.Fatalf("unescaped HTML: %s", fb)
	}
	for _, bad := range []string{"#alias:example.org", "!noserver", "!a b:c", "room:example.org", ""} {
		if ValidMatrixRoom(bad) {
			t.Fatalf("accepted %q", bad)
		}
	}
	if _, err := (Matrix{Cfg: cfg}).Send(context.Background(), dv); !isPermanent(err) {
		t.Fatalf("unconfigured: %v", err)
	}
	c.status = 403
	if _, err := m.Send(context.Background(), dv); !isPermanent(err) {
		t.Fatalf("403 must not be retried forever: %v", err)
	}
}

func TestWebhookReturnsReceiverRef(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"ref":"sig-77"}`) }))
	defer srv.Close()
	cfg := testCfg(srv)
	ref, err := (Webhook{Cfg: cfg}).Send(context.Background(), delivery(cfg, srv.URL, "high"))
	if err != nil || ref != "sig-77" {
		t.Fatalf("%q %v", ref, err)
	}
}

func TestMattermostAddressShape(t *testing.T) {
	for addr, want := range map[string]bool{
		"https://chat.example.com/hooks/abcdefghij1234567890123456":       true,
		"https://chat.example.com/hooks/abcdefghij1234567890123456/":      true,
		"https://example.com/mattermost/hooks/abcdefghij1234567890123456": true,
		"https://10.0.0.5:8065/hooks/abcdefghij1234567890123456":          true,
		"http://chat.example.com/hooks/abcdefghij1234567890123456":        false,
		"https://u:p@chat.example.com/hooks/abcdefghij1234567890123456":   false,
		"https://chat.example.com/hooks/abcdefghij1234567890123456?x=1":   false,
		"https://chat.example.com/hooks/abcdefghij1234567890123456#frag":  false,
		"https://chat.example.com/hooks/short":                            false,
		"https://chat.example.com/hooks/":                                 false,
		"https://chat.example.com/api/v4/posts":                           false,
		"https://chat.example.com/myhooks/abcdefghij1234567890123456":     false,
		"https://chat.example.com/hooks/abcdefghij1234567890123456/extra": false,
		"https://chat.example.com/hooks/abcdefghij12345678901234/../../x": false,
		"": false,
		"chat.example.com/hooks/abcdefghij1234567890123456": false,
	} {
		if got := ValidMattermostAddress(addr); got != want {
			t.Errorf("%q: %v, want %v", addr, got, want)
		}
	}
}

func TestMattermostPostsAnAttachmentWithLinksAndNoMentions(t *testing.T) {
	c := &capture{reply: "ok"}
	srv := c.server()
	defer srv.Close()
	cfg := testCfg(srv)
	cfg.HTTP = &http.Client{Transport: rewrite(srv)}
	x := Mattermost{Cfg: cfg}

	if _, err := x.Send(context.Background(), delivery(cfg, "https://chat.example.com/api/v4/posts", "high")); err == nil || !isPermanent(err) {
		t.Fatalf("a non-webhook address must be refused permanently: %v", err)
	}
	if c.method != "" {
		t.Fatal("a request was sent for a bad address")
	}

	d := delivery(cfg, "https://chat.example.com/hooks/abcdefghij1234567890123456", "high")
	d.Message.Title = "@channel @all @here @bob db\r\ndown"
	ref, err := x.Send(context.Background(), d)
	if err != nil || ref != "" {
		t.Fatalf("%q %v", ref, err)
	}
	if c.method != "POST" || c.path != "/hooks/abcdefghij1234567890123456" {
		t.Fatalf("%s %s", c.method, c.path)
	}
	att := c.body["attachments"].([]any)[0].(map[string]any)
	title, fallback, text := att["title"].(string), att["fallback"].(string), att["text"].(string)
	for _, s := range []string{title, fallback} {
		for _, mention := range []string{"@channel", "@all", "@here", "@bob"} {
			if strings.Contains(s, mention) {
				t.Fatalf("%q can still notify %s", s, mention)
			}
		}
		if strings.ContainsAny(s, "\r\n") {
			t.Fatalf("%q spans lines", s)
		}
	}
	if !strings.Contains(title, "HIGH") || att["color"] != "#dc2626" || att["title_link"] != d.Message.ViewURL {
		t.Fatalf("%v", att)
	}
	for _, label := range []string{"[Acknowledge](", "[Snooze 1h](", "[Resolve](", "[Open]("} {
		if !strings.Contains(text, label) {
			t.Fatalf("missing %s in %q", label, text)
		}
	}
	// Alert text appears in no markdown-rendered field: only OpenDuty's own labels and links do.
	if strings.Contains(text, "channel") {
		t.Fatalf("alert text leaked into the markdown body: %q", text)
	}
	// Low urgency uses the calm colour.
	d.Message.Urgency = "low"
	if _, err := x.Send(context.Background(), d); err != nil || c.body["attachments"].([]any)[0].(map[string]any)["color"] != "#6366f1" {
		t.Fatalf("%v %v", err, c.body)
	}
}

func TestMattermostFailuresAreClassified(t *testing.T) {
	for status, permanent := range map[int]bool{400: true, 404: true, 500: false, 429: false} {
		c := &capture{reply: "nope", status: status}
		srv := c.server()
		cfg := testCfg(srv)
		cfg.HTTP = &http.Client{Transport: rewrite(srv)}
		_, err := (Mattermost{Cfg: cfg}).Send(context.Background(), delivery(cfg, "https://chat.example.com/hooks/abcdefghij1234567890123456", "low"))
		srv.Close()
		if err == nil || isPermanent(err) != permanent {
			t.Errorf("%d: err=%v permanent=%v, want permanent=%v", status, err, isPermanent(err), permanent)
		}
	}
}

func TestMattermostIsRegisteredAndNeedsNoCredential(t *testing.T) {
	if _, ok := FromEnv(Config{})["mattermost"]; !ok {
		t.Fatal("not registered")
	}
}
