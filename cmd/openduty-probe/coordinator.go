package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/openduty/openduty/internal/publicnet"
)

var publicTools = []string{"http", "tls", "dns"}

type location struct {
	ID        string     `json:"id"`
	City      string     `json:"city"`
	Provider  string     `json:"provider"`
	IP        string     `json:"outbound_ip"`
	Tools     []string   `json:"tools"`
	Healthy   bool       `json:"healthy"`
	Heartbeat *time.Time `json:"last_heartbeat"`
}
type worker struct {
	location
	URL   string
	Token string
}
type coordinator struct {
	TrustProxy bool     `json:"trust_proxy"`
	Max        int      `json:"max_locations"`
	Workers    []worker `json:"workers"`
	client     http.Client
	deadline   time.Duration
	mu         sync.Mutex
	limits     limits
}

func strict(data []byte, v any) bool {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(&struct{}{}) == io.EOF
}

func newCoordinator(config string) (*coordinator, error) {
	c := &coordinator{deadline: timeout + time.Second}
	invalid := errors.New("invalid registry")
	if !strict([]byte(config), c) || c.Max < 1 || c.Max > 10 || len(c.Workers) == 0 || len(c.Workers) > 32 {
		return nil, invalid
	}
	ids, tokens := map[string]bool{}, map[string]bool{}
	for i, w := range c.Workers {
		u, err := url.Parse(w.URL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" ||
			(u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) ||
			!locationID.MatchString(w.ID) || w.ID == "all" || ids[w.ID] || tokens[w.Token] || !validToken(w.Token) || w.City == "" || w.Provider == "" || !publicnet.IsPublic(net.ParseIP(w.IP)) {
			return nil, invalid
		}
		ids[w.ID], tokens[w.Token] = true, true
		c.Workers[i].Healthy = false
		c.Workers[i].Heartbeat = nil
		c.Workers[i].Tools = nil
	}
	c.client.Transport = &http.Transport{MaxResponseHeaderBytes: 8192}
	c.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c, nil
}

func (c *coordinator) call(ctx context.Context, w *worker, j *job, out any) bool {
	method, path := "GET", "/healthz"
	var body []byte
	if j != nil {
		method, path = "POST", "/v1/check"
		body, _ = json.Marshal(j)
	}
	req, err := http.NewRequestWithContext(ctx, method, w.URL+path, bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+w.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return false
	}
	const maxReply = 128 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	return err == nil && len(data) <= maxReply && json.Unmarshal(data, out) == nil
}

func (c *coordinator) poll(ctx context.Context) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			c.refresh(ctx)
		}
	}
}

func (c *coordinator) refresh(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := range c.Workers {
		w := &c.Workers[i]
		wg.Go(func() {
			var h struct {
				Location string
				Tools    []string
			}
			ok := c.call(ctx, w, nil, &h) && h.Location == w.ID
			h.Tools = slices.DeleteFunc(h.Tools, func(tool string) bool { return !slices.Contains(publicTools, tool) })
			ok = ok && len(h.Tools) > 0
			c.mu.Lock()
			defer c.mu.Unlock()
			w.Healthy = ok
			if ok {
				now := time.Now().UTC()
				w.Heartbeat = &now
				w.Tools = h.Tools
			}
		})
	}
	wg.Wait()
}

type selection struct {
	job
	Locations []string `json:"locations"`
}
type result struct {
	Location string    `json:"location"`
	Started  time.Time `json:"started_at"`
	State    string    `json:"state"`
	*outcome
}

