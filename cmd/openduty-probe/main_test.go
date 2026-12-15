package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"
)

func request(s *server, method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestAPI(t *testing.T) {
	s := &server{token: "test", location: "fra-1", run: func(ctx context.Context, j job) outcome {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > timeout || j.Site != "example.com" || j.Tool != "http" {
			t.Fatalf("bad job: %+v", j)
		}
		return outcome{OK: true, Details: map[string]any{"status": 200}}
	}}
	const body = `{"site":"Example.COM","tool":"http"}`
	for _, tc := range []struct {
		method, path, token, body string
		status                    int
	}{
		{"POST", "/v1/check", "bad", body, 401},
		{"GET", "/healthz", "", "", 401},
		{"GET", "/healthz", "test", "", 200},
		{"GET", "/missing", "test", "", 404},
		{"POST", "/healthz", "test", "", 405},
		{"GET", "/v1/check", "test", "", 405},
		{"POST", "/v1/check", "test", body + "{}", 400},
		{"POST", "/v1/check", "test", body + strings.Repeat(" ", 1024), 400},
		{"POST", "/v1/check", "test", `{"site":"example.com","tool":"http","headers":{}}`, 400},
		{"POST", "/v1/check", "test", body, 200},
	} {
		w := request(s, tc.method, tc.path, tc.token, tc.body)
		if w.Code != tc.status {
			t.Errorf("%s %s: %d want %d", tc.method, tc.path, w.Code, tc.status)
		}
		if w.Code == 200 {
			var data map[string]any
			if json.Unmarshal(w.Body.Bytes(), &data) != nil || data["location"] != "fra-1" {
				t.Fatal(w.Body.String())
			}
			if tc.path == "/v1/check" && (data["ok"] != true || data["site"] != "example.com" || data["started_at"] == nil) {
				t.Fatal(data)
			}
		}
	}
}

func TestTargets(t *testing.T) {
	for _, site := range []string{"", "localhost", "site.local", "127.0.0.1", "1.1.1.1", "::1", "a.internal", "example.com:9000", "https://example.com", "user@example.com", "example.com/a", "a..com", "-a.example.org"} {
		j := job{Site: site, Tool: "http"}
		if j.normalize() {
			t.Errorf("accepted %q", site)
		}
	}
	for _, tool := range []string{"http", "dns", "tls", "tcp", "host", "journey", ""} {
		j := job{Site: "www.example.com", Tool: tool}
		if j.normalize() != (tool == "http" || tool == "dns" || tool == "tls") {
			t.Error(tool)
		}
	}
}

func TestLimits(t *testing.T) {
	s := &server{}
	for i := 0; i < 4; i++ {
		if !s.acquire("a.com") {
			t.Fatal("no slot")
		}
	}
	if s.acquire("b.com") {
		t.Fatal("exceeded concurrency")
	}
	for i := 0; i < 4; i++ {
		s.release()
	}
	for i := 0; i < 6; i++ {
		if !s.acquire("a.com") {
			t.Fatal("early limit")
		}
		s.release()
	}
	if s.acquire("a.com") {
		t.Fatal("exceeded host quota")
	}
	s.total = 60
	if s.acquire("b.com") {
		t.Fatal("exceeded global quota")
	}
	s.reset = time.Now().Add(-time.Second)
	if !s.acquire("a.com") {
		t.Fatal("did not reset")
	}
}

func TestCancelled(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for _, tool := range []string{"http", "tls", "dns"} {
		got := measure(ctx, job{Site: "example.com", Tool: tool})
		if got.OK || got.Error != "timeout" {
			t.Errorf("%s: %+v", tool, got)
		}
	}
}

func TestTrace(t *testing.T) {
	var p phases
	tr := p.trace()
	tr.DNSStart(httptrace.DNSStartInfo{})
	tr.DNSDone(httptrace.DNSDoneInfo{})
	tr.ConnectStart("tcp", "")
	tr.ConnectDone("tcp", "", nil)
	tr.TLSHandshakeStart()
	tr.TLSHandshakeDone(tls.ConnectionState{}, nil)
	details := map[string]any{}
	p.add(details)
	for _, key := range []string{"dns_ms", "tcp_ms", "tls_ms"} {
		if _, ok := details[key]; !ok {
			t.Error(key)
		}
	}
}
