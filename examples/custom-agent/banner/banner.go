// Package banner is a small custom agent: it declares one check kind, "banner", and runs it. It stands for any agent
// someone writes in any language; it talks only the agent protocol (proto/agent/v1/agent.proto) and holds no
// database access. Core stores what it declares, validates checks of the kind, and sends it only the checks it
// declared. Core runs nothing: everything below runs here.
package banner

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/openduty/openduty/internal/agentpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// ProtocolMinor is the protocol revision that carries Hello.kinds.
const ProtocolMinor = 6

// Kind is what this agent declares. The target is a host:port; the options say which text the first line the server
// sends must contain. A secret named "token" is optional: when the check carries one, it is sent as "AUTH <token>"
// before the banner is read.
func Kind() *agentpb.KindDeclaration {
	return &agentpb.KindDeclaration{
		Name:              "banner",
		Title:             "Service banner",
		TargetLabel:       "Address",
		TargetPlaceholder: "mail.example.com:25",
		ConfigSchemaJson: `{"type":"object","properties":{
		  "expect":{"type":"string","title":"Banner contains","minLength":1,"maxLength":200},
		  "read_timeout_ms":{"type":"integer","title":"Read timeout (ms)","minimum":100,"maximum":10000,"default":2000}
		},"required":["expect"]}`,
		Secrets: []string{"token"},
	}
}

// Run connects, declares the kind, runs every assigned check at its interval and reports each result. It returns
// when ctx ends or the stream fails; a real agent would reconnect with backoff.
//
// Core rotates the session token on every connection and sends the next one in a Session message; onSession must keep
// it (the old one stays valid for two minutes), or the agent cannot reconnect later.
func Run(ctx context.Context, conn grpc.ClientConnInterface, sessionToken string, onSession func(next string)) error {
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+sessionToken)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := agentpb.NewAgentClient(conn).Connect(ctx)
	if err != nil {
		return err
	}
	if err := stream.Send(&agentpb.AgentMessage{Body: &agentpb.AgentMessage_Hello{Hello: &agentpb.Hello{
		AgentVersion: "banner-example", ProtocolMinor: ProtocolMinor, ClockUnixMs: time.Now().UnixMilli(),
		Kinds: []*agentpb.KindDeclaration{Kind()}}}}); err != nil {
		return err
	}
	var (
		mu      sync.Mutex // Send is not safe for concurrent use
		seq     uint64
		running = map[string]context.CancelFunc{}
	)
	report := func(id string, ok bool, latency time.Duration, errText string) {
		mu.Lock()
		defer mu.Unlock()
		seq++
		_ = stream.Send(&agentpb.AgentMessage{Body: &agentpb.AgentMessage_Batch{Batch: &agentpb.ResultBatch{BatchSeq: seq,
			Results: []*agentpb.CheckResult{{CheckId: id, TsUnixMs: time.Now().UnixMilli(), Ok: ok, LatencyMs: uint32(latency.Milliseconds()), Error: errText}}}}})
	}
	for {
		m, err := stream.Recv()
		if err != nil {
			return err
		}
		switch b := m.Body.(type) {
		case *agentpb.ServerMessage_Session:
			if onSession != nil {
				onSession(b.Session.SessionToken)
			}
		case *agentpb.ServerMessage_Notice:
			fmt.Println("notice from core:", b.Notice.Text) // e.g. why a declaration was refused
		case *agentpb.ServerMessage_Assignments:
			// The full current set arrives each time: restart what changed, stop what is gone.
			for _, c := range running {
				c()
			}
			running = map[string]context.CancelFunc{}
			for _, c := range b.Assignments.Checks {
				if c.Kind != "custom:banner" {
					continue
				}
				cctx, stop := context.WithCancel(ctx)
				running[c.Id] = stop
				go func(c *agentpb.CheckSpec) {
					every := time.Duration(c.IntervalSeconds) * time.Second
					if every <= 0 || every > time.Minute {
						every = time.Minute
					}
					for {
						start := time.Now()
						err := Probe(cctx, c.Target, c.ConfigJson)
						if cctx.Err() != nil {
							return
						}
						msg := ""
						if err != nil {
							msg = err.Error()
						}
						report(c.Id, err == nil, time.Since(start), msg)
						select {
						case <-cctx.Done():
							return
						case <-time.After(every):
						}
					}
				}(c)
			}
		}
	}
}

// Probe is the check itself: connect, optionally authenticate with the token secret, read one line, look for text.
func Probe(ctx context.Context, target, configJSON string) error {
	var cfg struct {
		Expect        string            `json:"expect"`
		ReadTimeoutMS int               `json:"read_timeout_ms"`
		SecretVars    map[string]string `json:"secret_vars"`
	}
	if err := json.Unmarshal([]byte(configJSON), &cfg); err != nil || cfg.Expect == "" {
		return fmt.Errorf("bad config")
	}
	if cfg.ReadTimeoutMS == 0 {
		cfg.ReadTimeoutMS = 2000
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(time.Duration(cfg.ReadTimeoutMS) * time.Millisecond))
	if tok := cfg.SecretVars["token"]; tok != "" {
		if _, err := fmt.Fprintf(c, "AUTH %s\n", tok); err != nil {
			return err
		}
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil && line == "" {
		return fmt.Errorf("no banner: %v", err)
	}
	if !strings.Contains(line, cfg.Expect) {
		return fmt.Errorf("banner %q does not contain %q", strings.TrimSpace(line), cfg.Expect)
	}
	return nil
}
