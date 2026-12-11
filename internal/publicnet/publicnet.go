// Package publicnet answers one question: is this an ordinary public internet address? It is shared by the
// agent (which refuses to connect anywhere else when it runs for many customers) and by core (which turns the
// same rule into an early, readable error when a check is created). No dependencies beyond the standard library.
package publicnet

import (
	"net"
	"strings"
)

var nonPublic = mustCIDRs(
	"0.0.0.0/8",       // "this network"
	"10.0.0.0/8",      // private
	"100.64.0.0/10",   // carrier-grade NAT, also used by some clouds internally
	"127.0.0.0/8",     // loopback
	"169.254.0.0/16",  // link-local, includes the cloud metadata address
	"172.16.0.0/12",   // private
	"192.0.0.0/24",    // IETF protocol assignments
	"192.0.2.0/24",    // documentation
	"192.88.99.0/24",  // old 6to4 relay
	"192.168.0.0/16",  // private
	"198.18.0.0/15",   // benchmarking
	"198.51.100.0/24", // documentation
	"203.0.113.0/24",  // documentation
	"224.0.0.0/4",     // multicast
	"240.0.0.0/4",     // reserved, includes broadcast
	"::/128",          // unspecified
	"::1/128",         // loopback
	"64:ff9b::/96",    // NAT64: can reach IPv4 private space through a gateway
	"64:ff9b:1::/48",  // local-use NAT64
	"100::/64",        // discard-only
	"2001::/32",       // Teredo
	"2001:db8::/32",   // documentation
	"2002::/16",       // 6to4: embeds an IPv4 address
	"fc00::/7",        // unique local, includes fd00:ec2::254 (the cloud metadata address)
	"fe80::/10",       // link-local
	"fec0::/10",       // old site-local
	"ff00::/8",        // multicast
)

func mustCIDRs(list ...string) []*net.IPNet {
	var out []*net.IPNet
	for _, c := range list {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}

// IsPublic reports whether ip is an ordinary public unicast address.
func IsPublic(ip net.IP) bool {
	if ip == nil {
		return false
	}
	// An IPv4-mapped IPv6 address is judged as the IPv4 address it wraps. (It is deliberately not in the list:
	// Go reads the ::ffff:0:0/96 prefix as 0.0.0.0/0 and would match everything.)
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	for _, n := range nonPublic {
		if n.Contains(ip) {
			return false
		}
	}
	return true
}

// LiteralProblem reports why host can never be a public target, judged without resolving anything: an IP literal
// that is not public, or a name that is only meaningful inside a network. "" means it may be (the agent still
// checks the address it actually connects to). It is a courtesy for early errors, not the safeguard.
func LiteralProblem(host string) string {
	h := strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if h == "" {
		return "the target has no host"
	}
	if ip := net.ParseIP(h); ip != nil {
		if !IsPublic(ip) {
			return "that is not a public internet address"
		}
		return ""
	}
	if !strings.Contains(h, ".") {
		return "a name with no dot is only meaningful inside a network"
	}
	for _, suffix := range []string{".localhost", ".local", ".internal", ".intranet", ".lan", ".home", ".corp", ".private", ".home.arpa", ".in-addr.arpa", ".ip6.arpa"} {
		if strings.HasSuffix(h, suffix) {
			return "names ending in " + suffix + " are only meaningful inside a network"
		}
	}
	if h == "localhost" {
		return "localhost is this machine"
	}
	return ""
}
