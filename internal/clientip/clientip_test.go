package clientip

import (
	"net/http/httptest"
	"testing"
)

func TestOf(t *testing.T) {
	for _, c := range []struct {
		name, remote, xff string
		trust             bool
		want              string
	}{
		{"direct", "203.0.113.9:5555", "", false, "203.0.113.9"},
		{"proxy header ignored when not trusted", "10.0.0.1:1", "198.51.100.7", false, "10.0.0.1"},
		{"last entry is the proxy's", "10.0.0.1:1", "6.6.6.6, 198.51.100.7", true, "198.51.100.7"},
		{"a spoofed first entry changes nothing", "10.0.0.1:1", "1.1.1.1, 198.51.100.7", true, "198.51.100.7"},
		{"trusted but no header uses the connection", "203.0.113.9:5", "", true, "203.0.113.9"},
		{"ipv6 counted by /64", "[2001:db8:1:2:aaaa:bbbb:cccc:dddd]:9", "", false, "2001:db8:1:2::/64"},
		{"same /64, different host", "[2001:db8:1:2:1::1]:9", "", false, "2001:db8:1:2::/64"},
		{"v4-mapped v6 is v4", "[::ffff:203.0.113.9]:9", "", false, "203.0.113.9"},
		{"garbage kept as is", "weird", "", false, "weird"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := Of(r, c.trust); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}
