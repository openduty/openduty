package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/probe"
	"golang.org/x/net/dns/dnsmessage"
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
		if j.problem() == "" {
			t.Errorf("accepted %q", site)
		}
	}
	for _, tool := range []string{"http", "dns", "tls", "tcp", "icmp", "host", "journey", ""} {
		j := job{Site: "www.example.com", Tool: tool}
		if (j.problem() == "") != (tool == "http" || tool == "dns" || tool == "tls" || tool == "tcp" || tool == "icmp") {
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

// Typed DNS and the TLS details are additive: nothing changes for a request that does not ask for them, a probe says
// what it supports, and every refusal carries a stable code.
func TestTypedDNSRequestsAreValidatedAndDefaultsPreserved(t *testing.T) {
	var got job
	s := &server{token: "t", location: "fra-1", run: func(_ context.Context, j job) outcome { got = j; return outcome{OK: true} }}
	post := func(body string) (int, map[string]any) {
		w := request(s, "POST", "/v1/check", "t", body)
		var data map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &data)
		return w.Code, data
	}
	// The original request is untouched: no record, no resolver, no typed mode.
	if code, _ := post(`{"site":"example.com","tool":"dns"}`); code != 200 || got.Record != "" || got.Resolver != "" || got.typedDNS() {
		t.Fatalf("%d %+v", code, got)
	}
	// One of the two is enough; the other takes its default.
	for body, want := range map[string][2]string{
		`{"site":"example.com","tool":"dns","record":"mx"}`:                          {"MX", "cloudflare"},
		`{"site":"example.com","tool":"dns","resolver":"Google"}`:                    {"A", "google"},
		`{"site":"example.com","tool":"dns","record":"caa","resolver":"cloudflare"}`: {"CAA", "cloudflare"},
	} {
		if code, data := post(body); code != 200 || got.Record != want[0] || got.Resolver != want[1] || !got.typedDNS() || data["record"] != want[0] || data["resolver"] != want[1] {
			t.Errorf("%s: %d %+v %v", body, code, got, data)
		}
	}
	for _, body := range []string{
		`{"site":"example.com","tool":"dns","record":"SOA"}`,
		`{"site":"example.com","tool":"dns","record":"ANY"}`,
		`{"site":"example.com","tool":"dns","resolver":"8.8.8.8"}`,
		`{"site":"example.com","tool":"dns","resolver":"ns1.example.com"}`,
		`{"site":"example.com","tool":"dns","resolver":"127.0.0.1:53"}`,
		`{"site":"example.com","tool":"http","record":"A"}`,
		`{"site":"example.com","tool":"tls","resolver":"google"}`,
		`{"site":"example.com","tool":"dns","record":["A"]}`,
		`{"site":"127.0.0.1","tool":"dns","record":"A"}`,
		`{"site":"localhost","tool":"dns","record":"A"}`,
		`{"site":"bad name.example.com","tool":"dns","record":"A"}`,
	} {
		code, data := post(body)
		if code != 400 || data["code"] != "invalid_request" || data["error"] == "" {
			t.Errorf("%s: %d %v", body, code, data)
		}
	}
	// Codes on the other refusals.
	for _, tc := range []struct {
		method, token, code string
		status              int
	}{{"POST", "bad", "unauthorized", 401}, {"GET", "t", "method_not_allowed", 405}} {
		w := request(s, tc.method, "/v1/check", tc.token, `{"site":"example.com","tool":"dns"}`)
		var data map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &data)
		if w.Code != tc.status || data["code"] != tc.code {
			t.Errorf("%d %v", w.Code, data)
		}
	}
}

func TestHealthListsWhatThisVersionSupports(t *testing.T) {
	s := &server{token: "t", location: "fra-1"}
	var data struct {
		Features struct {
			TLSDetails   bool     `json:"tls_details"`
			DNSRecords   []string `json:"dns_records"`
			DNSResolvers []string `json:"dns_resolvers"`
		} `json:"features"`
	}
	if err := json.Unmarshal(request(s, "GET", "/healthz", "t", "").Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	f := data.Features
	if !f.TLSDetails || strings.Join(f.DNSRecords, ",") != "A,AAAA,CNAME,TXT,MX,NS,CAA" || strings.Join(f.DNSResolvers, ",") != "cloudflare,google" {
		t.Fatalf("%+v", f)
	}
}

// fakeResolver answers every question with the given rcode and answer, from the loopback.
func fakeResolver(t *testing.T, rcode dnsmessage.RCode, answer bool) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var q dnsmessage.Message
			if q.Unpack(buf[:n]) != nil {
				continue
			}
			m := dnsmessage.Message{Header: dnsmessage.Header{ID: q.Header.ID, Response: true, RecursionAvailable: true, RCode: rcode}, Questions: q.Questions}
			if answer {
				m.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Questions[0].Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 42}, Body: &dnsmessage.AResource{A: [4]byte{192, 0, 2, 9}}}}
			}
			b, _ := m.Pack()
			_, _ = pc.WriteTo(b, from)
		}
	}()
	return pc.LocalAddr().String()
}

