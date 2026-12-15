package probe

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// fakeDNS answers on one UDP and one TCP port with whatever handler builds. A nil answer drops the query.
func fakeDNS(t *testing.T, handler func(q dnsmessage.Message, tcp bool) []byte) string {
	t.Helper()
	var pc net.PacketConn
	var ln net.Listener
	for attempt := 1; ; attempt++ {
		var err error
		pc, err = net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		// A free UDP port can already be in use by TCP.
		ln, err = net.Listen("tcp", pc.LocalAddr().String())
		if err == nil {
			break
		}
		pc.Close()
		if attempt >= 10 || !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { pc.Close(); ln.Close() })
	parse := func(b []byte) (dnsmessage.Message, bool) {
		var m dnsmessage.Message
		return m, m.Unpack(b) == nil && len(m.Questions) == 1
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if q, ok := parse(buf[:n]); ok {
				if out := handler(q, false); out != nil {
					_, _ = pc.WriteTo(out, from)
				}
			}
		}
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				var lb [2]byte
				if _, err := io.ReadFull(c, lb[:]); err != nil {
					return
				}
				b := make([]byte, binary.BigEndian.Uint16(lb[:]))
				if _, err := io.ReadFull(c, b); err != nil {
					return
				}
				if q, ok := parse(b); ok {
					if out := handler(q, true); out != nil {
						framed := make([]byte, 2+len(out))
						binary.BigEndian.PutUint16(framed, uint16(len(out)))
						copy(framed[2:], out)
						_, _ = c.Write(framed)
					}
				}
			}()
		}
	}()
	return pc.LocalAddr().String()
}

func reply(q dnsmessage.Message, rcode dnsmessage.RCode, answers ...dnsmessage.Resource) []byte {
	m := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: q.Header.ID, Response: true, RecursionDesired: true, RecursionAvailable: true, RCode: rcode},
		Questions: q.Questions, Answers: answers,
	}
	b, _ := m.Pack()
	return b
}

func rr(name string, t dnsmessage.Type, ttl uint32, body dnsmessage.ResourceBody) dnsmessage.Resource {
	return dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(name), Type: t, Class: dnsmessage.ClassINET, TTL: ttl}, Body: body}
}

func local(addrs ...string) DNSResolver {
	return DNSResolver{Name: "test", Kind: "recursive", Addrs: addrs}
}

func ask1(t *testing.T, res DNSResolver, record string) (DNSResult, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return QueryDNS(ctx, &net.Dialer{}, res, "example.test", record)
}

func TestTypedAnswersCarryTTLsRcodeAndResolverIdentity(t *testing.T) {
	addr := fakeDNS(t, func(q dnsmessage.Message, _ bool) []byte {
		n := "example.test."
		switch q.Questions[0].Type {
		case dnsmessage.TypeA:
			return reply(q, dnsmessage.RCodeSuccess,
				rr(n, dnsmessage.TypeCNAME, 60, &dnsmessage.CNAMEResource{CNAME: dnsmessage.MustNewName("edge.example.test.")}),
				rr("edge.example.test.", dnsmessage.TypeA, 300, &dnsmessage.AResource{A: [4]byte{192, 0, 2, 7}}))
		case dnsmessage.TypeAAAA:
			return reply(q, dnsmessage.RCodeSuccess, rr(n, dnsmessage.TypeAAAA, 120, &dnsmessage.AAAAResource{AAAA: [16]byte{0x20, 0x01, 0x0d, 0xb8, 15: 1}}))
		case dnsmessage.TypeMX:
			return reply(q, dnsmessage.RCodeSuccess, rr(n, dnsmessage.TypeMX, 3600, &dnsmessage.MXResource{Pref: 10, MX: dnsmessage.MustNewName("mail.example.test.")}))
		case dnsmessage.TypeNS:
			return reply(q, dnsmessage.RCodeSuccess, rr(n, dnsmessage.TypeNS, 86400, &dnsmessage.NSResource{NS: dnsmessage.MustNewName("ns1.example.test.")}))
		case dnsmessage.TypeTXT:
			return reply(q, dnsmessage.RCodeSuccess, rr(n, dnsmessage.TypeTXT, 30, &dnsmessage.TXTResource{TXT: []string{"v=spf1 ", "-all"}}))
		case dnsmessage.Type(257):
			return reply(q, dnsmessage.RCodeSuccess, rr(n, dnsmessage.Type(257), 900, &dnsmessage.UnknownResource{Type: 257, Data: append([]byte{0, 5}, []byte("issueletsencrypt.org")...)}))
		}
		return nil
	})
	want := map[string][]string{
		"A":    {"CNAME edge.example.test. 60", "A 192.0.2.7 300"},
		"AAAA": {"AAAA 2001:db8::1 120"},
		"MX":   {"MX 10 mail.example.test. 3600"},
		"NS":   {"NS ns1.example.test. 86400"},
		"TXT":  {"TXT v=spf1 -all 30"},
		"CAA":  {`CAA 0 issue "letsencrypt.org" 900`},
	}
	for rec, exp := range want {
		r, err := ask1(t, local(addr), strings.ToLower(rec))
		if err != nil {
			t.Fatalf("%s: %v", rec, err)
		}
		var got []string
		for _, a := range r.Answers {
			got = append(got, a.Type+" "+a.Data+" "+itoa(a.TTL))
		}
		if strings.Join(got, "|") != strings.Join(exp, "|") {
			t.Errorf("%s: got %v want %v", rec, got, exp)
		}
		if r.RCode != "NOERROR" || r.Resolver != "test" || r.ResolverKind != "recursive" || r.ResolverAddress != addr || r.Record != rec || !r.RecursionAvailable || r.Authoritative {
			t.Errorf("%s: metadata %+v", rec, r)
		}
	}
}

