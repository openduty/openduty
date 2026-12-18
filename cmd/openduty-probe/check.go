package main

import (
	"context"
	"crypto/tls"
	"net"
	"net/http/httptrace"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/openduty/openduty/internal/probe"
	"github.com/openduty/openduty/internal/publicnet"
)

var domain = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// features says what this version of the probe can do beyond the original three tools, so a coordinator talking to
// a mix of versions can ask each one only for what it supports. A probe that predates this list has no "features"
// key in its health response, and refuses the fields it does not know.
func features() map[string]any {
	resolvers := make([]string, 0, len(probe.DNSResolvers))
	for name := range probe.DNSResolvers {
		resolvers = append(resolvers, name)
	}
	sort.Strings(resolvers)
	return map[string]any{
		"tls_details":   true,
		"dns_records":   probe.DNSRecords,
		"dns_resolvers": resolvers,
	}
}

func errorCode(status int) string {
	switch status {
	case 400:
		return "invalid_request"
	case 401:
		return "unauthorized"
	case 403:
		return "verification_required"
	case 404:
		return "unknown_route"
	case 405:
		return "method_not_allowed"
	case 429:
		return "busy"
	}
	return "error"
}

// problem normalizes the job and reports what is wrong with it, or "".
func (j *job) problem() string {
	j.Site = strings.ToLower(strings.TrimSpace(j.Site))
	j.Record = strings.ToUpper(strings.TrimSpace(j.Record))
	j.Resolver = strings.ToLower(strings.TrimSpace(j.Resolver))
	if j.Tool != "http" && j.Tool != "tls" && j.Tool != "tcp" && j.Tool != "icmp" && j.Tool != "dns" {
		return "tool must be http, tls, tcp, icmp or dns"
	}
	if len(j.Site) > 253 || !domain.MatchString(j.Site) || publicnet.LiteralProblem(j.Site) != "" {
		return "site must be a public domain name"
	}
	if j.Record != "" || j.Resolver != "" {
		if j.Tool != "dns" {
			return "record and resolver are only for the dns tool"
		}
		if j.Record == "" {
			j.Record = "A"
		}
		if j.Resolver == "" {
			j.Resolver = "cloudflare"
		}
		if !slices.Contains(probe.DNSRecords, j.Record) {
			return "record must be one of " + strings.Join(probe.DNSRecords, ", ")
		}
		if _, ok := probe.DNSResolvers[j.Resolver]; !ok {
			return "resolver must be cloudflare or google: custom nameservers are not available"
		}
	}
	return ""
}

// dnsDialer only connects to public addresses. A test replaces it to reach a local fake resolver.
var dnsDialer = func() *net.Dialer { return probe.PublicDialer(timeout) }

func (j job) typedDNS() bool { return j.Tool == "dns" && j.Record != "" }

// typedDNS asks the chosen public recursive resolver and reports what it said. A missing answer, a refusal or a
// resolver that cannot be reached is the measurement, and each has its own error code.
func typedDNS(ctx context.Context, j job) outcome {
	start := time.Now()
	res, err := probe.QueryDNS(ctx, dnsDialer(), probe.DNSResolvers[j.Resolver], j.Site, j.Record)
	out := outcome{Total: time.Since(start).Milliseconds()}
	if err != nil {
		out.Error = "resolver_unreachable"
		if ctx.Err() == context.DeadlineExceeded {
			out.Error = "timeout"
		}
		out.Details = map[string]any{"resolver": j.Resolver, "resolver_kind": "recursive", "record": j.Record}
		return out
	}
	out.Details = map[string]any{
		"resolver": res.Resolver, "resolver_kind": res.ResolverKind, "resolver_address": res.ResolverAddress,
		"record": res.Record, "rcode": res.RCode, "authoritative": res.Authoritative,
		"recursion_available": res.RecursionAvailable, "answers": res.Answers, "elapsed_ms": res.ElapsedMS,
	}
	switch {
	case res.RCode == "NXDOMAIN":
		out.Error = "nxdomain"
	case res.RCode != "NOERROR":
		out.Error = "resolver_" + strings.ToLower(res.RCode)
	case len(res.Answers) == 0:
		out.Error = "no_answer"
	default:
		out.OK = true
	}
	return out
}

