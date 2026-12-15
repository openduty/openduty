package probe

import (
	"context"
	crand "crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// Typed DNS queries for regional comparisons. Unlike the system resolver, this asks one named public recursive
// resolver for one record type and reports the answer set with its TTLs and the response code, so the same question
// can be put to the same resolver from several places and the results compared.
//
// Only recursive resolvers are asked. Their answers are labelled as such (a recursive resolver's answer is its view,
// possibly cached; it is not the authoritative answer), and the authoritative-answer flag is reported as the
// resolver sent it. Custom nameservers stay on the existing lookup until they get the same validation and limits.

// DNSRecords are the record types a typed query can ask for.
var DNSRecords = []string{"A", "AAAA", "CNAME", "TXT", "MX", "NS", "CAA"}

// DNSResolver is a public recursive resolver a typed query may use.
type DNSResolver struct {
	Name  string
	Kind  string   // always "recursive"
	Addrs []string // host:port, tried in order
}

// DNSResolvers are the resolvers offered, by name.
var DNSResolvers = map[string]DNSResolver{
	"cloudflare": {Name: "cloudflare", Kind: "recursive", Addrs: []string{"1.1.1.1:53", "1.0.0.1:53"}},
	"google":     {Name: "google", Kind: "recursive", Addrs: []string{"8.8.8.8:53", "8.8.4.4:53"}},
}

// DNSAnswer is one resource record from the answer section.
type DNSAnswer struct {
	Name string `json:"name"`
	Type string `json:"type"`
	TTL  uint32 `json:"ttl"`
	Data string `json:"data"`
}

// DNSResult is what a resolver said.
type DNSResult struct {
	Resolver           string      `json:"resolver"`
	ResolverKind       string      `json:"resolver_kind"`
	ResolverAddress    string      `json:"resolver_address"`
	Record             string      `json:"record"`
	RCode              string      `json:"rcode"`
	Authoritative      bool        `json:"authoritative"`
	RecursionAvailable bool        `json:"recursion_available"`
	Truncated          bool        `json:"truncated"`
	Answers            []DNSAnswer `json:"answers"`
	ElapsedMS          int64       `json:"elapsed_ms"`
}

const (
	maxDNSAnswers = 64
	maxDNSData    = 500
	maxDNSMessage = 64 << 10
)

var dnsTypes = map[string]dnsmessage.Type{
	"A": dnsmessage.TypeA, "AAAA": dnsmessage.TypeAAAA, "CNAME": dnsmessage.TypeCNAME, "TXT": dnsmessage.TypeTXT,
	"MX": dnsmessage.TypeMX, "NS": dnsmessage.TypeNS, "CAA": dnsmessage.Type(257),
}

// ErrDNSUnreachable means no address of the resolver answered.
var ErrDNSUnreachable = errors.New("the resolver did not answer")

// QueryDNS asks resolver for one record type of name. d is the dialer to use: a probe that serves the public must
// pass one that only connects to public addresses.
func QueryDNS(ctx context.Context, d *net.Dialer, res DNSResolver, name, record string) (DNSResult, error) {
	qt, ok := dnsTypes[strings.ToUpper(record)]
	if !ok {
		return DNSResult{}, fmt.Errorf("unsupported record type %q", record)
	}
	if !validDNSName(name) {
		return DNSResult{}, errors.New("invalid name")
	}
	n, err := dnsmessage.NewName(strings.TrimSuffix(name, ".") + ".")
	if err != nil {
		return DNSResult{}, fmt.Errorf("invalid name: %w", err)
	}
	var id [2]byte
	if _, err := crand.Read(id[:]); err != nil {
		return DNSResult{}, err
	}
	msg := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: binary.BigEndian.Uint16(id[:]), RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: n, Type: qt, Class: dnsmessage.ClassINET}},
	}
	wire, err := msg.Pack()
	if err != nil {
		return DNSResult{}, err
	}
	start := time.Now()
	var last error = ErrDNSUnreachable
	for _, addr := range res.Addrs {
		if ctx.Err() != nil {
			break
		}
		r, err := ask(ctx, d, addr, wire, msg)
		if err == nil {
			return finish(r, res, addr, record, start), nil
		}
		last = err
	}
	return DNSResult{}, last
}

// ask puts the question to one address: over UDP first, then over TCP if the answer did not fit in a datagram.
func ask(ctx context.Context, d *net.Dialer, addr string, wire []byte, query dnsmessage.Message) (DNSResult, error) {
	reply, err := exchange(ctx, d, "udp", addr, wire)
	if err != nil {
		return DNSResult{}, err
	}
	r, err := parseReply(reply, query)
	if err != nil || !r.Truncated {
		return r, err
	}
	if reply, err = exchange(ctx, d, "tcp", addr, wire); err != nil {
		return DNSResult{}, err
	}
	return parseReply(reply, query)
}

func finish(r DNSResult, res DNSResolver, addr, record string, start time.Time) DNSResult {
	r.Resolver, r.ResolverKind, r.ResolverAddress = res.Name, res.Kind, addr
	r.Record = strings.ToUpper(record)
	r.ElapsedMS = time.Since(start).Milliseconds()
	return r
}

