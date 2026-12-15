package probe

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"net"
	"strings"
	"testing"
	"time"
)

// The certificate details a regional comparison needs, and the rule that trust comes only from verification.
func TestTLSDetailsForATrustedCertificate(t *testing.T) {
	cert, pemCert := selfSigned(t, time.Now().Add(90*24*time.Hour), "svc.test", "alt.test")
	addr := tlsServer(t, cert)
	r := run("tls", addr, 3*time.Second, map[string]any{"server_name": "svc.test", "ca_pem": pemCert})
	if !r.OK {
		t.Fatalf("%+v", r)
	}
	d := r.Detail
	sum := sha256.Sum256(cert.Certificate[0])
	if d["trusted"] != true || d["chain_ok"] != true || d["hostname_ok"] != true || d["expired"] != false {
		t.Fatalf("verdicts: %+v", d)
	}
	if d["endpoint_ip"] != "127.0.0.1" || d["sha256"] != hex.EncodeToString(sum[:]) || d["tls_version"] == "" {
		t.Fatalf("identity: %+v", d)
	}
	if _, ok := d["handshake_ms"].(int64); !ok {
		t.Fatalf("handshake time missing: %+v", d)
	}
	if !strings.Contains(d["subject_dn"].(string), "CN=svc.test") || !strings.Contains(d["issuer_dn"].(string), "CN=svc.test") {
		t.Fatalf("distinguished names: %+v", d)
	}
	if san := d["san"].([]string); len(san) != 2 || san[0] != "svc.test" || san[1] != "alt.test" {
		t.Fatalf("names: %+v", d["san"])
	}
	if secs := d["expires_in_secs"].(int64); secs < 89*24*3600 || secs > 91*24*3600 {
		t.Fatalf("time to expiry: %d", secs)
	}
	if _, bad := d["verify_error"]; bad {
		t.Fatalf("a trusted certificate reports a verification error: %+v", d)
	}
	if d["not_before"].(string)[len(d["not_before"].(string))-1] != 'Z' || d["not_after"].(string)[len(d["not_after"].(string))-1] != 'Z' {
		t.Fatalf("dates are not UTC: %+v", d)
	}
}

// A certificate that is presented but not trusted is shown, and marked untrusted: retrieving it proves nothing.
func TestTLSPresentedButUntrustedCertificateIsShownAsUntrusted(t *testing.T) {
	cert, _ := selfSigned(t, time.Now().Add(90*24*time.Hour), "svc.test")
	addr := tlsServer(t, cert)
	r := run("tls", addr, 3*time.Second, map[string]any{"server_name": "svc.test"}) // no trusted root for it
	if r.OK {
		t.Fatalf("an untrusted certificate passed: %+v", r)
	}
	d := r.Detail
	if d["trusted"] != false || d["chain_ok"] != false || d["hostname_ok"] != true {
		t.Fatalf("verdicts: %+v", d)
	}
	if v, _ := d["verify_error"].(string); !strings.Contains(v, "unknown authority") {
		t.Fatalf("reason: %+v", d)
	}
	if d["sha256"] == nil || d["subject_dn"] == nil || d["endpoint_ip"] != "127.0.0.1" {
		t.Fatalf("the presented certificate is not shown: %+v", d)
	}
}

func TestTLSNameMismatchAndExpiryAreSeparateVerdicts(t *testing.T) {
	cert, pemCert := selfSigned(t, time.Now().Add(90*24*time.Hour), "svc.test")
	addr := tlsServer(t, cert)
	r := run("tls", addr, 3*time.Second, map[string]any{"server_name": "other.test", "ca_pem": pemCert})
	d := r.Detail
	if r.OK || d["hostname_ok"] != false || d["chain_ok"] != true || d["trusted"] != false {
		t.Fatalf("wrong name: %+v", r)
	}

	old, oldPEM := selfSigned(t, time.Now().Add(-time.Hour), "old.test")
	r = run("tls", tlsServer(t, old), 3*time.Second, map[string]any{"server_name": "old.test", "ca_pem": oldPEM})
	d = r.Detail
	if r.OK || d["expired"] != true || d["trusted"] != false || d["hostname_ok"] != true || d["expires_in_secs"].(int64) >= 0 {
		t.Fatalf("expired: %+v", r)
	}
}

// A server that does not complete a handshake is an error with the address that was tried, not a certificate.
func TestTLSHandshakeFailureStillNamesTheEndpoint(t *testing.T) {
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
			c.Write([]byte("not tls\r\n"))
			c.Close()
		}
	}()
	r := run("tls", l.Addr().String(), 2*time.Second, map[string]any{"server_name": "svc.test"})
	if r.OK || r.Error == "" || r.Detail["endpoint_ip"] != "127.0.0.1" || r.Detail["trusted"] != nil {
		t.Fatalf("%+v", r)
	}
	_ = tls.VersionTLS12
}
