package main

import (
	"context"
	"crypto/tls"
	"net"
	"net/http/httptrace"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/openduty/openduty/internal/probe"
	"github.com/openduty/openduty/internal/publicnet"
)

var domain = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

func (j *job) normalize() bool {
	j.Site = strings.ToLower(strings.TrimSpace(j.Site))
	return (j.Tool == "http" || j.Tool == "tls" || j.Tool == "dns") && len(j.Site) <= 253 && domain.MatchString(j.Site) && publicnet.LiteralProblem(j.Site) == ""
}

type outcome struct {
	OK      bool           `json:"ok"`
	Total   int64          `json:"total_ms"`
	Error   string         `json:"error,omitempty"`
	Details map[string]any `json:"details,omitempty"`
}

func measure(ctx context.Context, j job) outcome {
	start := time.Now()
	var result outcome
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
		if j.Tool == "http" {
			spec.Target = "https://" + j.Site + "/"
			spec.Config = map[string]any{"follow_redirects": false}
			ctx = httptrace.WithClientTrace(ctx, timing.trace())
		}
		r := probe.Run(ctx, spec)
		result.OK = r.OK
		result.Details = r.Detail
		if j.Tool == "http" && r.Detail != nil {
			timing.add(r.Detail)
		}
	}
	result.Total = time.Since(start).Milliseconds()
	if !result.OK {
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