func itoa(n uint32) string { return strconv.FormatUint(uint64(n), 10) }

func TestMissingAnswersAreMeasurementsNotErrors(t *testing.T) {
	for name, code := range map[string]dnsmessage.RCode{"NXDOMAIN": dnsmessage.RCodeNameError, "SERVFAIL": dnsmessage.RCodeServerFailure, "REFUSED": dnsmessage.RCodeRefused, "NOERROR": dnsmessage.RCodeSuccess} {
		code := code
		addr := fakeDNS(t, func(q dnsmessage.Message, _ bool) []byte { return reply(q, code) })
		r, err := ask1(t, local(addr), "A")
		if err != nil || r.RCode != name || len(r.Answers) != 0 {
			t.Errorf("%s: %+v %v", name, r, err)
		}
	}
}

func TestATruncatedAnswerIsAskedAgainOverTCP(t *testing.T) {
	var sawUDP, sawTCP atomic.Bool
	addr := fakeDNS(t, func(q dnsmessage.Message, tcp bool) []byte {
		if !tcp {
			sawUDP.Store(true)
			m := dnsmessage.Message{Header: dnsmessage.Header{ID: q.Header.ID, Response: true, Truncated: true}, Questions: q.Questions}
			b, _ := m.Pack()
			return b
		}
		sawTCP.Store(true)
		return reply(q, dnsmessage.RCodeSuccess, rr("example.test.", dnsmessage.TypeTXT, 10, &dnsmessage.TXTResource{TXT: []string{"full answer"}}))
	})
	r, err := ask1(t, local(addr), "TXT")
	if err != nil || !sawUDP.Load() || !sawTCP.Load() || len(r.Answers) != 1 || r.Answers[0].Data != "full answer" || r.Truncated {
		t.Fatalf("%+v %v udp=%v tcp=%v", r, err, sawUDP.Load(), sawTCP.Load())
	}
}

