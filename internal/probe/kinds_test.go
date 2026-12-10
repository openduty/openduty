package probe

import (
	"bufio"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// serve runs handler for every connection on a loopback listener.
func serve(t *testing.T, handler func(net.Conn)) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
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
			go func() { defer c.Close(); handler(c) }()
		}
	}()
	return l.Addr().String()
}

func TestEvalPing(t *testing.T) {
	ms := func(n ...int) []time.Duration {
		var out []time.Duration
		for _, x := range n {
			out = append(out, time.Duration(x)*time.Millisecond)
		}
		return out
	}
	cases := []struct {
		name         string
		p            pingStats
		loss, rtt    int
		wantOK       bool
		wantContains string
	}{
		{"all replied", pingStats{3, ms(10, 20, 30)}, 50, 0, true, ""},
		{"one lost of three is under 50%", pingStats{3, ms(10, 20)}, 50, 0, true, ""},
		{"two lost of three is over 50%", pingStats{3, ms(10)}, 50, 0, false, "66% packet loss"},
		{"loss exactly at the limit passes", pingStats{4, ms(10, 10)}, 50, 0, true, ""},
		{"nothing back always fails, even at a 100% limit", pingStats{3, nil}, 100, 0, false, "no reply"},
		{"zero tolerance", pingStats{3, ms(5, 5)}, 0, 0, false, "33% packet loss"},
		{"slow average", pingStats{2, ms(300, 500)}, 50, 100, false, "400ms"},
		{"rtt limit unset", pingStats{2, ms(300, 500)}, 50, 0, true, ""},
		{"rtt at the limit passes", pingStats{2, ms(100, 100)}, 50, 100, true, ""},
	}
	for _, c := range cases {
		ok, msg, _ := evalPing(c.p, c.loss, c.rtt)
		if ok != c.wantOK || (c.wantContains != "" && !strings.Contains(msg, c.wantContains)) {
			t.Errorf("%s: ok=%v msg=%q", c.name, ok, msg)
		}
	}
}

func TestICMPLoopbackOrClearRefusal(t *testing.T) {
	r := run("icmp", "127.0.0.1", 5*time.Second, map[string]any{"count": 2.0})
	if !r.OK && !strings.Contains(r.Error, "unprivileged ICMP") {
		t.Fatalf("ping to loopback must succeed, or fail with the explanation for hosts that forbid unprivileged ICMP: %+v", r)
	}
	if !r.OK {
		t.Skip("this host forbids unprivileged ICMP: " + r.Error)
	}
	if r.Detail["received"].(int) < 1 || r.Detail["sent"].(int) != 2 {
		t.Fatalf("%+v", r.Detail)
	}
	if r := run("icmp", "no-such-host.invalid", 3*time.Second, nil); r.OK || !strings.Contains(r.Error, "resolve") {
		t.Fatalf("%+v", r)
	}
}

func smtpServer(t *testing.T, greeting string, ehloCode int, starttls bool) string {
	cert, _ := selfSigned(t, time.Now().Add(time.Hour), "127.0.0.1")
	return serve(t, func(c net.Conn) {
		r := bufio.NewReader(c)
		fmt.Fprintf(c, "%s\r\n", greeting)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			switch strings.ToUpper(strings.TrimSpace(line)) {
			case "EHLO LOCALHOST":
				if ehloCode == 250 {
					fmt.Fprint(c, "250-mail.test\r\n250-SIZE 100\r\n250 8BITMIME\r\n")
				} else {
					fmt.Fprintf(c, "%d nope\r\n", ehloCode)
				}
			case "STARTTLS":
				if !starttls {
					fmt.Fprint(c, "502 not offered\r\n")
					continue
				}
				fmt.Fprint(c, "220 go ahead\r\n")
				tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
				if tc.Handshake() != nil {
					return
				}
				c, r = tc, bufio.NewReader(tc)
			case "QUIT":
				fmt.Fprint(c, "221 bye\r\n")
				return
			}
		}
	})
}

