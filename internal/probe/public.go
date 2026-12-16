package probe

import (
	"errors"
	"net"
	"net/http"
	"syscall"
	"time"

	"github.com/openduty/openduty/internal/publicnet"
)

// Public-only mode is for agents that run for many customers (hosted locations). A customer chooses the
// target, so the agent must never be a way into the network it runs in, or onto a third party's private one.
// The rule is enforced where it cannot be talked around: on the address a connection is actually being made
// to, at the moment it is made. A hostname that resolves to a private address, one that changes its answer
// between a check and the connection (DNS rebinding), and a redirect to an internal address all end up here.

// ErrNotPublic is what a refused connection reports.
var ErrNotPublic = errors.New("target is not a public internet address: hosted locations only check public addresses")

// publicControl is a net.Dialer Control function: it runs with the address about to be connected to.
func publicControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ErrNotPublic
	}
	if ip := net.ParseIP(host); ip == nil || !publicnet.IsPublic(ip) {
		return ErrNotPublic
	}
	return nil
}

// dialerFor returns the dialer a probe must use for s.
func dialerFor(s Spec) *net.Dialer {
	d := &net.Dialer{}
	if s.Public {
		d.Control = publicControl
	}
	return d
}

// publicTransport is an http.Transport for the one probe that is not about the customer's own target
// (the registry lookup): when Public, it only connects to public addresses either.
func publicTransport(s Spec) http.RoundTripper {
	d := dialerFor(s)
	return &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: 10 * time.Second, DisableKeepAlives: true}
}

// refusePublic reports why a check may not run in public-only mode, or "" when it may.
func refusePublic(s Spec) string {
	switch s.Kind {
	case "langfuse", "helicone", "llm", "docker", "udp", "mqtt":
		return s.Kind + " checks are not available on hosted locations"
	case "host":
		return "host checks read the agent's own machine and are not available on hosted locations"
	case "libp2p":
		return "libp2p checks are not available on hosted locations"
	}
	if r := cfgStrings(s.Config, "resolvers"); len(r) > 0 {
		return "custom DNS resolvers are not available on hosted locations"
	}
	return ""
}

func dialerWithTimeout(s Spec) *net.Dialer {
	d := dialerFor(s)
	d.Timeout = s.Timeout
	return d
}

// publicTransportIf is the default transport normally, and the public-only one in public mode.
func publicTransportIf(s Spec) http.RoundTripper {
	if s.Public {
		return publicTransport(s)
	}
	return nil
}