// A reply that is not for this question is never accepted; the next address of the resolver is tried.
func TestRepliesThatDoNotMatchTheQuestionAreRefused(t *testing.T) {
	wrongID := fakeDNS(t, func(q dnsmessage.Message, _ bool) []byte {
		q.Header.ID++
		return reply(q, dnsmessage.RCodeSuccess, rr("example.test.", dnsmessage.TypeA, 1, &dnsmessage.AResource{A: [4]byte{6, 6, 6, 6}}))
	})
	wrongName := fakeDNS(t, func(q dnsmessage.Message, _ bool) []byte {
		q.Questions = []dnsmessage.Question{{Name: dnsmessage.MustNewName("other.test."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}}
		return reply(q, dnsmessage.RCodeSuccess, rr("other.test.", dnsmessage.TypeA, 1, &dnsmessage.AResource{A: [4]byte{6, 6, 6, 6}}))
	})
	wrongType := fakeDNS(t, func(q dnsmessage.Message, _ bool) []byte {
		q.Questions = []dnsmessage.Question{{Name: q.Questions[0].Name, Type: dnsmessage.TypeTXT, Class: dnsmessage.ClassINET}}
		return reply(q, dnsmessage.RCodeSuccess)
	})
	notResponse := fakeDNS(t, func(q dnsmessage.Message, _ bool) []byte {
		m := dnsmessage.Message{Header: dnsmessage.Header{ID: q.Header.ID}, Questions: q.Questions}
		b, _ := m.Pack()
		return b
	})
	garbage := fakeDNS(t, func(dnsmessage.Message, bool) []byte { return []byte{1, 2, 3} })
	good := fakeDNS(t, func(q dnsmessage.Message, _ bool) []byte {
		return reply(q, dnsmessage.RCodeSuccess, rr("example.test.", dnsmessage.TypeA, 5, &dnsmessage.AResource{A: [4]byte{192, 0, 2, 1}}))
	})
	for name, bad := range map[string]string{"id": wrongID, "name": wrongName, "type": wrongType, "not a response": notResponse, "garbage": garbage} {
		if r, err := ask1(t, local(bad), "A"); err == nil {
			t.Errorf("%s: accepted %+v", name, r)
		}
		r, err := ask1(t, local(bad, good), "A")
		if err != nil || r.ResolverAddress != good || len(r.Answers) != 1 || r.Answers[0].Data != "192.0.2.1" {
			t.Errorf("%s: fallback to the second address: %+v %v", name, r, err)
		}
	}
}

func TestHostileAnswerTextIsBoundedAndPrintable(t *testing.T) {
	var many []dnsmessage.Resource
	for i := 0; i < 200; i++ {
		many = append(many, rr("example.test.", dnsmessage.TypeA, 1, &dnsmessage.AResource{A: [4]byte{192, 0, 2, byte(i)}}))
	}
	addr := fakeDNS(t, func(q dnsmessage.Message, _ bool) []byte {
		if q.Questions[0].Type == dnsmessage.TypeA {
			return reply(q, dnsmessage.RCodeSuccess, many...)
		}
		return reply(q, dnsmessage.RCodeSuccess, rr("example.test.", dnsmessage.TypeTXT, 1, &dnsmessage.TXTResource{TXT: []string{"line1\nline2\x00\x1b[31m", strings.Repeat("x", 250), strings.Repeat("y", 250)}}))
	})
	r, err := ask1(t, local(addr), "A")
	if err != nil || len(r.Answers) != maxDNSAnswers {
		t.Fatalf("%d answers, %v", len(r.Answers), err)
	}
	r, err = ask1(t, local(addr), "TXT")
	if err != nil {
		t.Fatal(err)
	}
	d := r.Answers[0].Data
	if strings.ContainsAny(d, "\n\x00\x1b") || len([]rune(d)) > maxDNSData+1 || !strings.HasSuffix(d, "…") {
		t.Fatalf("%q", d)
	}
}

func TestBadQuestionsAndUnreachableResolvers(t *testing.T) {
	addr := fakeDNS(t, func(dnsmessage.Message, bool) []byte { return nil })
	if _, err := ask1(t, local(addr), "SOA"); err == nil || !strings.Contains(err.Error(), "unsupported record") {
		t.Fatalf("%v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := QueryDNS(ctx, &net.Dialer{}, local(addr), "bad name!", "A"); err == nil || !strings.Contains(err.Error(), "invalid name") {
		t.Fatalf("%v", err)
	}
	// Malformed names never reach the resolver at all.
	var asked atomic.Bool
	spy := fakeDNS(t, func(q dnsmessage.Message, _ bool) []byte { asked.Store(true); return reply(q, dnsmessage.RCodeSuccess) })
	for _, bad := range []string{strings.Repeat("a", 64) + ".test", "a..test", "", strings.Repeat("a.", 130) + "test", "sp ace.test", "new\nline.test"} {
		if _, err := QueryDNS(ctx, &net.Dialer{}, local(spy), bad, "A"); err == nil || !strings.Contains(err.Error(), "invalid name") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if asked.Load() {
		t.Fatal("a malformed name was sent to the resolver")
	}
	// A resolver that never answers costs the deadline, and is an error rather than an empty answer.
	start := time.Now()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel2()
	_, err := QueryDNS(ctx2, &net.Dialer{}, local(addr), "example.test", "A")
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	if !errors.Is(err, ErrDNSUnreachable) && !strings.Contains(err.Error(), "timeout") && !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("unexpected error %v", err)
	}
}

func TestPublicResolversAreRecursiveAndPublic(t *testing.T) {
	for name, r := range DNSResolvers {
		if r.Name != name || r.Kind != "recursive" || len(r.Addrs) < 2 {
			t.Errorf("%s: %+v", name, r)
		}
		for _, a := range r.Addrs {
			host, _, _ := net.SplitHostPort(a)
			if ip := net.ParseIP(host); ip == nil || publicControl("tcp", a, nil) != nil {
				t.Errorf("%s: %s is not a public address", name, a)
			}
		}
	}
	// The public dialer refuses a loopback resolver: a typed query cannot be pointed at the machine's own network.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := QueryDNS(ctx, PublicDialer(time.Second), local("127.0.0.1:53"), "example.test", "A"); err == nil || !strings.Contains(err.Error(), "public") {
		t.Fatalf("%v", err)
	}
}

func FuzzParseDNSReply(f *testing.F) {
	q := dnsmessage.Message{Header: dnsmessage.Header{ID: 7}, Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName("example.test."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}}}
	gm := dnsmessage.Message{Header: dnsmessage.Header{ID: 7, Response: true}, Questions: q.Questions,
		Answers: []dnsmessage.Resource{rr("example.test.", dnsmessage.TypeA, 1, &dnsmessage.AResource{A: [4]byte{1, 2, 3, 4}})}}
	good, _ := gm.Pack()
	f.Add(good)
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) { _, _ = parseReply(b, q) })
}
