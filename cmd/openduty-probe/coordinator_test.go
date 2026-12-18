package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func regionalFixture(t *testing.T, run func(context.Context, string, job) outcome) (*coordinator, []*httptest.Server) {
	t.Helper()
	var workers []worker
	var servers []*httptest.Server
	for i, id := range []string{"fra-1", "ewr-1", "sin-1"} {
		token := strings.Repeat(id, 8)
		s := httptest.NewServer(&server{destinations: map[string]string{"example.com": "8.8.8.8"}, location: id, token: token, run: func(ctx context.Context, j job) outcome { return run(ctx, id, j) }})
		t.Cleanup(s.Close)
		servers = append(servers, s)
		workers = append(workers, worker{location: location{ID: id, City: id, Provider: "fixture", IP: fmt.Sprintf("8.8.8.%d", i+1)}, URL: s.URL, Token: token})
	}
	cfg, _ := json.Marshal(map[string]any{"workers": workers, "max_locations": 3})
	c, err := newCoordinator(string(cfg))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.client.CloseIdleConnections)
	c.refresh(t.Context())
	return c, servers
}

const three = `{"site":"Example.com","tool":"http","locations":["fra-1","ewr-1","sin-1"]}`

func regionalRequest(t *testing.T, c *coordinator, path, body string, want int) string {
	t.Helper()
	method := "POST"
	if body == "" {
		method = "GET"
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer private")
	r.Header.Set("Cookie", "secret")
	w := httptest.NewRecorder()
	c.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
	}
	return w.Body.String()
}

