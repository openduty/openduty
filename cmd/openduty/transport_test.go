package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestAgentListenerTLS(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("OPENDUTY_GRPC_TLS_CERT", dir+"/cert")
	t.Setenv("OPENDUTY_GRPC_TLS_KEY", "")
	if _, err := agentServer(); err == nil {
		t.Fatal("partial configuration accepted")
	}
	src := httptest.NewTLSServer(nil)
	defer src.Close()
	pair := src.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	for name, block := range map[string]*pem.Block{"cert": {Type: "CERTIFICATE", Bytes: pair.Certificate[0]}, "key": {Type: "PRIVATE KEY", Bytes: key}} {
		if err := os.WriteFile(dir+"/"+name, pem.EncodeToMemory(block), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("OPENDUTY_GRPC_TLS_KEY", dir+"/key")
	gs, err := agentServer()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer gs.Stop()
	go gs.Serve(ln)
	roots := x509.NewCertPool()
	roots.AddCert(src.Certificate())
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", ln.Addr().String(), &tls.Config{RootCAs: roots, NextProtos: []string{"h2"}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.ConnectionState().NegotiatedProtocol != "h2" {
		t.Fatal("missing HTTP/2")
	}
}
