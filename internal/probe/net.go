package probe

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/ocsp"
)

// runTCP is the documented answer to "where is ping?": ICMP needs raw sockets
// and privileges the agent deliberately does not have.
func runTCP(ctx context.Context, s Spec) Result {
	start := time.Now()
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", s.Target)
	if err != nil {
		return Result{Error: oneLine(err.Error())}
	}
	c.Close()
	return Result{OK: true, LatencyMS: int(time.Since(start) / time.Millisecond)}
}

// runTLS: config server_name, warn_days (fail when fewer days remain).
func runTLS(ctx context.Context, s Spec) Result {
	host, _, err := net.SplitHostPort(s.Target)
	if err != nil {
		return Result{Error: "target must be host:port"}
	}
	name := cfgString(s.Config, "server_name", host)
	start := time.Now()
	d := tls.Dialer{NetDialer: &net.Dialer{}, Config: &tls.Config{ServerName: name, InsecureSkipVerify: true}}
	conn, err := d.DialContext(ctx, "tcp", s.Target)
	if err != nil {
		return Result{Error: oneLine(err.Error())}
	}
	defer conn.Close()
	st := conn.(*tls.Conn).ConnectionState()
	lat := int(time.Since(start) / time.Millisecond)
	if len(st.PeerCertificates) == 0 {
		return Result{LatencyMS: lat, Error: "no certificate presented"}
	}
	leaf := st.PeerCertificates[0]
	inter := x509.NewCertPool()
	for _, c := range st.PeerCertificates[1:] {
		inter.AddCert(c)
	}
	opts := x509.VerifyOptions{DNSName: name, Intermediates: inter, CurrentTime: time.Now()}
	if pemRoots := cfgString(s.Config, "ca_pem", ""); pemRoots != "" { // private CA
		pool := x509.NewCertPool()
		if pool.AppendCertsFromPEM([]byte(pemRoots)) {
			opts.Roots = pool
		}
	}
	_, verr := leaf.Verify(opts)
	days := time.Until(leaf.NotAfter).Hours() / 24
	detail := map[string]any{
		"not_after": leaf.NotAfter.UTC().Format(time.RFC3339), "days_left": int(days), "issuer": leaf.Issuer.CommonName,
		"subject": leaf.Subject.CommonName, "san": leaf.DNSNames,
		"self_signed": leaf.Issuer.String() == leaf.Subject.String() && leaf.CheckSignatureFrom(leaf) == nil,
		"chain_len":   len(st.PeerCertificates), "tls_version": tlsVersion(st.Version),
	}
	r := Result{LatencyMS: lat, Detail: detail}
	// A stapled OCSP response saying "revoked" fails the check. (We do not fetch
	// OCSP ourselves: that would be a call to a third party per check.)
	if len(st.OCSPResponse) > 0 && len(st.PeerCertificates) > 1 {
		if resp, err := ocsp.ParseResponseForCert(st.OCSPResponse, leaf, st.PeerCertificates[1]); err == nil {
			detail["ocsp"] = map[int]string{ocsp.Good: "good", ocsp.Revoked: "revoked", ocsp.Unknown: "unknown"}[resp.Status]
			if resp.Status == ocsp.Revoked {
				r.Error = "certificate is revoked (stapled OCSP)"
				return r
			}
		}
	}
	switch {
	case verr != nil:
		r.Error = oneLine("certificate verification failed: " + verr.Error())
	case time.Now().After(leaf.NotAfter):
		r.Error = "certificate expired"
	case cfgInt(s.Config, "warn_days", 0) > 0 && days < float64(cfgInt(s.Config, "warn_days", 0)):
		r.Error = fmt.Sprintf("certificate expires in %d days", int(days))
	default:
		r.OK = true
	}
	return r
}

func tlsVersion(v uint16) string {
	switch v {
	case tls.VersionTLS13:
		return "1.3"
	case tls.VersionTLS12:
		return "1.2"
	}
	return fmt.Sprintf("0x%x", v)
}

// runDNS: config resolvers (explicit list; required in practice), record
// (A|AAAA|CNAME|MX|TXT|NS, default A), baseline (normalized answer string).
// SOA is not available through the standard library resolver.
func runDNS(ctx context.Context, s Spec) Result {
	rec := strings.ToUpper(cfgString(s.Config, "record", "A"))
	resolvers := cfgStrings(s.Config, "resolvers")
	r := &net.Resolver{PreferGo: true}
	if len(resolvers) > 0 {
		var i int
		r.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
			var last error
			for k := 0; k < len(resolvers); k++ {
				addr := resolvers[(i+k)%len(resolvers)]
				if _, _, err := net.SplitHostPort(addr); err != nil {
					addr = net.JoinHostPort(addr, "53")
				}
				c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				if err == nil {
					return c, nil
				}
				last = err
			}
			return nil, last
		}
	}
	start := time.Now()
	var answers []string
	var err error
	switch rec {
	case "A", "AAAA":
		var ips []string
		ips, err = r.LookupHost(ctx, s.Target)
		for _, ip := range ips {
			p := net.ParseIP(ip)
			if p == nil {
				continue
			}
			if (rec == "A") == (p.To4() != nil) {
				answers = append(answers, p.String())
			}
		}
	case "CNAME":
		var c string
		c, err = r.LookupCNAME(ctx, s.Target)
		answers = []string{strings.ToLower(c)}
	case "MX":
		var mx []*net.MX
		mx, err = r.LookupMX(ctx, s.Target)
		for _, m := range mx {
			answers = append(answers, fmt.Sprintf("%d %s", m.Pref, strings.ToLower(m.Host)))
		}
	case "TXT":
		answers, err = r.LookupTXT(ctx, s.Target)
	case "NS":
		var ns []*net.NS
		ns, err = r.LookupNS(ctx, s.Target)
		for _, n := range ns {
			answers = append(answers, strings.ToLower(n.Host))
		}
	default:
		return Result{Error: "unsupported record type " + rec}
	}
	lat := int(time.Since(start) / time.Millisecond)
	if err != nil {
		return Result{LatencyMS: lat, Error: oneLine(err.Error())}
	}
	sort.Strings(answers) // a normalized set: order never matters
	norm := strings.Join(answers, ",")
	res := Result{LatencyMS: lat, Detail: map[string]any{"answers": norm, "record": rec}}
	if len(answers) == 0 {
		res.Error = "no answers"
		return res
	}
	if base := cfgString(s.Config, "baseline", ""); base != "" && base != norm {
		res.Error = oneLine(fmt.Sprintf("answer set changed: expected %q, got %q", base, norm))
		return res
	}
	res.OK = true
	return res
}