func TestRegionalDispatch(t *testing.T) {
	var hits atomic.Int32
	ready := make(chan struct{})
	sources := map[string]string{"fra-1": "127.1.0.1", "ewr-1": "127.2.0.1", "sin-1": "127.3.0.1"}
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if runtime.GOOS == "linux" && host != sources[r.URL.Path[1:]] {
			t.Errorf("source %s for %s", host, r.URL.Path)
		}
		if !net.ParseIP(host).IsLoopback() || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected source or headers")
		}
		if hits.Add(1) == 3 {
			close(ready)
		}
		select {
		case <-ready:
		case <-r.Context().Done():
			return
		}
		w.WriteHeader(204)
	}))
	defer endpoint.Close()
	c, servers := regionalFixture(t, func(ctx context.Context, id string, j job) outcome {
		tr := endpoint.Client().Transport.(*http.Transport).Clone()
		defer tr.CloseIdleConnections()
		if runtime.GOOS == "linux" {
			tr.DialContext = (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(sources[id])}}).DialContext
		}
		req, _ := http.NewRequestWithContext(ctx, "GET", endpoint.URL+"/"+id, nil)
		resp, err := (&http.Client{Transport: tr}).Do(req)
		if err != nil {
			return outcome{Error: "timeout"}
		}
		resp.Body.Close()
		return outcome{OK: true, Total: 17, Details: map[string]any{"status": resp.StatusCode, "ttfb_ms": 12, "body": "secret", "cookies": "secret"}}
	})
	locations := regionalRequest(t, c, "/v1/locations", "", 200)
	regionalRequest(t, c, "/v1/check", strings.Replace(three, "http", "tcp", 1), 400)
	if strings.Contains(locations, `"tcp"`) || strings.Contains(locations, `"icmp"`) || strings.Count(locations, `"healthy":true`) != 3 || strings.Contains(locations, "127.0.0.1") || strings.Contains(locations, "fra-1fra-1") {
		t.Fatal(locations)
	}
	c.deadline = time.Second
	got := regionalRequest(t, c, "/v1/check", three, 200)
	if hits.Load() != 3 || strings.Count(got, `"status":204`) != 3 || strings.Contains(got, "secret") {
		t.Fatal(got)
	}
	servers[1].Close()
	c.refresh(t.Context())
	for _, path := range []string{"/v1/check", "/mcp"} {
		body := three
		if path == "/mcp" {
			body = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"regional_check","arguments":` + three + `}}`
		}
		got := regionalRequest(t, c, path, body, 200)
		if path == "/mcp" {
			var rpc struct {
				Result struct{ Content []struct{ Text string } }
			}
			if json.Unmarshal([]byte(got), &rpc) != nil || len(rpc.Result.Content) != 1 {
				t.Fatal(got)
			}
			got = rpc.Result.Content[0].Text
		}
		var data struct {
			Results []struct {
				Location, State string
				OK              *bool
				Total           int `json:"total_ms"`
			}
		}
		if json.Unmarshal([]byte(got), &data) != nil || len(data.Results) != 3 {
			t.Fatal(got)
		}
		a, b, d := data.Results[0], data.Results[1], data.Results[2]
		if a.State != "ok" || a.Total != 17 || b.Location != "ewr-1" || b.State != "unavailable" || b.OK != nil || d.State != "ok" {
			t.Fatal(got)
		}
	}
}

func TestRegionalDeadline(t *testing.T) {
	c, _ := regionalFixture(t, func(ctx context.Context, id string, j job) outcome {
		switch id {
		case "fra-1":
			<-ctx.Done()
		case "ewr-1":
			return outcome{Error: "timeout"}
		}
		return outcome{OK: true}
	})
	c.deadline = 300 * time.Millisecond
	start := time.Now()
	got := regionalRequest(t, c, "/v1/check", three, 200)
	if time.Since(start) > time.Second || !strings.Contains(got, `"state":"unavailable"`) || !strings.Contains(got, `"state":"timeout"`) || !strings.Contains(got, `"state":"ok"`) {
		t.Fatal(got)
	}
}

func TestRegionalQuota(t *testing.T) {
	var hits atomic.Int32
	c, _ := regionalFixture(t, func(context.Context, string, job) outcome { hits.Add(1); return outcome{OK: true} })
	for _, bad := range []string{`"fra-1","fra-1"`, `"missing"`, `"all","sin-1"`, ""} {
		regionalRequest(t, c, "/v1/check", strings.Replace(three, `"fra-1","ewr-1","sin-1"`, bad, 1), 400)
	}
	for _, bad := range []string{"localhost", "169.254.169.254", "user:pass@example.com", "site.internal"} {
		regionalRequest(t, c, "/v1/check", strings.Replace(three, "Example.com", bad, 1), 400)
	}
	all := strings.Replace(three, `"fra-1","ewr-1","sin-1"`, `"all"`, 1)
	for range 3 {
		regionalRequest(t, c, "/v1/check", all, 200)
	}
	regionalRequest(t, c, "/v1/check", strings.ToLower(three), 429)
	for range 2 {
		regionalRequest(t, c, "/v1/check", strings.Replace(three, "Example.com", "other.org", 1), 200)
	}
	regionalRequest(t, c, "/v1/check", strings.Replace(three, "Example.com", "third.org", 1), 429)
	if hits.Load() != 15 {
		t.Fatal(hits.Load())
	}
}

func TestRegionalCredentialsAndProxy(t *testing.T) {
	c, servers := regionalFixture(t, func(context.Context, string, job) outcome { return outcome{OK: true} })
	w := &c.Workers[0]
	previous := w.Heartbeat
	s := servers[0].Config.Handler.(*server)
	s.token = strings.Repeat("x", 40)
	c.refresh(t.Context())
	if w.Healthy || w.Heartbeat != previous {
		t.Fatal("revoked credential renewed heartbeat")
	}
	c.Max = 1
	all := strings.Replace(three, `"fra-1","ewr-1","sin-1"`, `"all"`, 1)
	regionalRequest(t, c, "/v1/check", three, 400)
	if got := regionalRequest(t, c, "/v1/check", all, 200); !strings.Contains(got, "ewr-1") || strings.Contains(got, "sin-1") {
		t.Fatal(got)
	}
	w.Token = s.token
	c.refresh(t.Context())
	if !w.Healthy || w.Heartbeat == previous {
		t.Fatal("rotation failed")
	}
	c.TrustProxy = true
	for _, tc := range []struct {
		peer, ip string
		status   int
	}{
		{"127.0.0.1:42", "", 400}, {"127.0.0.1:42", "invalid", 400}, {"192.0.2.1:42", "1.2.3.4", 400}, {"127.0.0.1:42", "1.2.3.4", 200},
	} {
		r := httptest.NewRequest("POST", "/v1/check", strings.NewReader(all))
		r.RemoteAddr = tc.peer
		r.Header.Set("X-Real-IP", tc.ip)
		rec := httptest.NewRecorder()
		c.ServeHTTP(rec, r)
		if rec.Code != tc.status {
			t.Fatal(tc, rec.Code)
		}
	}
	if c.limits.clients["1.2.3.4"] != 1 {
		t.Fatal(c.limits.clients)
	}
}
