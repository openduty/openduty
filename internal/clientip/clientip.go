// Package clientip decides which address a request's limits are counted against. Status page subscriptions and
// sign-up share it, so the two cannot drift apart on what "the client" is behind a reverse proxy.
package clientip

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// Of is the address limits are counted against. Behind a reverse proxy the connection comes from the proxy, so with
// trustProxy the last X-Forwarded-For entry (the one the proxy itself added) is used; earlier entries are whatever the
// client sent and are ignored. IPv6 clients are counted by /64, since one person usually controls a whole /64.
func Of(r *http.Request, trustProxy bool) string {
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				host = last
			}
		}
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	a = a.Unmap()
	if a.Is6() {
		if p, err := a.Prefix(64); err == nil {
			return p.String()
		}
	}
	return a.String()
}