func TestTypedDNSOutcomesAreDistinguished(t *testing.T) {
	old, oldDialer := probe.DNSResolvers["cloudflare"], dnsDialer
	t.Cleanup(func() { probe.DNSResolvers["cloudflare"] = old; dnsDialer = oldDialer })
	dnsDialer = func() *net.Dialer { return &net.Dialer{} }
	j := job{Site: "example.com", Tool: "dns", Record: "A", Resolver: "cloudflare"}
	for name, tc := range map[string]struct {
		rcode  dnsmessage.RCode
		answer bool
		ok     bool
		code   string
	}{
		"answer":    {dnsmessage.RCodeSuccess, true, true, ""},
		"no answer": {dnsmessage.RCodeSuccess, false, false, "no_answer"},
		"nxdomain":  {dnsmessage.RCodeNameError, false, false, "nxdomain"},
		"servfail":  {dnsmessage.RCodeServerFailure, false, false, "resolver_servfail"},
		"refused":   {dnsmessage.RCodeRefused, false, false, "resolver_refused"},
	} {
		probe.DNSResolvers["cloudflare"] = probe.DNSResolver{Name: "cloudflare", Kind: "recursive", Addrs: []string{fakeResolver(t, tc.rcode, tc.answer)}}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		out := measure(ctx, j)
		cancel()
		if out.OK != tc.ok || out.Error != tc.code || out.Details["resolver"] != "cloudflare" || out.Details["resolver_kind"] != "recursive" || out.Details["record"] != "A" {
			t.Errorf("%s: %+v", name, out)
		}
		if tc.answer {
			a := out.Details["answers"].([]probe.DNSAnswer)
			if len(a) != 1 || a[0].Data != "192.0.2.9" || a[0].TTL != 42 || out.Details["rcode"] != "NOERROR" {
				t.Errorf("%s: %+v", name, out.Details)
			}
		}
	}
	// A resolver that cannot be reached is the probe's trouble, not an answer about the site.
	probe.DNSResolvers["cloudflare"] = probe.DNSResolver{Name: "cloudflare", Kind: "recursive", Addrs: []string{"127.0.0.1:1"}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if out := measure(ctx, j); out.OK || out.Error != "resolver_unreachable" || out.Details["rcode"] != nil {
		t.Errorf("%+v", out)
	}
	// With the real dialer a loopback resolver is refused as well.
	dnsDialer = oldDialer
	if out := measure(ctx, j); out.OK || out.Error != "resolver_unreachable" {
		t.Errorf("%+v", out)
	}
}

type ownerDNS struct{ txt, ip string }

func (d *ownerDNS) LookupTXT(_ context.Context, name string) ([]string, error) {
	if name != "_openduty-probe.example.com." {
		return nil, nil
	}
	return []string{d.txt}, nil
}
func (d *ownerDNS) LookupHost(_ context.Context, name string) ([]string, error) {
	if name != "example.com." {
		return nil, nil
	}
	return []string{d.ip}, nil
}

func TestVerifiedLatency(t *testing.T) {
	const tcp = `{"site":"Example.com","tool":"tcp"}`
	const ping = `{"site":"example.com","tool":"icmp"}`
	key := strings.Repeat("a", 64)
	d := &ownerDNS{ip: "1.1.1.1"}
	calls := 0
	s := &server{token: "test", location: "fra", resolver: d, destinations: map[string]string{"example.com": d.ip}, run: func(ctx context.Context, j job) outcome {
		return measureWith(ctx, j, func(_ context.Context, spec probe.Spec) probe.Result {
			calls++
			if !spec.Public || spec.Kind != j.Tool {
				t.Fatal(spec)
			}
			if spec.Kind == "tcp" && spec.Target == "1.1.1.1:443" {
				return probe.Result{OK: true, LatencyMS: 12}
			}
			if spec.Kind == "icmp" && spec.Target == "1.1.1.1" && spec.Config["count"] == 1 {
				return probe.Result{OK: true, Detail: map[string]any{"avg_rtt_ms": 9}}
			}
			t.Fatal(spec)
			return probe.Result{}
		})
	}}
	post := func(body, owner string, status int, field string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/check", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer test")
		r.Header.Set("X-OpenDuty-Owner", owner)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		b := w.Body.String()
		if w.Code != status || !strings.Contains(b, field) || strings.Contains(b, key) || strings.Contains(b, "1.1.1.1") {
			t.Fatalf("%d %s", w.Code, b)
		}
	}
	if request(s, "POST", "/v1/check", "", tcp).Code != 401 {
		t.Fatal("missing authentication")
	}
	post(tcp, "", 403, "verification_required")
	post(`{"site":"example.com","tool":"tcp","port":22}`, key, 400, "invalid_request")
	post(`{"site":"sub.example.com","tool":"tcp"}`, key, 403, "verification_required")
	post(ping, key, 403, "verification_required")
	d.txt = fmt.Sprintf("openduty-probe=%x", sha256.Sum256([]byte("example.com 1.1.1.1 "+key)))
	post(tcp, strings.Repeat("b", 64), 403, "verification_required")
	d.ip = "127.0.0.1"
	post(tcp, key, 403, "verification_required")
	if calls != 0 {
		t.Fatal("unverified dispatch")
	}
	d.ip = "1.1.1.1"
	post(ping, key, 200, `"avg_rtt_ms":9`)
	for range 6 {
		post(tcp, key, 200, `"tcp_ms":12`)
	}
	post(ping, key, 429, "busy")
	if calls != 7 {
		t.Fatal(calls)
	}
}

func TestLatencyFailures(t *testing.T) {
	for _, tool := range []string{"tcp", "icmp"} {
		j := job{Tool: tool, destination: "::ffff:127.0.0.1"}
		if measure(context.Background(), j).Error != "verification_required" {
			t.Fatal(tool)
		}
		j.destination = "1.1.1.1"
		result := probe.Result{Error: "local details"}
		run := func() string {
			return measureWith(context.Background(), j, func(context.Context, probe.Spec) probe.Result { return result }).Error
		}
		if tool == "tcp" {
			if run() != "check_failed" {
				t.Fatal(tool)
			}
		} else {
			if run() != "probe_unavailable" {
				t.Fatal(tool)
			}
			result.Detail = map[string]any{"received": 0}
			if run() != "no_reply" {
				t.Fatal(tool)
			}
		}
	}
}
