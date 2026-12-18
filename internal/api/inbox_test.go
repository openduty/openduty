package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"path"
	"strings"
	"testing"
	"time"
)

type inboxGrant struct {
	URL     string    `json:"inbox_url"`
	Capture string    `json:"capture_url"`
	Token   string    `json:"read_token"`
	Expires time.Time `json:"expires_at"`
}

func TestWebhookInbox(t *testing.T) {
	now := time.Now().UTC()
	s := &Server{Now: func() time.Time { return now }, BaseURL: "https://api.example/"}
	h := s.Handler()
	call := func(method, url, token, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, url, strings.NewReader(body))
		r.Header.Set("Origin", "https://website.example")
		r.Header.Set("Cookie", "secret=LEAK")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Access-Control-Allow-Origin") != "*" || strings.Contains(w.Body.String(), "LEAK") {
			t.Fatalf("%s expected %d, got %d %v %.300s", method, want, w.Code, w.Header(), w.Body.String())
		}
		return w.Body.String()
	}
	create := func() inboxGrant {
		var g inboxGrant
		if err := json.Unmarshal([]byte(call("POST", inboxPath, "", "", 201)), &g); err != nil || g.Token == "" || !strings.HasPrefix(g.Capture, g.URL+"/") || strings.Contains(g.Capture, g.Token) || !g.Expires.Equal(now.Add(inboxTTL)) {
			t.Fatal("invalid grant", err)
		}
		return g
	}
	a, b := create(), create()
	call("OPTIONS", a.URL, "", "", 204)
	for _, token := range []string{"", path.Base(a.Capture), b.Token} {
		call("GET", a.URL, token, "", 404)
		call("DELETE", a.URL, token, "", 404)
	}
	call("POST", a.URL+"/"+path.Base(b.Capture), "", "{}", 404)
	call("POST", a.URL+"/"+a.Token, "", "{}", 404)
	for _, fixture := range []string{
		`{"routing_key":"LEAK","event_action":"trigger","payload":{"summary":"PagerDuty","severity":"critical","source":"host"}}`,
		`{"action":"Create","alert":{"id":9007199254740993,"message":"Opsgenie","details":{"apiKey":"LEAK"}}}`,
		`{"receiver":"Grafana","status":"firing","alerts":[{"annotations":{"summary":"Bearer LEAK12345678"}}]}`,
		`{"version":"4","receiver":"Alertmanager","alerts":[{"labels":{"alertname":"HighCPU","password":"LEAK"},"annotations":{"url":"https://host/?token=LEAK"}}]}`,
	} {
		call("POST", a.Capture+"?secret=LEAK", "LEAK", fixture, 204)
	}
	got := call("GET", a.URL, a.Token, "", 200)
	for _, name := range []string{"PagerDuty", "9007199254740993", "Opsgenie", "Grafana", "Alertmanager", "[REDACTED]"} {
		if !strings.Contains(got, name) {
			t.Fatal(got)
		}
	}
	if strings.Contains(got, a.Token) || strings.Contains(got, path.Base(a.Capture)) {
		t.Fatal("credential echoed")
	}
	if !strings.Contains(call("GET", b.URL, b.Token, "", 200), `"events":[]`) {
		t.Fatal("cross-inbox data")
	}
	call("DELETE", a.URL, a.Token, "", 204)
	call("POST", a.Capture, "", "{}", 404)
	call("GET", a.URL, a.Token, "", 404)
	call("POST", b.Capture, "", strings.Repeat("x", captureBytes+1), 413)
	for _, bad := range []string{"null", "[]", "{LEAK", "{}{}"} {
		call("POST", b.Capture, "", bad, 400)
	}
	for i := range captureCount {
		call("POST", b.Capture, "", fmt.Sprintf(`{"n":%d}`, i), 204)
	}
	call("POST", b.Capture, "", "{}", 429)
	for range 59 {
		call("GET", b.URL, b.Token, "", 200)
	}
	call("GET", b.URL, b.Token, "", 429)
	c := create()
	for range 20 {
		call("POST", c.Capture, "", "", 400)
	}
	call("POST", c.Capture, "", "{}", 429)
	call("DELETE", c.URL, c.Token, "", 204)
	for range 2 {
		g := create()
		call("DELETE", g.URL, g.Token, "", 204)
	}
	call("POST", inboxPath, "", "", 429)
	now = b.Expires.Add(-time.Nanosecond)
	call("GET", b.URL, b.Token, "", 200)
	now = b.Expires
	call("POST", b.Capture, "", "{}", 404)
	call("GET", b.URL, b.Token, "", 404)
	call("DELETE", b.URL, b.Token, "", 404)
}

type uploadReader struct{ read func() }

func (u uploadReader) Read(p []byte) (int, error) { u.read(); return copy(p, "{}"), io.EOF }

func TestWebhookInboxDeletedDuringUpload(t *testing.T) {
	h := (&Server{}).Handler()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", inboxPath, nil))
	var g inboxGrant
	if err := json.Unmarshal(w.Body.Bytes(), &g); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", g.Capture, uploadReader{func() {
		d := httptest.NewRequest("DELETE", g.URL, nil)
		d.Header.Set("Authorization", "Bearer "+g.Token)
		out := httptest.NewRecorder()
		h.ServeHTTP(out, d)
		if out.Code != 204 {
			t.Fatal(out.Code)
		}
	}})
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}

func TestWebhookInboxCapacity(t *testing.T) {
	now := time.Now()
	h := (&Server{Now: func() time.Time { return now }}).Handler()
	var first inboxGrant
	for i := range inboxCapacity + 1 {
		if i == 100 {
			now = now.Add(time.Minute)
		}
		r := httptest.NewRequest("POST", inboxPath, nil)
		r.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", i+1)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if i == inboxCapacity {
			if w.Code != 429 {
				t.Fatal(w.Code)
			}
			break
		}
		if w.Code != 201 {
			t.Fatal(i, w.Code)
		}
		if i == 0 {
			if err := json.Unmarshal(w.Body.Bytes(), &first); err != nil {
				t.Fatal(err)
			}
		}
	}
	r := httptest.NewRequest("DELETE", first.URL, nil)
	r.Header.Set("Authorization", "Bearer "+first.Token)
	h.ServeHTTP(httptest.NewRecorder(), r)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", inboxPath, nil))
	if w.Code != 201 {
		t.Fatal(w.Code)
	}
}
