package probe

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func run(kind, target string, timeout time.Duration, cfg map[string]any) Result {
	return Run(context.Background(), Spec{Kind: kind, Target: target, Timeout: timeout, Config: cfg})
}

func TestHTTPStatusKeywordJSONPathHeadersAndBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.Write([]byte(`{"status":"green","items":[{"n":"a"},{"n":"b"}]}`))
		case "/echo":
			fmt.Fprintf(w, "%s %s %s", r.Method, r.Header.Get("X-Token"), func() string { b := make([]byte, 20); n, _ := r.Body.Read(b); return string(b[:n]) }())
		case "/boom":
			w.WriteHeader(503)
		case "/redir":
			http.Redirect(w, r, "/ok", 302)
		case "/big":
			w.Write([]byte(strings.Repeat("x", 3<<20)))
		}
	}))
	defer srv.Close()
	d := 3 * time.Second
	if r := run("http", srv.URL+"/ok", d, nil); !r.OK || r.Detail["status"] != 200 || r.Detail["ttfb_ms"] == nil {
		t.Fatalf("%+v", r)
	}
	if r := run("http", srv.URL+"/boom", d, nil); r.OK || !strings.Contains(r.Error, "503") {
		t.Fatalf("5xx should fail: %+v", r)
	}
	if r := run("http", srv.URL+"/boom", d, map[string]any{"expect_status": []any{503.0}}); !r.OK {
		t.Fatalf("expected status list: %+v", r)
	}
	if r := run("http", srv.URL+"/ok", d, map[string]any{"keyword": "green"}); !r.OK {
		t.Fatalf("%+v", r)
	}
	if r := run("http", srv.URL+"/ok", d, map[string]any{"keyword": "red"}); r.OK || !strings.Contains(r.Error, "keyword") {
		t.Fatalf("%+v", r)
	}
	if r := run("http", srv.URL+"/ok", d, map[string]any{"keyword_absent": "green"}); r.OK {
		t.Fatalf("%+v", r)
	}
	if r := run("http", srv.URL+"/ok", d, map[string]any{"json_path": "$.items[1].n", "json_equals": "b"}); !r.OK {
		t.Fatalf("%+v", r)
	}
	if r := run("http", srv.URL+"/ok", d, map[string]any{"json_path": "$.items[1].n", "json_equals": "z"}); r.OK {
		t.Fatalf("%+v", r)
	}
	if r := run("http", srv.URL+"/ok", d, map[string]any{"json_path": "$.missing"}); r.OK || !strings.Contains(r.Error, "not found") {
		t.Fatalf("%+v", r)
	}
	if r := run("http", srv.URL+"/echo", d, map[string]any{"method": "POST", "headers": map[string]any{"X-Token": "t1"}, "body": "hello", "keyword": "POST t1 hello"}); !r.OK {
		t.Fatalf("%+v", r)
	}
	if r := run("http", srv.URL+"/redir", d, map[string]any{"follow_redirects": false, "expect_status": []any{302.0}}); !r.OK {
		t.Fatalf("%+v", r)
	}
	// The body limit holds even against a huge response.
	if r := run("http", srv.URL+"/big", d, nil); !r.OK || r.Detail["bytes"].(int) != MaxBody {
		t.Fatalf("body not limited: %+v", r.Detail)
	}
}

func TestHTTPHardTimeoutBelowSlowServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(2 * time.Second) }))
	defer srv.Close()
	start := time.Now()
	r := run("http", srv.URL, 300*time.Millisecond, nil)
	if r.OK || time.Since(start) > 1500*time.Millisecond {
		t.Fatalf("not cut off: %v %+v", time.Since(start), r)
	}
}

func TestTCP(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	if r := run("tcp", addr, time.Second, nil); !r.OK {
		t.Fatalf("%+v", r)
	}
	l.Close()
	if r := run("tcp", addr, time.Second, nil); r.OK || r.Error == "" {
		t.Fatalf("closed port reported up: %+v", r)
	}
	if r := run("ftp", "x", time.Second, nil); r.OK || !strings.Contains(r.Error, "unknown check kind") {
		t.Fatalf("%+v", r)
	}
}

func selfSigned(t *testing.T, notAfter time.Time, names ...string) (tls.Certificate, string) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: names[0]},
		NotBefore: time.Now().Add(-time.Hour * 24 * 400), NotAfter: notAfter, DNSNames: names, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	pemCert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pemCert
}

