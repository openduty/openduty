// Command custom-agent is an example custom agent for OpenDuty: it declares the check kind "banner" and runs it.
// Read banner/banner.go; the guide is guides/custom-agents.md.
//
//	custom-agent -server core.example.com:9000 -enrol-token odenr_... -state ./state.json
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"log"
	"os"
	"os/signal"

	"github.com/openduty/openduty/examples/custom-agent/banner"
	"github.com/openduty/openduty/internal/agentpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

func main() {
	server := flag.String("server", "localhost:9000", "core's agent address")
	enrol := flag.String("enrol-token", "", "single-use enrolment token (only needed the first time)")
	statePath := flag.String("state", "state.json", "where the session token is kept")
	plain := flag.Bool("insecure", false, "no TLS (local development only)")
	flag.Parse()

	creds := credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	if *plain {
		creds = insecure.NewCredentials()
	}
	conn, err := grpc.NewClient(*server, grpc.WithTransportCredentials(creds))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	var st struct{ Session string }
	if b, err := os.ReadFile(*statePath); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	if st.Session == "" {
		resp, err := agentpb.NewAgentClient(conn).Enroll(ctx, &agentpb.EnrollRequest{EnrolmentToken: *enrol, AgentVersion: "banner-example", ProtocolMinor: banner.ProtocolMinor, Name: "banner"})
		if err != nil {
			log.Fatal("enrol: ", err)
		}
		st.Session = resp.SessionToken
		b, _ := json.Marshal(st)
		if err := os.WriteFile(*statePath, b, 0o600); err != nil {
			log.Fatal(err)
		}
	}
	save := func(next string) {
		st.Session = next
		b, _ := json.Marshal(st)
		_ = os.WriteFile(*statePath, b, 0o600)
	}
	if err := banner.Run(ctx, conn, st.Session, save); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}
