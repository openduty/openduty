// Package probe runs one check against a target. It is used by the agent and
// has no database or tenancy dependencies. Every probe has a hard timeout
// (below the check interval) and bounded reads.
package probe

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// Spec is one check to run.
type Spec struct {
	ID      string
	Kind    string
	Target  string
	Timeout time.Duration
	Config  map[string]any
	// Public limits the probe to public internet addresses: see public.go.
	Public  bool
	Signing *SigningWindow
}

// Result is one outcome.
type Result struct {
	OK        bool
	LatencyMS int
	Error     string
	Detail    map[string]any
}

// DetailJSON renders Detail for the wire.
func (r Result) DetailJSON() string {
	if len(r.Detail) == 0 {
		return "{}"
	}
	b, err := json.Marshal(r.Detail)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// Run dispatches on kind with a hard deadline of spec.Timeout.
func Run(ctx context.Context, s Spec) Result {
	if s.Timeout <= 0 {
		s.Timeout = 10 * time.Second
	}
	if s.Public {
		if why := refusePublic(s); why != "" {
			return Result{Error: why}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	start := time.Now()
	var r Result
	switch s.Kind {
	case "langfuse", "helicone", "llm":
		r = runAI(ctx, s, publicTransport(s), time.Now().UTC())
	case "cosmos_validator", "celestia_validator", "celestia_node":
		r = runCelestia(ctx, s)
	case "status_feed":
		r = runStatusFeed(ctx, s)
	case "http":
		r = runHTTP(ctx, s)
	case "docker":
		r = runDocker(ctx, s)
	case "mqtt":
		r = runMQTT(ctx, s)
	case "udp":
		r = runUDP(ctx, s)
	case "tcp":
		r = runTCP(ctx, s)
	case "tls":
		r = runTLS(ctx, s)
	case "dns":
		r = runDNS(ctx, s)
	case "icmp":
		r = runICMP(ctx, s)
	case "smtp":
		r = runSMTP(ctx, s)
	case "grpc":
		r = runGRPC(ctx, s)
	case "postgres":
		r = runPostgres(ctx, s)
	case "redis":
		r = runRedis(ctx, s)
	case "domain":
		r = runDomain(ctx, s)
	case "host":
		r = runHost(ctx, s)
	case "libp2p":
		r = runLibP2P(ctx, s)
	case "journey":
		r = runJourney(ctx, s)
	default:
		r = Result{Error: fmt.Sprintf("unknown check kind %q", s.Kind)}
	}
	if r.LatencyMS == 0 {
		r.LatencyMS = int(time.Since(start) / time.Millisecond)
	}
	if ctx.Err() == context.DeadlineExceeded && r.Error == "" && !r.OK {
		r.Error = "timeout"
	}
	return r
}

func cfgString(c map[string]any, k, def string) string {
	if v, ok := c[k].(string); ok && v != "" {
		return v
	}
	return def
}

func cfgInt(c map[string]any, k string, def int) int {
	switch v := c[k].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return def
}

func cfgFloat(c map[string]any, k string, def float64) float64 {
	switch v := c[k].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	}
	return def
}

func cfgStrings(c map[string]any, k string) []string {
	var out []string
	if arr, ok := c[k].([]any); ok {
		for _, x := range arr {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}