func tlsServer(t *testing.T, cert tls.Certificate) string {
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { c.(*tls.Conn).Handshake(); c.Close() }()
		}
	}()
	return l.Addr().String()
}

func TestTLSChainExpiryWarnSANAndSelfSigned(t *testing.T) {
	good, goodPEM := selfSigned(t, time.Now().Add(90*24*time.Hour), "svc.test")
	addr := tlsServer(t, good)
	cfg := map[string]any{"server_name": "svc.test", "ca_pem": goodPEM}
	r := run("tls", addr, 3*time.Second, cfg)
	if !r.OK || r.Detail["days_left"].(int) < 88 || r.Detail["self_signed"] != true {
		t.Fatalf("%+v", r)
	}
	// Not trusted without the CA: verification fails but facts are still reported.
	r = run("tls", addr, 3*time.Second, map[string]any{"server_name": "svc.test"})
	if r.OK || !strings.Contains(r.Error, "verification failed") || r.Detail["issuer"] == nil {
		t.Fatalf("%+v", r)
	}
	// SAN mismatch.
	r = run("tls", addr, 3*time.Second, map[string]any{"server_name": "other.test", "ca_pem": goodPEM})
	if r.OK || !strings.Contains(r.Error, "verification failed") {
		t.Fatalf("SAN mismatch passed: %+v", r)
	}
	// Expiring soon with warn_days.
	soon, soonPEM := selfSigned(t, time.Now().Add(10*24*time.Hour), "soon.test")
	r = run("tls", tlsServer(t, soon), 3*time.Second, map[string]any{"server_name": "soon.test", "ca_pem": soonPEM, "warn_days": 30})
	if r.OK || !strings.Contains(r.Error, "expires in") {
		t.Fatalf("%+v", r)
	}
	// Expired.
	old, oldPEM := selfSigned(t, time.Now().Add(-time.Hour), "old.test")
	r = run("tls", tlsServer(t, old), 3*time.Second, map[string]any{"server_name": "old.test", "ca_pem": oldPEM})
	if r.OK || !strings.Contains(strings.ToLower(r.Error), "expired") {
		t.Fatalf("%+v", r)
	}
}

// A tiny authoritative DNS server for tests: answers A queries from a map.
func dnsServer(t *testing.T, answers func(name string) []net.IP) string {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 512)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			q := append([]byte(nil), buf[:n]...)
			// parse question name
			i, labels := 12, []string{}
			for q[i] != 0 {
				l := int(q[i])
				labels = append(labels, string(q[i+1:i+1+l]))
				i += l + 1
			}
			qEnd := i + 1 + 4
			qtype := binary.BigEndian.Uint16(q[i+1:])
			var ips []net.IP
			if qtype == 1 {
				ips = answers(strings.Join(labels, "."))
			}
			resp := append([]byte(nil), q[:qEnd]...)
			resp[2], resp[3] = 0x84, 0x00 // response, authoritative, no error
			binary.BigEndian.PutUint16(resp[6:], uint16(len(ips)))
			binary.BigEndian.PutUint16(resp[8:], 0)
			binary.BigEndian.PutUint16(resp[10:], 0)
			for _, ip := range ips {
				resp = append(resp, 0xc0, 0x0c, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4)
				resp = append(resp, ip.To4()...)
			}
			pc.WriteTo(resp, addr)
		}
	}()
	return pc.LocalAddr().String()
}

func TestDNSNormalizedAnswerSetAndDriftAgainstBaseline(t *testing.T) {
	var mu sync.Mutex
	cur := []net.IP{net.ParseIP("10.0.0.2"), net.ParseIP("10.0.0.1")}
	srv := dnsServer(t, func(string) []net.IP { mu.Lock(); defer mu.Unlock(); return append([]net.IP(nil), cur...) })
	cfg := map[string]any{"resolvers": []any{srv}}
	r := run("dns", "svc.test", 3*time.Second, cfg)
	if !r.OK || r.Detail["answers"] != "10.0.0.1,10.0.0.2" {
		t.Fatalf("answers not normalized: %+v", r)
	}
	base := map[string]any{"resolvers": []any{srv}, "baseline": "10.0.0.1,10.0.0.2"}
	if r := run("dns", "svc.test", 3*time.Second, base); !r.OK {
		t.Fatalf("baseline match should pass (order must not matter): %+v", r)
	}
	mu.Lock()
	cur = []net.IP{net.ParseIP("10.0.0.1"), net.ParseIP("10.9.9.9")} // hijack / drift
	mu.Unlock()
	r = run("dns", "svc.test", 3*time.Second, base)
	if r.OK || !strings.Contains(r.Error, "answer set changed") || r.Detail["answers"] != "10.0.0.1,10.9.9.9" {
		t.Fatalf("drift not detected: %+v", r)
	}
	// Dead resolver fails cleanly inside the timeout.
	start := time.Now()
	r = run("dns", "svc.test", 500*time.Millisecond, map[string]any{"resolvers": []any{"127.0.0.1:1"}})
	if r.OK || time.Since(start) > 3*time.Second {
		t.Fatalf("%v %+v", time.Since(start), r)
	}
	if r := run("dns", "svc.test", time.Second, map[string]any{"resolvers": []any{srv}, "record": "SOA"}); r.OK || !strings.Contains(r.Error, "unsupported") {
		t.Fatalf("%+v", r)
	}
}