type outcome struct {
	OK      bool           `json:"ok"`
	Total   int64          `json:"total_ms"`
	Error   string         `json:"error,omitempty"`
	Details map[string]any `json:"details,omitempty"`
}

func measure(ctx context.Context, j job) outcome {
	return measureWith(ctx, j, probe.Run)
}

func measureWith(ctx context.Context, j job, run func(context.Context, probe.Spec) probe.Result) outcome {
	start := time.Now()
	var result outcome
	if j.typedDNS() {
		return typedDNS(ctx, j)
	}
	if j.Tool == "dns" {
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, j.Site+".")
		if err == nil && len(ips) > 0 {
			answers := make([]string, 0, len(ips))
			for _, ip := range ips {
				if !publicnet.IsPublic(ip.IP) {
					answers = nil
					break
				}
				answers = append(answers, ip.IP.String())
			}
			if len(answers) > 0 {
				sort.Strings(answers)
				result.OK = true
				result.Details = map[string]any{"addresses": answers}
			}
		}
	} else {
		spec := probe.Spec{Kind: j.Tool, Target: j.Site + ":443", Public: true, Timeout: timeout}
		var timing phases
		switch j.Tool {
		case "tcp", "icmp":
			if !publicnet.IsPublic(net.ParseIP(j.destination)) {
				return outcome{Error: "verification_required"}
			}
			spec.Target = j.destination
			if j.Tool == "tcp" {
				spec.Target = net.JoinHostPort(j.destination, "443")
			} else {
				spec.Config = map[string]any{"count": 1}
			}
		case "http":
			spec.Target = "https://" + j.Site + "/"
			spec.Config = map[string]any{"follow_redirects": false}
			ctx = httptrace.WithClientTrace(ctx, timing.trace())
		}
		r := run(ctx, spec)
		result.OK = r.OK
		result.Details = r.Detail
		if j.Tool == "tcp" && r.OK {
			result.Details = map[string]any{"tcp_ms": r.LatencyMS, "port": 443}
		}
		if j.Tool == "icmp" && !r.OK {
			if r.Detail == nil {
				result.Error = "probe_unavailable"
			} else {
				result.Error = "no_reply"
			}
		}
		if j.Tool == "http" && r.Detail != nil {
			timing.add(r.Detail)
		}
	}
	result.Total = time.Since(start).Milliseconds()
	if !result.OK && result.Error == "" {
		result.Error = "check_failed"
		if ctx.Err() == context.DeadlineExceeded {
			result.Error = "timeout"
		}
	}
	return result
}

// The transport can race IPv4 and IPv6 attempts. Measure the first successful
// connection from the first attempt and guard callbacks that outlive the request.
type phases struct {
	mu                  sync.Mutex
	dns, tcp, handshake time.Time
	dnsMS, tcpMS, tlsMS int64
}

func (p *phases) trace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) { p.mu.Lock(); defer p.mu.Unlock(); p.dns = time.Now() },
		DNSDone: func(httptrace.DNSDoneInfo) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.dnsMS = time.Since(p.dns).Milliseconds()
		},
		ConnectStart: func(string, string) {
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.tcp.IsZero() {
				p.tcp = time.Now()
			}
		},
		ConnectDone: func(_, _ string, err error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			if err == nil && p.handshake.IsZero() {
				p.tcpMS = time.Since(p.tcp).Milliseconds()
			}
		},
		TLSHandshakeStart: func() { p.mu.Lock(); defer p.mu.Unlock(); p.handshake = time.Now() },
		TLSHandshakeDone: func(tls.ConnectionState, error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.tlsMS = time.Since(p.handshake).Milliseconds()
		},
	}
}
func (p *phases) add(details map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	details["dns_ms"] = p.dnsMS
	details["tcp_ms"] = p.tcpMS
	details["tls_ms"] = p.tlsMS
}