func TestSMTP(t *testing.T) {
	d := 4 * time.Second
	if r := run("smtp", smtpServer(t, "220 mail.test ESMTP", 250, false), d, nil); !r.OK || !strings.Contains(r.Detail["banner"].(string), "ESMTP") {
		t.Fatalf("healthy server: %+v", r)
	}
	if r := run("smtp", smtpServer(t, "554 no service", 250, false), d, nil); r.OK || !strings.Contains(r.Error, "greeting") || !strings.Contains(r.Error, "554") {
		t.Fatalf("bad greeting: %+v", r)
	}
	if r := run("smtp", smtpServer(t, "220 hi", 421, false), d, nil); r.OK || !strings.Contains(r.Error, "EHLO") {
		t.Fatalf("EHLO refused: %+v", r)
	}
	if r := run("smtp", serve(t, func(c net.Conn) { fmt.Fprint(c, "HTTP/1.1 400 Bad Request\r\n") }), d, nil); r.OK || !strings.Contains(r.Error, "not an SMTP") {
		t.Fatalf("not smtp: %+v", r)
	}
	if r := run("smtp", smtpServer(t, "220 hi", 250, true), d, map[string]any{"starttls": true, "insecure_skip_verify": true}); !r.OK || r.Detail["starttls"] != true {
		t.Fatalf("starttls: %+v", r)
	}
	if r := run("smtp", smtpServer(t, "220 hi", 250, false), d, map[string]any{"starttls": true}); r.OK || !strings.Contains(r.Error, "STARTTLS") {
		t.Fatalf("starttls required but not offered must fail: %+v", r)
	}
	if r := run("smtp", "127.0.0.1:1", 2*time.Second, nil); r.OK {
		t.Fatalf("closed port: %+v", r)
	}
}

func pgServer(t *testing.T, reply []byte) string {
	return serve(t, func(c net.Conn) {
		req := make([]byte, 8)
		if _, err := c.Read(req); err != nil || binary.BigEndian.Uint32(req[4:]) != 80877103 {
			return // only answer a genuine SSLRequest
		}
		c.Write(reply)
	})
}

func TestPostgres(t *testing.T) {
	d := 3 * time.Second
	if r := run("postgres", pgServer(t, []byte("S")), d, nil); !r.OK || r.Detail["tls"] != true {
		t.Fatalf("TLS offered: %+v", r)
	}
	if r := run("postgres", pgServer(t, []byte("N")), d, nil); !r.OK || r.Detail["tls"] != false {
		t.Fatalf("TLS not offered is still up: %+v", r)
	}
	if r := run("postgres", pgServer(t, []byte("N")), d, map[string]any{"require_tls": true}); r.OK || !strings.Contains(r.Error, "TLS") {
		t.Fatalf("require_tls: %+v", r)
	}
	msg := "the database system is starting up"
	body := append([]byte("SFATAL\x00M"+msg+"\x00"), 0)
	errPkt := append([]byte{'E', 0, 0, 0, byte(len(body) + 4)}, body...)
	if r := run("postgres", pgServer(t, errPkt), d, nil); r.OK || !strings.Contains(r.Error, msg) {
		t.Fatalf("server error must surface its message: %+v", r)
	}
	if r := run("postgres", pgServer(t, []byte("HTTP/1.1 400")), d, nil); r.OK || !strings.Contains(r.Error, "not a PostgreSQL") {
		t.Fatalf("%+v", r)
	}
	if r := run("postgres", serve(t, func(c net.Conn) { c.Read(make([]byte, 8)) }), 800*time.Millisecond, nil); r.OK {
		t.Fatalf("a server that never answers must fail: %+v", r)
	}
}

func TestRedis(t *testing.T) {
	d := 3 * time.Second
	redis := func(reply string) string {
		return serve(t, func(c net.Conn) {
			buf := make([]byte, 64)
			n, _ := c.Read(buf)
			if strings.Contains(string(buf[:n]), "PING") {
				fmt.Fprint(c, reply)
			}
		})
	}
	if r := run("redis", redis("+PONG\r\n"), d, nil); !r.OK {
		t.Fatalf("%+v", r)
	}
	if r := run("redis", redis("-NOAUTH Authentication required.\r\n"), d, nil); !r.OK || r.Detail["auth_required"] != true {
		t.Fatalf("a password-protected redis is up: %+v", r)
	}
	if r := run("redis", redis("-LOADING Redis is loading the dataset in memory\r\n"), d, nil); r.OK || !strings.Contains(r.Error, "LOADING") {
		t.Fatalf("%+v", r)
	}
	if r := run("redis", redis("-DENIED Redis is running in protected mode\r\n"), d, nil); r.OK {
		t.Fatalf("%+v", r)
	}
	if r := run("redis", redis("HTTP/1.1 400 Bad Request\r\n"), d, nil); r.OK || !strings.Contains(r.Error, "not a Redis") {
		t.Fatalf("%+v", r)
	}
}

