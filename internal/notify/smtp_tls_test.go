package notify

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSMTPS is a minimal SMTP server that speaks TLS from the first byte, like port 465 at a provider.
type fakeSMTPS struct {
	addr  string
	pool  *x509.CertPool
	mu    sync.Mutex
	auth  string
	data  string
	rcpts []string
}

func startFakeSMTPS(t *testing.T) *fakeSMTPS {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSMTPS{addr: ln.Addr().String(), pool: pool}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeSMTPS) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	w := func(s string) { c.Write([]byte(s + "\r\n")) }
	w("220 localhost ready")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "EHLO"):
			w("250-localhost\r\n250 AUTH PLAIN")
		case strings.HasPrefix(line, "AUTH PLAIN"):
			f.mu.Lock()
			f.auth = strings.TrimSpace(strings.TrimPrefix(line, "AUTH PLAIN"))
			f.mu.Unlock()
			w("235 ok")
		case strings.HasPrefix(line, "MAIL FROM"):
			w("250 ok")
		case strings.HasPrefix(line, "RCPT TO"):
			f.mu.Lock()
			f.rcpts = append(f.rcpts, line)
			f.mu.Unlock()
			w("250 ok")
		case line == "DATA":
			w("354 go")
			var b strings.Builder
			for {
				l, _ := r.ReadString('\n')
				if l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			f.mu.Lock()
			f.data = b.String()
			f.mu.Unlock()
			w("250 queued")
		case line == "QUIT":
			w("221 bye")
			return
		default:
			w("250 ok")
		}
	}
}

func TestSMTPPort465UsesImplicitTLS(t *testing.T) {
	for addr, want := range map[string]bool{"smtp.mx.cloudflare.net:465": true, "mail:587": false, "mail:25": false, "mail": false} {
		if smtpImplicitTLS(addr) != want {
			t.Errorf("%s: implicit TLS = %v, want %v", addr, !want, want)
		}
	}
}

func TestSendImplicitTLSDeliversWithAuth(t *testing.T) {
	f := startFakeSMTPS(t)
	smtpRootCAs = f.pool
	t.Cleanup(func() { smtpRootCAs = nil })
	_, port, _ := net.SplitHostPort(f.addr)
	// The adapter only picks implicit TLS for port 465, so call the sender it would pick directly.
	s := SMTP{Addr: "localhost:" + port, From: "od@example.com", Username: "api_token", Password: "s3cret", Send_: sendImplicitTLS}
	if _, err := s.Send(context.Background(), Delivery{Address: "you@example.com", Message: Message{Title: "hi", Body: "body text", Urgency: "high"}}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := base64.StdEncoding.EncodeToString([]byte("\x00api_token\x00s3cret")); f.auth != want {
		t.Errorf("auth = %q, want %q", f.auth, want)
	}
	if !strings.Contains(f.data, "Subject: [OpenDuty HIGH] hi") || !strings.Contains(f.data, "body text") || len(f.rcpts) != 1 {
		t.Errorf("message not delivered as expected: %q %v", f.data, f.rcpts)
	}
}

func TestSendImplicitTLSRefusesAnUntrustedCertificate(t *testing.T) {
	f := startFakeSMTPS(t) // smtpRootCAs left nil: its self-signed certificate must not be accepted
	_, port, _ := net.SplitHostPort(f.addr)
	err := sendImplicitTLS("localhost:"+port, nil, "a@example.com", []string{"b@example.com"}, []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("want a certificate error, got %v", err)
	}
}
