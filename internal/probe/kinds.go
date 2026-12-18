package probe

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"github.com/openduty/openduty/internal/publicnet"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

// None of these probes needs a Linux capability, a credential, or a database
// driver. ICMP uses the kernel's unprivileged datagram sockets; Postgres is
// checked at the protocol level (SSL negotiation), so the agent never holds a
// database login.

// dialConn connects, optionally wrapping the connection in TLS, and applies the
// context deadline to every later read and write.
func dialConn(ctx context.Context, s Spec, useTLS bool) (net.Conn, error) {
	host, _, err := net.SplitHostPort(s.Target)
	if err != nil {
		return nil, fmt.Errorf("target must be host:port")
	}
	var conn net.Conn
	if useTLS {
		d := tls.Dialer{NetDialer: dialerFor(s), Config: &tls.Config{ServerName: cfgString(s.Config, "server_name", host), InsecureSkipVerify: cfgBool(s.Config, "insecure_skip_verify")}}
		conn, err = d.DialContext(ctx, "tcp", s.Target)
	} else {
		conn, err = dialerFor(s).DialContext(ctx, "tcp", s.Target)
	}
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	return conn, nil
}

// ---- ICMP -------------------------------------------------------------

// pingStats is the outcome of one round of echo requests.
type pingStats struct {
	sent int
	rtts []time.Duration
}

// evalPing turns raw ping results into a verdict. No reply at all is always a
// failure, whatever the loss limit says.
func evalPing(p pingStats, maxLossPct, maxRTTMS int) (ok bool, msg string, detail map[string]any) {
	recv := len(p.rtts)
	loss := 100
	if p.sent > 0 {
		loss = (p.sent - recv) * 100 / p.sent
	}
	detail = map[string]any{"sent": p.sent, "received": recv, "loss_percent": loss}
	if recv == 0 {
		return false, "no reply to any echo request", detail
	}
	var sum time.Duration
	for _, r := range p.rtts {
		sum += r
	}
	avg := int((sum / time.Duration(recv)) / time.Millisecond)
	detail["avg_rtt_ms"] = avg
	if loss > maxLossPct {
		return false, fmt.Sprintf("%d%% packet loss, above the %d%% limit", loss, maxLossPct), detail
	}
	if maxRTTMS > 0 && avg > maxRTTMS {
		return false, fmt.Sprintf("average round trip %dms, slower than the %dms limit", avg, maxRTTMS), detail
	}
	return true, "", detail
}

// runICMP: config count (default 3), max_loss_percent (default 50), max_rtt_ms.
func runICMP(ctx context.Context, s Spec) Result {
	count := cfgInt(s.Config, "count", 3)
	if count < 1 || count > 10 {
		count = 3
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, s.Target)
	if err != nil || len(ips) == 0 {
		return Result{Error: "cannot resolve " + s.Target}
	}
	if s.Public { // only ever echo a public address
		var ok []net.IPAddr
		for _, a := range ips {
			if publicnet.IsPublic(a.IP) {
				ok = append(ok, a)
			}
		}
		if len(ok) == 0 {
			return Result{Error: ErrNotPublic.Error()}
		}
		ips = ok
	}
	dst := ips[0].IP
	for _, a := range ips { // prefer IPv4: it is the one most networks answer
		if a.IP.To4() != nil {
			dst = a.IP
			break
		}
	}
	network, proto, reqType, replyType := "udp4", 1, icmp.Type(ipv4.ICMPTypeEcho), icmp.Type(ipv4.ICMPTypeEchoReply)
	listen := "0.0.0.0"
	if dst.To4() == nil {
		network, proto, reqType, replyType = "udp6", 58, ipv6.ICMPTypeEchoRequest, ipv6.ICMPTypeEchoReply
		listen = "::"
	}
	pc, err := icmp.ListenPacket(network, listen)
	if err != nil {
		return Result{Error: "this host does not allow unprivileged ICMP (on Linux, set net.ipv4.ping_group_range to include the agent's group; the agent never uses raw sockets): " + oneLine(err.Error())}
	}
	defer pc.Close()

	stats := pingStats{sent: count}
	buf := make([]byte, 1500)
	for seq := 1; seq <= count; seq++ {
		if ctx.Err() != nil {
			break
		}
		wb, err := (&icmp.Message{Type: reqType, Code: 0, Body: &icmp.Echo{ID: 0, Seq: seq, Data: []byte("openduty-agent")}}).Marshal(nil)
		if err != nil {
			return Result{Error: "cannot build echo request"}
		}
		sentAt := time.Now()
		if _, err := pc.WriteTo(wb, &net.UDPAddr{IP: dst}); err != nil {
			if count == 1 {
				return Result{Error: "cannot send echo request"}
			}
			continue // counts as lost
		}
		wait := time.Second
		if dl, ok := ctx.Deadline(); ok {
			if rem := time.Until(dl) / time.Duration(count-seq+1); rem < wait {
				wait = rem
			}
		}
		_ = pc.SetReadDeadline(time.Now().Add(wait))
		for {
			n, peer, err := pc.ReadFrom(buf)
			if err != nil {
				if e, ok := err.(net.Error); count == 1 && (!ok || !e.Timeout()) {
					return Result{Error: "cannot read echo reply"}
				}
				break
			}
			if addr, ok := peer.(*net.UDPAddr); !ok || !addr.IP.Equal(dst) {
				continue
			}
			m, err := icmp.ParseMessage(proto, buf[:n])
			if err != nil || m.Type != replyType {
				continue
			}
			if e, ok := m.Body.(*icmp.Echo); ok && e.Seq == seq {
				stats.rtts = append(stats.rtts, time.Since(sentAt))
				break
			}
		}
	}
	ok, msg, detail := evalPing(stats, cfgInt(s.Config, "max_loss_percent", 50), cfgInt(s.Config, "max_rtt_ms", 0))
	lat := 0
	if v, has := detail["avg_rtt_ms"].(int); has {
		lat = v
	}
	return Result{OK: ok, Error: msg, Detail: detail, LatencyMS: lat}
}