// ---- credentials ----

func TestHTTPCredentialsAreSentAndNeverFollowRedirectsToAnotherHost(t *testing.T) {
	var gotAuth, gotKey string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotKey = r.Header.Get("Authorization"), r.Header.Get("X-Api-Key")
		w.WriteHeader(200)
	}))
	defer other.Close()
	var firstAuth, firstUser, firstKey string
	var firstBasicOK bool
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstAuth, firstKey = r.Header.Get("Authorization"), r.Header.Get("X-Api-Key")
		firstUser, _, firstBasicOK = r.BasicAuth()
		if r.URL.Path == "/hop" {
			// 127.0.0.1 vs localhost: a different host name, same machine.
			http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1), http.StatusFound)
			return
		}
		w.WriteHeader(200)
	}))
	defer origin.Close()
	run := func(path string, cfg map[string]any) Result {
		return Run(context.Background(), Spec{Kind: "http", Target: origin.URL + path, Timeout: 3 * time.Second, Config: cfg})
	}
	if r := run("/", map[string]any{"bearer_token": "tok-1"}); !r.OK || firstAuth != "Bearer tok-1" {
		t.Fatalf("%+v auth=%q", r, firstAuth)
	}
	if r := run("/", map[string]any{"basic_auth": map[string]any{"username": "u", "password": "p"}}); !r.OK || !firstBasicOK || firstUser != "u" {
		t.Fatalf("%+v", r)
	}
	cfg := map[string]any{"bearer_token": "tok-1", "headers": map[string]any{"X-Api-Key": "k-9"}, "secret_headers": []any{"X-Api-Key"}}
	if r := run("/", cfg); !r.OK || firstKey != "k-9" {
		t.Fatalf("%+v key=%q", r, firstKey)
	}
	// Followed to another host: neither credential may arrive.
	if r := run("/hop", cfg); !r.OK {
		t.Fatalf("%+v", r)
	}
	if gotAuth != "" || gotKey != "" {
		t.Fatalf("credentials leaked across hosts: auth=%q key=%q", gotAuth, gotKey)
	}
}

func TestHTTPFailureTextNeverContainsTheCredential(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	defer srv.Close()
	for _, cfg := range []map[string]any{
		{"bearer_token": "SECRET-TOKEN-VALUE"},
		{"basic_auth": map[string]any{"username": "u", "password": "SECRET-TOKEN-VALUE"}},
		{"headers": map[string]any{"X-Api-Key": "SECRET-TOKEN-VALUE"}, "keyword": "never-there"},
	} {
		r := Run(context.Background(), Spec{Kind: "http", Target: srv.URL, Timeout: 3 * time.Second, Config: cfg})
		detail, _ := json.Marshal(r.Detail)
		if r.OK || strings.Contains(r.Error, "SECRET-TOKEN-VALUE") || strings.Contains(string(detail), "SECRET-TOKEN-VALUE") {
			t.Fatalf("%+v %s", r, detail)
		}
	}
	// A refused connection's error includes the URL: it must not include credentials either.
	r := Run(context.Background(), Spec{Kind: "http", Target: "http://127.0.0.1:1/", Timeout: time.Second, Config: map[string]any{"bearer_token": "SECRET-TOKEN-VALUE"}})
	if strings.Contains(r.Error, "SECRET-TOKEN-VALUE") {
		t.Fatalf("%s", r.Error)
	}
}

