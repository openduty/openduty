package main

import (
	"crypto/tls"
	"fmt"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
)

// agentServer supports direct TLS or a private listener behind a TLS
// terminator. A partial certificate configuration must never downgrade.
func agentServer() (*grpc.Server, error) {
	minPing := envDuration("OPENDUTY_GRPC_MIN_PING", 5*time.Minute)
	options := []grpc.ServerOption{
		grpc.MaxRecvMsgSize(8 << 20),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: minPing, PermitWithoutStream: false}),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: envDuration("OPENDUTY_GRPC_KEEPALIVE", 2*time.Minute), Timeout: 20 * time.Second}),
	}
	cert, key := os.Getenv("OPENDUTY_GRPC_TLS_CERT"), os.Getenv("OPENDUTY_GRPC_TLS_KEY")
	if cert != "" || key != "" {
		if cert == "" || key == "" {
			return nil, fmt.Errorf("set OPENDUTY_GRPC_TLS_CERT and OPENDUTY_GRPC_TLS_KEY together")
		}
		pair, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return nil, fmt.Errorf("agent TLS: %w", err)
		}
		options = append(options, grpc.Creds(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}})))
	}
	return grpc.NewServer(options...), nil
}
