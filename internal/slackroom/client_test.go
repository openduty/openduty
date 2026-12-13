package slackroom

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestChannelNamesAreDeterministicSafeAndShort(t *testing.T) {
	a := ChannelName("0f3a9c1e-1111-2222-3333-444455556666", "Checkout API")
	if a != "inc-0f3a9c1e-checkout-api" || a != ChannelName("0f3a9c1e-1111-2222-3333-444455556666", "Checkout API") {
		t.Fatal(a)
	}
	long := ChannelName("0f3a9c1e-1111-2222-3333-444455556666", strings.Repeat("Ab ", 60))
	if len(long) > 80 || strings.ContainsAny(long, " A_") && strings.Contains(long, " ") || strings.HasSuffix(long, "-") {
		t.Fatalf("%q", long)
	}
	if n := ChannelName("0f3a9c1e-1111-2222-3333-444455556666", "***"); n != "inc-0f3a9c1e" {
		t.Fatal(n)
	}
}

func TestMrkdwnEscapesMarkupAndTruncates(t *testing.T) {
	if got := mrkdwn("a <!here> & b\nc", 100); got != "a &lt;!here&gt; &amp; b c" {
		t.Fatal(got)
	}
	if got := mrkdwn(strings.Repeat("x", 300), 10); len([]rune(got)) != 10 || !strings.HasSuffix(got, "…") {
		t.Fatal(got)
	}
}

func serve(t *testing.T, h http.HandlerFunc) *Client {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &Client{Token: "xoxb-test", BaseURL: srv.URL}
}

func TestTheClientSendsTheTokenAndTheNameAndReadsTheChannel(t *testing.T) {
	var gotAuth, gotPath string
	var gotBody map[string]any
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		_, _ = w.Write([]byte(`{"ok":true,"channel":{"id":"C123"}}`))
	})
	id, err := c.CreateChannel(context.Background(), "inc-abc")
	if err != nil || id != "C123" || gotAuth != "Bearer xoxb-test" || gotPath != "/conversations.create" || gotBody["name"] != "inc-abc" || gotBody["is_private"] != false {
		t.Fatalf("%v %q %q %v %v", err, id, gotAuth, gotPath, gotBody)
	}
}

func TestSlackErrorsAreClassifiedAsPermanentOrRetryable(t *testing.T) {
	cases := []struct {
		name      string
		h         http.HandlerFunc
		code      string
		permanent bool
		retry     time.Duration
	}{
		{"missing scope", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"ok":false,"error":"missing_scope"}`))
		}, "missing_scope", true, 0},
		{"bad token", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"ok":false,"error":"invalid_auth"}`))
		}, "invalid_auth", true, 0},
		{"name taken", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"ok":false,"error":"name_taken"}`))
		}, "name_taken", false, 0},
		{"rate limited", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(429)
		}, "ratelimited", false, 7 * time.Second},
		{"outage", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }, "http_503", false, 0},
		{"garbage", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`<html>`)) }, "http_200", false, 0},
	}
	for _, c := range cases {
		cl := serve(t, c.h)
		_, err := cl.CreateChannel(context.Background(), "x")
		var se *Error
		if !errors.As(err, &se) || se.Code != c.code || se.Permanent != c.permanent || se.RetryAfter != c.retry {
			t.Errorf("%s: %+v", c.name, err)
		}
	}
	// Nothing listening: a network error, which is retried.
	cl := &Client{Token: "t", BaseURL: "http://127.0.0.1:1"}
	var se *Error
	if err := cl.PostMessage(context.Background(), "C1", "x"); !errors.As(err, &se) || se.Code != "network" || se.Permanent {
		t.Fatalf("%v", err)
	}
}

func TestFindChannelPagesThroughTheList(t *testing.T) {
	var calls int32
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &in)
		atomic.AddInt32(&calls, 1)
		if in["cursor"] == "" {
			_, _ = w.Write([]byte(`{"ok":true,"channels":[{"id":"C1","name":"general"}],"response_metadata":{"next_cursor":"p2"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"channels":[{"id":"C2","name":"inc-abc"}],"response_metadata":{"next_cursor":""}}`))
	})
	if id, err := c.FindChannel(context.Background(), "inc-abc"); err != nil || id != "C2" || calls != 2 {
		t.Fatalf("%q %v %d", id, err, calls)
	}
	if id, _ := c.FindChannel(context.Background(), "nope"); id != "" {
		t.Fatal("found a channel that is not there")
	}
}

func TestHintsNameTheFix(t *testing.T) {
	if !strings.Contains(Hint("missing_scope"), "channels:manage") || !strings.Contains(Hint("invalid_auth"), "OPENDUTY_SLACK_BOT_TOKEN") || Hint("other") != "" {
		t.Fatal("hints")
	}
}