func TestHTTPAssertionsRegexNumbersHeadersAndSpeed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Region", "eu-west-1")
		if r.URL.Path == "/slow" {
			time.Sleep(250 * time.Millisecond)
		}
		w.Write([]byte(`{"queue":{"depth":42},"name":"build-7","ok":"yes"}`))
	}))
	defer srv.Close()
	d := 3 * time.Second
	cases := []struct {
		name    string
		path    string
		cfg     map[string]any
		wantOK  bool
		wantErr string
	}{
		{"regex match", "/", map[string]any{"body_regex": `build-\d+`}, true, ""},
		{"regex miss", "/", map[string]any{"body_regex": `deploy-\d+`}, false, "body_regex"},
		{"min ok", "/", map[string]any{"json_path": "$.queue.depth", "json_min": 10.0}, true, ""},
		{"min breached", "/", map[string]any{"json_path": "$.queue.depth", "json_min": 50.0}, false, "below the minimum"},
		{"max ok", "/", map[string]any{"json_path": "$.queue.depth", "json_max": 100.0}, true, ""},
		{"max breached", "/", map[string]any{"json_path": "$.queue.depth", "json_max": 40.0}, false, "above the maximum"},
		{"bound on a string", "/", map[string]any{"json_path": "$.name", "json_max": 1.0}, false, "not a number"},
		{"boundary is inclusive", "/", map[string]any{"json_path": "$.queue.depth", "json_min": 42.0, "json_max": 42.0}, true, ""},
		{"header ok, case-insensitive", "/", map[string]any{"expect_headers": map[string]any{"x-region": "EU-WEST"}}, true, ""},
		{"header wrong", "/", map[string]any{"expect_headers": map[string]any{"X-Region": "us-"}}, false, "X-Region"},
		{"header missing", "/", map[string]any{"expect_headers": map[string]any{"X-Nope": "a"}}, false, "X-Nope"},
		{"fast enough", "/", map[string]any{"max_response_ms": 5000.0}, true, ""},
		{"too slow", "/slow", map[string]any{"max_response_ms": 100.0}, false, "slower than"},
	}
	for _, c := range cases {
		r := run("http", srv.URL+c.path, d, c.cfg)
		if r.OK != c.wantOK || (c.wantErr != "" && !strings.Contains(r.Error, c.wantErr)) {
			t.Errorf("%s: ok=%v err=%q", c.name, r.OK, r.Error)
		}
	}
	// A slow response that passes every content assertion is still a failure when the limit is set,
	// but is healthy without one.
	if r := run("http", srv.URL+"/slow", d, nil); !r.OK {
		t.Fatalf("no limit should pass: %+v", r)
	}
}

func TestHTTPMinimumBodySize(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/small", func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 1000)) })
	mux.HandleFunc("/big", func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 3<<20)) })
	// Promises 2 MiB, delivers 1.5 MiB, then drops the connection: a cut-off download.
	mux.HandleFunc("/cut", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(2<<20))
		w.Write(make([]byte, 3<<19))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	d := 5 * time.Second
	min := func(n float64) map[string]any { return map[string]any{"min_body_bytes": n} }

	if r := run("http", srv.URL+"/small", d, min(1000)); !r.OK {
		t.Fatalf("exactly the minimum should pass: %+v", r)
	}
	if r := run("http", srv.URL+"/small", d, min(1001)); r.OK || !strings.Contains(r.Error, "smaller than the 1001 byte minimum") {
		t.Fatalf("one byte short passed: %+v", r)
	}
	// More than the keep-limit is still counted, and what is kept stays capped.
	if r := run("http", srv.URL+"/big", d, min(2<<20)); !r.OK || r.Detail["bytes"].(int) != 2<<20 {
		t.Fatalf("a large minimum should read exactly that much: %+v", r)
	}
	if r := run("http", srv.URL+"/big", d, min(3<<20)); !r.OK {
		t.Fatalf("whole body is the minimum: %+v", r)
	}
	if r := run("http", srv.URL+"/big", d, min(3<<20+1)); r.OK {
		t.Fatalf("one byte past the end passed: %+v", r)
	}
	// A truncated download fails when size matters, and is not hidden by the cap.
	// The check asks for "at least N bytes": 1.5 MiB did arrive, so a 1 MiB minimum is met.
	if r := run("http", srv.URL+"/cut", d, min(1<<20)); !r.OK {
		t.Fatalf("enough bytes arrived before the cut: %+v", r)
	}
	if r := run("http", srv.URL+"/cut", d, min(1<<19)); !r.OK {
		t.Fatalf("%+v", r)
	}
	if r := run("http", srv.URL+"/cut", d, min(2<<20)); r.OK || !strings.Contains(r.Error, "cut off") {
		t.Fatalf("truncated body passed when asking for the promised size: %+v", r)
	}
	// Without the option, behaviour is unchanged.
	if r := run("http", srv.URL+"/cut", d, nil); !r.OK {
		t.Fatalf("a check that never asked about size started failing: %+v", r)
	}
}

