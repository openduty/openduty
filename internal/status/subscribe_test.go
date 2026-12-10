package status

import (
	"net/http"
	"testing"
)

func req(remote, xff string) *http.Request {
	r, _ := http.NewRequest("POST", "/", nil)
	r.RemoteAddr = remote
	if xff != "" {
		r.Header.Set("X-Forwarded-For", xff)
	}
	return r
}

func TestClientIP(t *testing.T) {
	plain, proxied := &Server{}, &Server{TrustProxy: true}
	for _, c := range []struct {
		name string
		s    *Server
		r    *http.Request
		want string
	}{
		{"direct", plain, req("203.0.113.9:5555", ""), "203.0.113.9"},
		{"header ignored without a trusted proxy", plain, req("203.0.113.9:5555", "198.51.100.1"), "203.0.113.9"},
		{"proxy's own entry is the last one", proxied, req("10.0.0.2:80", "198.51.100.1"), "198.51.100.1"},
		{"a client cannot prepend its way out", proxied, req("10.0.0.2:80", "1.2.3.4, 5.6.7.8, 198.51.100.1"), "198.51.100.1"},
		{"spaces around entries", proxied, req("10.0.0.2:80", "1.2.3.4 ,  198.51.100.1 "), "198.51.100.1"},
		{"no header behind a proxy falls back to the connection", proxied, req("10.0.0.2:80", ""), "10.0.0.2"},
		{"empty last entry falls back to the connection", proxied, req("10.0.0.2:80", "1.2.3.4,"), "10.0.0.2"},
		{"IPv6 counts by /64", plain, req("[2001:db8:1:2:aaaa:bbbb:cccc:dddd]:443", ""), "2001:db8:1:2::/64"},
		{"two hosts in one /64 are one client", plain, req("[2001:db8:1:2::1]:443", ""), "2001:db8:1:2::/64"},
		{"another /64", plain, req("[2001:db8:1:3::1]:443", ""), "2001:db8:1:3::/64"},
		{"IPv4-mapped IPv6 is the IPv4 address", plain, req("[::ffff:203.0.113.9]:443", ""), "203.0.113.9"},
		{"IPv6 via proxy", proxied, req("10.0.0.2:80", "2001:db8:9:9::7"), "2001:db8:9:9::/64"},
		{"no port", plain, req("203.0.113.9", ""), "203.0.113.9"},
		{"garbage is kept as is, not trusted further", plain, req("weird", ""), "weird"},
	} {
		if got := c.s.clientIP(c.r); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestNormalizeAddress(t *testing.T) {
	for _, c := range []struct{ ch, in, want string }{
		{"email", "  Ann@Example.TEST ", "ann@example.test"},
		{"email", "a b@x.y", "a b@x.y"}, // spaces inside are left for validation to refuse
		{"sms", " +1 (555) 123-4567 ", "+15551234567"},
		{"sms", "+44 20 7946.0958", "+442079460958"},
		{"sms", "Ann@Example.test", "Ann@Exampletest"}, // not lower-cased and not an email: validation refuses it
	} {
		if got := normalizeAddress(c.ch, c.in); got != c.want {
			t.Errorf("%s %q: %q, want %q", c.ch, c.in, got, c.want)
		}
	}
}

func TestTrimKeepsWholeCharacters(t *testing.T) {
	if got := trim("héllo wörld", 5); got != "héll…" {
		t.Fatal(got)
	}
	if trim("short", 10) != "short" || trim("exact", 5) != "exact" {
		t.Fatal("short text changed")
	}
}