func exchange(ctx context.Context, d *net.Dialer, network, addr string, wire []byte) ([]byte, error) {
	conn, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	if network == "tcp" {
		framed := make([]byte, 2+len(wire))
		binary.BigEndian.PutUint16(framed, uint16(len(wire)))
		copy(framed[2:], wire)
		if _, err := conn.Write(framed); err != nil {
			return nil, err
		}
		var lb [2]byte
		if _, err := io.ReadFull(conn, lb[:]); err != nil {
			return nil, err
		}
		n := int(binary.BigEndian.Uint16(lb[:]))
		if n == 0 || n > maxDNSMessage {
			return nil, errors.New("the resolver sent an invalid message length")
		}
		buf := make([]byte, n)
		_, err := io.ReadFull(conn, buf)
		return buf, err
	}
	if _, err := conn.Write(wire); err != nil {
		return nil, err
	}
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	return buf[:n], err
}

// parseReply checks that the reply answers this question and turns it into a result. Everything in it is text from
// outside: it is bounded and made printable.
func parseReply(reply []byte, query dnsmessage.Message) (DNSResult, error) {
	var p dnsmessage.Parser
	h, err := p.Start(reply)
	if err != nil {
		return DNSResult{}, fmt.Errorf("unreadable reply: %w", err)
	}
	if !h.Response || h.ID != query.Header.ID {
		return DNSResult{}, errors.New("the reply does not match the question")
	}
	q, err := p.Question()
	if err != nil || q.Type != query.Questions[0].Type || q.Class != query.Questions[0].Class ||
		!strings.EqualFold(q.Name.String(), query.Questions[0].Name.String()) {
		return DNSResult{}, errors.New("the reply does not match the question")
	}
	if err := p.SkipAllQuestions(); err != nil {
		return DNSResult{}, fmt.Errorf("unreadable reply: %w", err)
	}
	out := DNSResult{RCode: rcodeName(h.RCode), Authoritative: h.Authoritative, RecursionAvailable: h.RecursionAvailable, Truncated: h.Truncated, Answers: []DNSAnswer{}}
	for len(out.Answers) < maxDNSAnswers {
		ah, err := p.AnswerHeader()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			break
		}
		if err != nil {
			return DNSResult{}, fmt.Errorf("unreadable reply: %w", err)
		}
		data, err := answerData(&p, ah)
		if err != nil {
			return DNSResult{}, fmt.Errorf("unreadable reply: %w", err)
		}
		out.Answers = append(out.Answers, DNSAnswer{Name: printable(ah.Name.String(), 253), Type: typeName(ah.Type), TTL: ah.TTL, Data: printable(data, maxDNSData)})
	}
	return out, nil
}

func answerData(p *dnsmessage.Parser, h dnsmessage.ResourceHeader) (string, error) {
	switch h.Type {
	case dnsmessage.TypeA:
		r, err := p.AResource()
		return net.IP(r.A[:]).String(), err
	case dnsmessage.TypeAAAA:
		r, err := p.AAAAResource()
		return net.IP(r.AAAA[:]).String(), err
	case dnsmessage.TypeCNAME:
		r, err := p.CNAMEResource()
		return r.CNAME.String(), err
	case dnsmessage.TypeNS:
		r, err := p.NSResource()
		return r.NS.String(), err
	case dnsmessage.TypeMX:
		r, err := p.MXResource()
		return fmt.Sprintf("%d %s", r.Pref, r.MX.String()), err
	case dnsmessage.TypeTXT:
		r, err := p.TXTResource()
		return strings.Join(r.TXT, ""), err // the strings of one record are one value
	case dnsmessage.Type(257):
		r, err := p.UnknownResource()
		if err != nil {
			return "", err
		}
		return caaData(r.Data), nil
	}
	return "", p.SkipAnswer()
}

// caaData renders a CAA record's data: flags, tag and value.
func caaData(b []byte) string {
	if len(b) < 2 || int(b[1])+2 > len(b) {
		return "(malformed)"
	}
	tagLen := int(b[1])
	return fmt.Sprintf("%d %s %q", b[0], b[2:2+tagLen], b[2+tagLen:])
}

func rcodeName(r dnsmessage.RCode) string {
	switch r {
	case dnsmessage.RCodeSuccess:
		return "NOERROR"
	case dnsmessage.RCodeFormatError:
		return "FORMERR"
	case dnsmessage.RCodeServerFailure:
		return "SERVFAIL"
	case dnsmessage.RCodeNameError:
		return "NXDOMAIN"
	case dnsmessage.RCodeNotImplemented:
		return "NOTIMP"
	case dnsmessage.RCodeRefused:
		return "REFUSED"
	}
	return fmt.Sprintf("RCODE%d", r)
}

func typeName(t dnsmessage.Type) string {
	for k, v := range dnsTypes {
		if v == t {
			return k
		}
	}
	return fmt.Sprintf("TYPE%d", uint16(t))
}

// printable keeps outside text to one short line of printable characters.
func printable(s string, max int) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= max {
			b.WriteString("…")
			break
		}
		if r < 0x20 || r == 0x7f {
			r = '�'
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// PublicDialer is a dialer that only connects to public internet addresses, for probes that serve the public.
func PublicDialer(timeout time.Duration) *net.Dialer {
	d := dialerFor(Spec{Public: true})
	d.Timeout = timeout
	return d
}

// validDNSName accepts a host name of letters, digits, hyphens and underscores (service records use them) in labels
// of 1 to 63 characters, 253 in all. dnsmessage only checks the total length, so the rest is checked here.
func validDNSName(name string) bool {
	name = strings.TrimSuffix(name, ".")
	if name == "" || len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}