func TestGRPCHealth(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hs := health.NewServer()
	hs.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	hs.SetServingStatus("billing", healthpb.HealthCheckResponse_NOT_SERVING)
	srv := grpc.NewServer()
	healthpb.RegisterHealthServer(srv, hs)
	go srv.Serve(l)
	t.Cleanup(srv.Stop)
	addr := l.Addr().String()
	d := 4 * time.Second

	if r := run("grpc", addr, d, nil); !r.OK || r.Detail["status"] != "SERVING" {
		t.Fatalf("overall: %+v", r)
	}
	if r := run("grpc", addr, d, map[string]any{"service": "billing"}); r.OK || !strings.Contains(r.Error, "NOT_SERVING") {
		t.Fatalf("a named service that is not serving must fail: %+v", r)
	}
	if r := run("grpc", addr, d, map[string]any{"service": "ghost"}); r.OK || !strings.Contains(r.Error, "does not know") {
		t.Fatalf("unknown service: %+v", r)
	}
	if r := run("grpc", "127.0.0.1:1", 2*time.Second, nil); r.OK {
		t.Fatalf("nothing listening: %+v", r)
	}
	// A plaintext server probed over TLS must fail rather than hang.
	if r := run("grpc", addr, 2*time.Second, map[string]any{"tls": true, "insecure_skip_verify": true}); r.OK {
		t.Fatalf("TLS against a plaintext server: %+v", r)
	}
}

func TestDomainExpiry(t *testing.T) {
	rdap := func(status int, event, date string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/example.com") {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"events":[{"eventAction":"registration","eventDate":"2001-01-01T00:00:00Z"},{"eventAction":%q,"eventDate":%q}]}`, event, date)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	in := func(days int) string {
		return time.Now().Add(time.Duration(days) * 24 * time.Hour).UTC().Format(time.RFC3339)
	}
	d := 4 * time.Second
	cfg := func(base string, extra ...any) map[string]any {
		m := map[string]any{"rdap_base": base}
		for i := 0; i+1 < len(extra); i += 2 {
			m[extra[i].(string)] = extra[i+1]
		}
		return m
	}
	if r := run("domain", "example.com", d, cfg(rdap(200, "expiration", in(200)))); !r.OK || r.Detail["days_left"].(int) < 198 {
		t.Fatalf("far from expiry: %+v", r)
	}
	if r := run("domain", "example.com", d, cfg(rdap(200, "expiration", in(10)))); r.OK || !strings.Contains(r.Error, "expires in") {
		t.Fatalf("inside the default 30-day window: %+v", r)
	}
	if r := run("domain", "example.com", d, cfg(rdap(200, "expiration", in(10)), "warn_days", 5.0)); !r.OK {
		t.Fatalf("custom warn_days: %+v", r)
	}
	if r := run("domain", "example.com", d, cfg(rdap(200, "expiration", in(-3)))); r.OK || !strings.Contains(r.Error, "expired on") {
		t.Fatalf("already expired: %+v", r)
	}
	if r := run("domain", "example.com", d, cfg(rdap(200, "last changed", in(200)))); r.OK || !strings.Contains(r.Error, "did not publish") {
		t.Fatalf("no expiration event must not pass silently: %+v", r)
	}
	if r := run("domain", "nothere.example", d, cfg(rdap(200, "expiration", in(200)))); r.OK || !strings.Contains(r.Error, "no record") {
		t.Fatalf("unknown domain: %+v", r)
	}
	if r := run("domain", "example.com", d, cfg(rdap(200, "expiration", "tomorrow-ish"))); r.OK || !strings.Contains(r.Error, "not readable") {
		t.Fatalf("garbled date: %+v", r)
	}
	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) }))
	defer limited.Close()
	if r := run("domain", "example.com", d, cfg(limited.URL)); r.OK || !strings.Contains(r.Error, "rate limiting") {
		t.Fatalf("%+v", r)
	}
}