func TestHTTPMinimumTransferRate(t *testing.T) {
	mux := http.NewServeMux()
	chunk := make([]byte, 16<<10)
	mux.HandleFunc("/fast", func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 16; i++ {
			w.Write(chunk)
		}
	})
	// 256 KiB over about a second: roughly 2000 kbit/s.
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 16; i++ {
			w.Write(chunk)
			w.(http.Flusher).Flush()
			time.Sleep(70 * time.Millisecond)
		}
	})
	// Waits before the first byte, then sends everything at once: the wait is not transfer time.
	mux.HandleFunc("/lateFast", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(600 * time.Millisecond)
		for i := 0; i < 16; i++ {
			w.Write(chunk)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	cfg := func(kbps float64) map[string]any {
		return map[string]any{"min_body_bytes": float64(256 << 10), "min_kbps": kbps}
	}
	if r := run("http", srv.URL+"/fast", 10*time.Second, cfg(10000)); !r.OK {
		t.Fatalf("fast transfer failed: %+v", r)
	}
	r := run("http", srv.URL+"/slow", 10*time.Second, cfg(10000))
	if r.OK || !strings.Contains(r.Error, "kbit/s") {
		t.Fatalf("slow transfer passed: %+v", r)
	}
	// About 1900 kbit/s measured: kilobits, not kilobytes.
	if r := run("http", srv.URL+"/slow", 10*time.Second, cfg(1000)); !r.OK {
		t.Fatalf("slow transfer above a low floor failed: %+v", r)
	}
	if r := run("http", srv.URL+"/lateFast", 10*time.Second, cfg(10000)); !r.OK {
		t.Fatalf("waiting for the first byte was counted as slow transfer: %+v", r)
	}
}

func TestHTTPFirstByteLimit(t *testing.T) {
	mux := http.NewServeMux()
	// Slow to start, quick to finish.
	mux.HandleFunc("/late", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		w.Write([]byte("ok"))
	})
	// Quick to start, slow to finish.
	mux.HandleFunc("/drip", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("a"))
		w.(http.Flusher).Flush()
		time.Sleep(400 * time.Millisecond)
		w.Write([]byte("b"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	d := 5 * time.Second
	if r := run("http", srv.URL+"/late", d, map[string]any{"max_ttfb_ms": 200.0}); r.OK || !strings.Contains(r.Error, "first byte") {
		t.Fatalf("late first byte passed: %+v", r)
	}
	if r := run("http", srv.URL+"/late", d, map[string]any{"max_ttfb_ms": 2000.0}); !r.OK {
		t.Fatalf("%+v", r)
	}
	// Total time is a different limit: a quick first byte passes even if the rest is slow.
	if r := run("http", srv.URL+"/drip", d, map[string]any{"max_ttfb_ms": 200.0}); !r.OK {
		t.Fatalf("quick first byte failed: %+v", r)
	}
	if r := run("http", srv.URL+"/drip", d, map[string]any{"max_response_ms": 200.0}); r.OK {
		t.Fatalf("slow total passed")
	}
}

// txtServer answers TXT queries from a map; a name that is not in it gets "no such name".
func txtServer(t *testing.T, records map[string][]string) string {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			q := append([]byte(nil), buf[:n]...)
			i, labels := 12, []string{}
			for q[i] != 0 {
				l := int(q[i])
				labels = append(labels, string(q[i+1:i+1+l]))
				i += l + 1
			}
			qEnd := i + 1 + 4
			recs, found := records[strings.Join(labels, ".")]
			if binary.BigEndian.Uint16(q[i+1:]) != 16 {
				recs = nil
			}
			resp := append([]byte(nil), q[:qEnd]...)
			resp[2], resp[3] = 0x84, 0x00
			if !found {
				resp[3] = 0x03
			}
			binary.BigEndian.PutUint16(resp[6:], uint16(len(recs)))
			binary.BigEndian.PutUint16(resp[8:], 0)
			binary.BigEndian.PutUint16(resp[10:], 0)
			for _, r := range recs {
				resp = append(resp, 0xc0, 0x0c, 0, 16, 0, 1, 0, 0, 0, 60)
				resp = binary.BigEndian.AppendUint16(resp, uint16(len(r)+1))
				resp = append(resp, byte(len(r)))
				resp = append(resp, r...)
			}
			pc.WriteTo(resp, addr)
		}
	}()
	return pc.LocalAddr().String()
}