func (c *coordinator) check(ctx context.Context, w *worker, j job) result {
	defer c.limits.release()
	r := result{Location: w.ID, Started: time.Now().UTC(), State: "unavailable"}
	var reply struct {
		Location string
		Started  time.Time `json:"started_at"`
		job
		OK      *bool
		Total   *int64 `json:"total_ms"`
		Error   string
		Details map[string]any
	}
	if !c.call(ctx, w, &j, &reply) || reply.Location != w.ID || reply.job != j || reply.Started.IsZero() || reply.Total == nil || *reply.Total < 0 || reply.OK == nil || *reply.OK != (reply.Error == "") || reply.Error == "resolver_unreachable" {
		return r
	}
	r.Started = reply.Started
	for key := range reply.Details {
		switch key {
		case "status", "bytes", "dns_ms", "tcp_ms", "tls_ms", "ttfb_ms",
			"endpoint_ip", "handshake_ms", "tls_version", "subject", "subject_dn", "issuer", "issuer_dn", "san", "san_ips", "sha256", "not_before", "not_after", "days_left", "expires_in_secs", "chain_len", "self_signed", "chain_ok", "hostname_ok", "expired", "trusted", "verify_error",
			"addresses", "resolver", "resolver_kind", "resolver_address", "record", "rcode", "authoritative", "recursion_available", "answers", "elapsed_ms":
		default:
			delete(reply.Details, key)
		}
	}
	r.outcome = &outcome{OK: *reply.OK, Total: *reply.Total, Error: reply.Error, Details: reply.Details}
	r.State = "ok"
	if !*reply.OK {
		r.State = "error"
		if reply.Error == "timeout" {
			r.State = "timeout"
		}
	}
	return r
}

func (c *coordinator) execute(ctx context.Context, client string, data []byte) (int, any) {
	var q selection
	if !strict(data, &q) || !slices.Contains(publicTools, q.Tool) || q.problem() != "" || len(q.Locations) == 0 || len(q.Locations) > c.Max {
		return 400, "invalid_request"
	}
	var selected []*worker
	c.mu.Lock()
	if slices.Equal(q.Locations, []string{"all"}) {
		for i := range c.Workers {
			w := &c.Workers[i]
			if w.Healthy && slices.Contains(w.Tools, q.Tool) {
				selected = append(selected, w)
			}
			if len(selected) == c.Max {
				break
			}
		}
	} else {
		for _, id := range q.Locations {
			for i := range c.Workers {
				w := &c.Workers[i]
				if w.ID == id && !slices.Contains(selected, w) && (!w.Healthy || slices.Contains(w.Tools, q.Tool)) {
					selected = append(selected, w)
				}
			}
		}
		if len(selected) != len(q.Locations) {
			c.mu.Unlock()
			return 400, "invalid_request"
		}
	}
	c.mu.Unlock()
	if len(selected) == 0 {
		return 503, "no_healthy_locations"
	}
	if !c.limits.reserve(q.Site, client, len(selected), 16) {
		return 429, "busy"
	}
	ctx, cancel := context.WithTimeout(ctx, c.deadline)
	defer cancel()
	results := make([]result, len(selected))
	var wg sync.WaitGroup
	for i, w := range selected {
		wg.Go(func() { results[i] = c.check(ctx, w, q.job) })
	}
	wg.Wait()
	return 200, map[string]any{"site": q.Site, "tool": q.Tool, "results": results}
}

func (c *coordinator) discover() any {
	c.mu.Lock()
	defer c.mu.Unlock()
	locations := make([]location, len(c.Workers))
	for i := range c.Workers {
		locations[i] = c.Workers[i].location
	}
	return map[string]any{"locations": locations, "max_locations": c.Max}
}

func (c *coordinator) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	client, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		client = "unknown"
	}
	if c.TrustProxy {
		ip := net.ParseIP(r.Header.Get("X-Real-IP"))
		if ip == nil || !net.ParseIP(client).IsLoopback() {
			w.WriteHeader(400)
			return
		}
		client = ip.String()
	}
	status, body := 404, any("unknown_route")
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/locations":
		status, body = 200, c.discover()
	case "POST /v1/check", "POST /mcp":
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		if err != nil {
			status, body = 400, "invalid_request"
		} else if r.URL.Path == "/mcp" {
			status, body = c.mcp(r.Context(), client, data)
		} else {
			status, body = c.execute(r.Context(), client, data)
		}
	}
	if status >= 400 {
		body = map[string]any{"code": body}
	}
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}