// ---- SMTP -------------------------------------------------------------

// readSMTPReply reads one (possibly multi-line) reply and returns its code.
func readSMTPReply(r *bufio.Reader) (int, string, error) {
	for i := 0; i < 50; i++ {
		line, err := r.ReadString('\n')
		if err != nil {
			return 0, "", fmt.Errorf("connection closed before a full reply: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if len(line) < 4 || line[0] < '2' || line[0] > '5' {
			return 0, "", fmt.Errorf("not an SMTP reply: %q", oneLine(line))
		}
		var code int
		if _, err := fmt.Sscanf(line[:3], "%d", &code); err != nil {
			return 0, "", fmt.Errorf("not an SMTP reply: %q", oneLine(line))
		}
		if line[3] == ' ' {
			return code, line[4:], nil
		}
		if line[3] != '-' {
			return 0, "", fmt.Errorf("not an SMTP reply: %q", oneLine(line))
		}
	}
	return 0, "", fmt.Errorf("reply too long")
}

// runSMTP: config tls (implicit TLS, port 465), starttls (require an upgrade),
// server_name, insecure_skip_verify. Reads the banner, says EHLO, quits. It
// never sends mail.
func runSMTP(ctx context.Context, s Spec) Result {
	start := time.Now()
	conn, err := dialConn(ctx, s, cfgBool(s.Config, "tls"))
	if err != nil {
		return Result{Error: oneLine(err.Error())}
	}
	defer conn.Close()
	r := bufio.NewReader(io.LimitReader(conn, 64<<10))
	expect := func(want int, what string) (string, error) {
		code, text, err := readSMTPReply(r)
		if err != nil {
			return "", err
		}
		if code != want {
			return "", fmt.Errorf("%s: server said %d %s", what, code, oneLine(text))
		}
		return text, nil
	}
	fail := func(err error) Result {
		return Result{Error: oneLine(err.Error()), LatencyMS: int(time.Since(start) / time.Millisecond)}
	}
	banner, err := expect(220, "greeting")
	if err != nil {
		return fail(err)
	}
	if _, err := fmt.Fprint(conn, "EHLO localhost\r\n"); err != nil {
		return fail(err)
	}
	if _, err := expect(250, "EHLO"); err != nil {
		return fail(err)
	}
	detail := map[string]any{"banner": oneLine(banner)}
	if cfgBool(s.Config, "starttls") {
		if _, err := fmt.Fprint(conn, "STARTTLS\r\n"); err != nil {
			return fail(err)
		}
		if _, err := expect(220, "STARTTLS"); err != nil {
			return fail(err)
		}
		host, _, _ := net.SplitHostPort(s.Target)
		tc := tls.Client(conn, &tls.Config{ServerName: cfgString(s.Config, "server_name", host), InsecureSkipVerify: cfgBool(s.Config, "insecure_skip_verify")})
		if err := tc.HandshakeContext(ctx); err != nil {
			return fail(fmt.Errorf("STARTTLS handshake: %v", err))
		}
		conn = tc
		r = bufio.NewReader(io.LimitReader(conn, 64<<10))
		if _, err := fmt.Fprint(conn, "EHLO localhost\r\n"); err != nil {
			return fail(err)
		}
		if _, err := expect(250, "EHLO after STARTTLS"); err != nil {
			return fail(err)
		}
		detail["starttls"] = true
	}
	_, _ = fmt.Fprint(conn, "QUIT\r\n")
	return Result{OK: true, Detail: detail, LatencyMS: int(time.Since(start) / time.Millisecond)}
}

// ---- Postgres ---------------------------------------------------------

// runPostgres asks the server whether it speaks TLS (the SSLRequest message
// every client may send first). A real Postgres answers 'S' or 'N' without any
// login, so this proves the process is up and speaking the protocol while the
// agent holds no database credentials. config: require_tls.
func runPostgres(ctx context.Context, s Spec) Result {
	start := time.Now()
	conn, err := dialConn(ctx, s, false)
	if err != nil {
		return Result{Error: oneLine(err.Error())}
	}
	defer conn.Close()
	if _, err := conn.Write([]byte{0, 0, 0, 8, 4, 210, 22, 47}); err != nil { // length 8, code 80877103
		return Result{Error: oneLine(err.Error())}
	}
	first := make([]byte, 1)
	if _, err := io.ReadFull(conn, first); err != nil {
		return Result{Error: "no answer to the PostgreSQL handshake: " + oneLine(err.Error())}
	}
	lat := int(time.Since(start) / time.Millisecond)
	switch first[0] {
	case 'S', 'N':
		offers := first[0] == 'S'
		if cfgBool(s.Config, "require_tls") && !offers {
			return Result{LatencyMS: lat, Error: "server does not offer TLS", Detail: map[string]any{"tls": false}}
		}
		return Result{OK: true, LatencyMS: lat, Detail: map[string]any{"tls": offers}}
	case 'E':
		var n [4]byte
		_, _ = io.ReadFull(conn, n[:])
		l := int(binary.BigEndian.Uint32(n[:])) - 4
		if l < 0 || l > 2048 {
			l = 0
		}
		body := make([]byte, l)
		_, _ = io.ReadFull(conn, body)
		msg := "server refused the handshake"
		for _, f := range strings.Split(string(body), "\x00") {
			if strings.HasPrefix(f, "M") {
				msg = f[1:]
			}
		}
		return Result{LatencyMS: lat, Error: "PostgreSQL: " + oneLine(msg)}
	default:
		return Result{LatencyMS: lat, Error: "not a PostgreSQL server"}
	}
}

// ---- Redis ------------------------------------------------------------

// runRedis sends PING. A server that demands a password still answers
// "-NOAUTH", which proves it is up, so that counts as healthy (the agent holds
// no Redis password). config: tls, server_name, insecure_skip_verify.
func runRedis(ctx context.Context, s Spec) Result {
	start := time.Now()
	conn, err := dialConn(ctx, s, cfgBool(s.Config, "tls"))
	if err != nil {
		return Result{Error: oneLine(err.Error())}
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("*1\r\n$4\r\nPING\r\n")); err != nil {
		return Result{Error: oneLine(err.Error())}
	}
	line, err := bufio.NewReaderSize(io.LimitReader(conn, 4096), 1024).ReadString('\n')
	lat := int(time.Since(start) / time.Millisecond)
	if err != nil {
		return Result{LatencyMS: lat, Error: "no answer to PING: " + oneLine(err.Error())}
	}
	line = strings.TrimRight(line, "\r\n")
	switch {
	case line == "+PONG":
		return Result{OK: true, LatencyMS: lat}
	case strings.HasPrefix(line, "-NOAUTH"):
		return Result{OK: true, LatencyMS: lat, Detail: map[string]any{"auth_required": true}}
	case strings.HasPrefix(line, "-"):
		return Result{LatencyMS: lat, Error: "Redis: " + oneLine(line[1:])}
	default:
		return Result{LatencyMS: lat, Error: "not a Redis server"}
	}
}

// ---- gRPC -------------------------------------------------------------

// runGRPC calls the standard grpc.health.v1 Health/Check. config: service
// (empty = the server as a whole), tls, server_name, insecure_skip_verify.
func runGRPC(ctx context.Context, s Spec) Result {
	host, _, err := net.SplitHostPort(s.Target)
	if err != nil {
		return Result{Error: "target must be host:port"}
	}
	creds := insecure.NewCredentials()
	if cfgBool(s.Config, "tls") {
		creds = credentials.NewTLS(&tls.Config{ServerName: cfgString(s.Config, "server_name", host), InsecureSkipVerify: cfgBool(s.Config, "insecure_skip_verify")})
	}
	conn, err := grpc.NewClient(s.Target, grpc.WithTransportCredentials(creds),
		grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			return dialerFor(s).DialContext(ctx, "tcp", addr)
		}))
	if err != nil {
		return Result{Error: oneLine(err.Error())}
	}
	defer conn.Close()
	start := time.Now()
	resp, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{Service: cfgString(s.Config, "service", "")})
	lat := int(time.Since(start) / time.Millisecond)
	if err != nil {
		if st, ok := status.FromError(err); ok {
			switch st.Code() {
			case codes.NotFound:
				return Result{LatencyMS: lat, Error: "the server does not know that health service name"}
			case codes.Unimplemented:
				return Result{LatencyMS: lat, Error: "the server does not implement grpc.health.v1"}
			}
			return Result{LatencyMS: lat, Error: oneLine(st.Code().String() + ": " + st.Message())}
		}
		return Result{LatencyMS: lat, Error: oneLine(err.Error())}
	}
	if resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		return Result{LatencyMS: lat, Error: "health status is " + resp.GetStatus().String(), Detail: map[string]any{"status": resp.GetStatus().String()}}
	}
	return Result{OK: true, LatencyMS: lat, Detail: map[string]any{"status": "SERVING"}}
}

