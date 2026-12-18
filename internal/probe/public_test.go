package probe

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTheDialControlJudgesTheAddressBeingConnectedTo(t *testing.T) {
	for addr, ok := range map[string]bool{
		"8.8.8.8:443": true, "[2606:4700:4700::1111]:443": true,
		"127.0.0.1:80": false, "10.0.0.5:5432": false, "[::1]:80": false, "169.254.169.254:80": false,
		"localhost:80": false, "example.com:80": false, // a name is never an address here: it must already have been resolved
		"no-port": false, "": false,
	} {
		err := publicControl("tcp", addr, nil)
		if (err == nil) != ok {
			t.Errorf("%q: allowed=%v, want %v (%v)", addr, err == nil, ok, err)
		}
	}
}

// Every probe that opens a connection, pointed at a real listener on loopback: refused in public mode,
// working in normal mode. Loopback is the stand-in for "somewhere a customer must not reach".
func TestPublicOnlyModeRefusesPrivateTargetsForEveryKind(t *testing.T) {
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer web.Close()
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer tlsSrv.Close()
	hostport := func(u string) string { return strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://") }

	// A TCP service that greets like SMTP, Redis and Postgres would, so a normal-mode run can succeed or at
	// least connect: the point is the difference between the modes, not the protocol.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	tcp := ln.Addr().String()

	cases := []struct {
		name string
		s    Spec
	}{
		{"http", Spec{Kind: "http", Target: web.URL}},
		{"http by name", Spec{Kind: "http", Target: "http://localhost:" + strings.Split(web.Listener.Addr().String(), ":")[1]}},
		{"tcp", Spec{Kind: "tcp", Target: tcp}},
		{"tls", Spec{Kind: "tls", Target: hostport(tlsSrv.URL)}},
		{"smtp", Spec{Kind: "smtp", Target: tcp}},
		{"postgres", Spec{Kind: "postgres", Target: tcp}},
		{"redis", Spec{Kind: "redis", Target: tcp}},
		{"grpc", Spec{Kind: "grpc", Target: tcp}},
		{"icmp", Spec{Kind: "icmp", Target: "127.0.0.1"}},
		{"icmp by name", Spec{Kind: "icmp", Target: "localhost"}},
	}
	for _, c := range cases {
		c.s.Timeout = 3 * time.Second
		c.s.Public = true
		r := Run(context.Background(), c.s)
		if r.OK {
			t.Errorf("%s: a loopback target passed in public mode", c.name)
			continue
		}
		if !strings.Contains(r.Error, "not a public") && !strings.Contains(r.Error, "public internet") {
			t.Errorf("%s: refused, but not for the right reason: %q", c.name, r.Error)
		}
	}

	// The same HTTP check works when the mode is off, so the refusal above is the mode and not the target.
	if r := Run(context.Background(), Spec{Kind: "http", Target: web.URL, Timeout: 3 * time.Second}); !r.OK {
		t.Fatalf("normal mode: %+v", r)
	}
	if r := Run(context.Background(), Spec{Kind: "tcp", Target: tcp, Timeout: 3 * time.Second}); !r.OK {
		t.Fatalf("normal mode tcp: %+v", r)
	}
}

func TestPublicOnlyModeRefusesKindsThatAreNotAboutAPublicTarget(t *testing.T) {
	for kind, cfg := range map[string]map[string]any{
		"host":   {},
		"libp2p": {},
		"dns":    {"resolvers": []any{"10.0.0.2"}},
		"tls":    {"resolvers": []any{"10.0.0.2"}, "pin_txt": "x.example"},
	} {
		r := Run(context.Background(), Spec{Kind: kind, Target: "example.com", Timeout: time.Second, Public: true, Config: cfg})
		if r.OK || !strings.Contains(r.Error, "hosted locations") {
			t.Errorf("%s: %+v", kind, r)
		}
	}
	// Not refused for being a resolver-less DNS check: that goes on to run (and may fail for network reasons).
	r := Run(context.Background(), Spec{Kind: "dns", Target: "localhost", Timeout: time.Second, Public: true, Config: map[string]any{}})
	if strings.Contains(r.Error, "hosted locations") {
		t.Errorf("a plain DNS check was refused: %+v", r)
	}
}

// A redirect to an internal address is refused when the connection is made, even though the first hop was
// allowed. The first hop is a public-address stand-in: a transport that skips the guard for it.
func TestARedirectToAPrivateAddressIsRefused(t *testing.T) {
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("secret")) }))
	defer internal.Close()
	d := dialerFor(Spec{Public: true})
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL, http.StatusFound)
	}))
	defer first.Close()
	tr := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == first.Listener.Addr().String() {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
		return d.DialContext(ctx, network, addr)
	}}
	resp, err := (&http.Client{Transport: tr}).Get(first.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatal("connected to loopback through the public-only dialer")
	}
	if !strings.Contains(err.Error(), "not a public") {
		t.Fatalf("%v", err)
	}
	// Same dialer without the mode: fine.
	resp, err = (&http.Client{Transport: &http.Transport{DialContext: dialerFor(Spec{}).DialContext}}).Get(internal.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

func TestTheDomainLookupIsAlsoHeldToPublicAddresses(t *testing.T) {
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"events":[{"eventAction":"expiration","eventDate":"2099-01-01T00:00:00Z"}]}`))
	}))
	defer registry.Close()
	cfg := map[string]any{"rdap_base": registry.URL + "/"}
	if r := Run(context.Background(), Spec{Kind: "domain", Target: "example.com", Timeout: 3 * time.Second, Config: cfg}); !r.OK {
		t.Fatalf("normal mode: %+v", r)
	}
	r := Run(context.Background(), Spec{Kind: "domain", Target: "example.com", Timeout: 3 * time.Second, Config: cfg, Public: true})
	if r.OK || !strings.Contains(r.Error, "not a public") {
		t.Fatalf("a private registry URL was used in public mode: %+v", r)
	}
}