func TestTLSCertificatePinnedInDNS(t *testing.T) {
	cert, pemCert := selfSigned(t, time.Now().Add(90*24*time.Hour), "svc.test")
	addr := tlsServer(t, cert)
	sum := sha256.Sum256(cert.Certificate[0])
	hexSum := hex.EncodeToString(sum[:])
	colons := strings.ToUpper(strings.Join(regexp.MustCompile(`..`).FindAllString(hexSum, -1), ":"))
	other := sha256.Sum256([]byte("another certificate"))
	otherHex := hex.EncodeToString(other[:])

	check := func(records map[string][]string, name string) Result {
		cfg := map[string]any{"server_name": "svc.test", "ca_pem": pemCert, "pin_txt": name, "resolvers": []any{txtServer(t, records)}}
		return run("tls", addr, 3*time.Second, cfg)
	}
	// Every accepted way of writing the hash.
	for name, txt := range map[string]string{
		"bare hex":    hexSum,
		"prefixed":    "sha256:" + hexSum,
		"equals":      "v=pin1; sha256=" + hexSum,
		"no spaces":   "v=pin1;sha256=" + hexSum,
		"commas":      "a," + hexSum + ",b",
		"colon hex":   colons,
		"base64":      base64.StdEncoding.EncodeToString(sum[:]),
		"base64 url":  base64.RawURLEncoding.EncodeToString(sum[:]),
		"upper hex":   strings.ToUpper(hexSum),
		"among words": "hello world " + hexSum + " goodbye",
	} {
		if r := check(map[string][]string{"pin.svc.test": {txt}}, "pin.svc.test"); !r.OK {
			t.Errorf("%s: %+v", name, r)
		}
	}
	// During a rotation both the old and new hash are published; either one is fine.
	if r := check(map[string][]string{"pin.svc.test": {"sha256:" + otherHex, "sha256:" + hexSum}}, "pin.svc.test"); !r.OK {
		t.Fatalf("a second record holding the live hash: %+v", r)
	}
	// The case this exists for: the certificate rotated and the record was not updated.
	r := check(map[string][]string{"pin.svc.test": {"sha256:" + otherHex}}, "pin.svc.test")
	if r.OK || !strings.Contains(r.Error, "not the one pinned") || r.Detail["sha256"] != hexSum {
		t.Fatalf("stale pin passed: %+v", r)
	}
	// A pin that cannot be read never passes quietly.
	if r := check(map[string][]string{}, "pin.svc.test"); r.OK || !strings.Contains(r.Error, "could not read the pin record") {
		t.Fatalf("missing record passed: %+v", r)
	}
	if r := check(map[string][]string{"pin.svc.test": {"nothing useful here", hexSum[:60], strings.Repeat("z", 64)}}, "pin.svc.test"); r.OK || !strings.Contains(r.Error, "holds no certificate hash") {
		t.Fatalf("a record without a hash passed: %+v", r)
	}
	// A hash that is not 32 bytes is not a pin, even if it is a prefix of the real one.
	if r := check(map[string][]string{"pin.svc.test": {base64.StdEncoding.EncodeToString(sum[:16])}}, "pin.svc.test"); r.OK {
		t.Fatalf("half a hash passed: %+v", r)
	}
	// Without the option nothing is pinned or looked up; the live fingerprint is shown anyway.
	if r := run("tls", addr, 3*time.Second, map[string]any{"server_name": "svc.test", "ca_pem": pemCert}); !r.OK || r.Detail["sha256"] != hexSum {
		t.Fatalf("%+v", r)
	}
	// The ordinary checks still apply when the pin is right.
	if r := run("tls", addr, 3*time.Second, map[string]any{"server_name": "svc.test", "pin_txt": "pin.svc.test", "resolvers": []any{txtServer(t, map[string][]string{"pin.svc.test": {hexSum}})}}); r.OK || !strings.Contains(r.Error, "verification failed") {
		t.Fatalf("an untrusted certificate passed because its pin matched: %+v", r)
	}
}