// ---- Domain expiry ----------------------------------------------------

// runDomain reads the registration expiry from RDAP (the registries' JSON
// successor to WHOIS). config: warn_days (default 30), rdap_base (default the
// public RDAP bootstrap). The target is the bare domain name.
func runDomain(ctx context.Context, s Spec) Result {
	domain := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s.Target), "."))
	base := cfgString(s.Config, "rdap_base", "https://rdap.org/domain/")
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+url.PathEscape(domain), nil)
	if err != nil {
		return Result{Error: "bad request: " + oneLine(err.Error())}
	}
	req.Header.Set("Accept", "application/rdap+json, application/json")
	req.Header.Set("User-Agent", "OpenDuty-Agent/1")
	start := time.Now()
	resp, err := (&http.Client{Transport: publicTransportIf(s)}).Do(req)
	if err != nil {
		return Result{Error: oneLine(err.Error())}
	}
	defer resp.Body.Close()
	lat := int(time.Since(start) / time.Millisecond)
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return Result{LatencyMS: lat, Error: "the registry has no record of " + domain}
	case resp.StatusCode == http.StatusTooManyRequests:
		return Result{LatencyMS: lat, Error: "the RDAP service is rate limiting this agent; lengthen the interval"}
	case resp.StatusCode != http.StatusOK:
		return Result{LatencyMS: lat, Error: fmt.Sprintf("RDAP answered HTTP %d", resp.StatusCode)}
	}
	var doc struct {
		Events []struct {
			Action string `json:"eventAction"`
			Date   string `json:"eventDate"`
		} `json:"events"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, MaxBody)).Decode(&doc); err != nil {
		return Result{LatencyMS: lat, Error: "RDAP answer is not valid JSON"}
	}
	for _, e := range doc.Events {
		if e.Action != "expiration" {
			continue
		}
		exp, err := time.Parse(time.RFC3339, e.Date)
		if err != nil {
			return Result{LatencyMS: lat, Error: "RDAP expiration date is not readable: " + oneLine(e.Date)}
		}
		days := int(time.Until(exp).Hours() / 24)
		warn := cfgInt(s.Config, "warn_days", 30)
		detail := map[string]any{"expires": exp.UTC().Format(time.RFC3339), "days_left": days}
		switch {
		case time.Now().After(exp):
			return Result{LatencyMS: lat, Detail: detail, Error: fmt.Sprintf("registration expired on %s", exp.UTC().Format("2006-01-02"))}
		case days < warn:
			return Result{LatencyMS: lat, Detail: detail, Error: fmt.Sprintf("registration expires in %d days (warning at %d)", days, warn)}
		}
		return Result{OK: true, LatencyMS: lat, Detail: detail}
	}
	return Result{LatencyMS: lat, Error: "the registry did not publish an expiration date"}
}
