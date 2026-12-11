package publicnet

import (
	"net"
	"testing"
)

func TestIsPublic(t *testing.T) {
	for _, no := range []string{
		"0.0.0.0", "0.1.2.3", "10.0.0.1", "10.255.255.255", "100.64.0.1", "100.127.255.255", "127.0.0.1", "127.255.255.254",
		"169.254.169.254", "169.254.0.1", "172.16.0.1", "172.31.255.255", "192.0.0.1", "192.0.2.5", "192.88.99.1", "64:ff9b:1::1", "192.168.0.1", "192.168.255.255",
		"198.18.0.1", "198.19.255.255", "198.51.100.7", "203.0.113.9", "224.0.0.1", "239.255.255.250", "240.0.0.1", "255.255.255.255",
		"::", "::1", "::ffff:127.0.0.1", "::ffff:10.1.2.3", "::ffff:169.254.169.254", "64:ff9b::a00:1", "2001::1", "2001:db8::1",
		"2002:a00:1::1", "fc00::1", "fd00:ec2::254", "fe80::1", "fec0::1", "ff02::1", "100::1",
	} {
		if IsPublic(net.ParseIP(no)) {
			t.Errorf("%s was treated as public", no)
		}
	}
	for _, yes := range []string{
		"1.1.1.1", "8.8.8.8", "9.255.255.255", "11.0.0.1", "100.63.255.255", "100.128.0.1", "126.255.255.255", "128.0.0.1",
		"169.253.255.255", "169.255.0.1", "172.15.255.255", "172.32.0.1", "192.0.1.1", "192.167.255.255", "192.169.0.1",
		"198.17.255.255", "198.20.0.1", "203.0.112.1", "223.255.255.255", "::ffff:8.8.8.8", "2606:4700:4700::1111", "2a00:1450:4001:82f::200a",
	} {
		if !IsPublic(net.ParseIP(yes)) {
			t.Errorf("%s was refused", yes)
		}
	}
	if IsPublic(nil) {
		t.Error("a missing address was accepted")
	}
}

func TestLiteralProblem(t *testing.T) {
	for host, bad := range map[string]bool{
		"example.com": false, "www.example.co.uk": false, "8.8.8.8": false, "2606:4700:4700::1111": false, "[2606:4700:4700::1111]": false,
		"EXAMPLE.COM.": false,
		"localhost":    true, "LOCALHOST": true, "db": true, "db.internal": true, "printer.local": true, "app.localhost": true,
		"nas.lan": true, "x.corp": true, "x.home.arpa": true, "1.0.0.10.in-addr.arpa": true,
		"127.0.0.1": true, "10.1.2.3": true, "192.168.0.9": true, "169.254.169.254": true, "[::1]": true, "::1": true, "fd00:ec2::254": true,
		"": true, "[]": true,
	} {
		if got := LiteralProblem(host) != ""; got != bad {
			t.Errorf("%q: problem=%v, want %v (%s)", host, got, bad, LiteralProblem(host))
		}
	}
}
