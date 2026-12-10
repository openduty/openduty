package probe

import (
	"crypto/rand"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
)

// node starts a real libp2p peer listening on a local TCP port.
func node(t *testing.T, agent string) host.Host {
	t.Helper()
	h, err := libp2p.New(libp2p.ListenAddrStrings("/ip4/127.0.0.1/tcp/0"), libp2p.UserAgent(agent), libp2p.DisableRelay())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	return h
}

// tcpAddr is the peer's dialable address, as a bootstrap list would publish it.
func tcpAddr(t *testing.T, h host.Host) string {
	t.Helper()
	for _, a := range h.Addrs() {
		if _, err := a.ValueForProtocol(ma.P_TCP); err == nil && strings.HasPrefix(a.String(), "/ip4/127.0.0.1/") {
			return a.String() + "/p2p/" + h.ID().String()
		}
	}
	t.Fatal("no tcp address")
	return ""
}

func randomID(t *testing.T) peer.ID {
	t.Helper()
	k, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id, err := peer.IDFromPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// dnsaddr publishes addresses at _dnsaddr.boot.test and returns the check's target and resolver config.
func dnsaddr(t *testing.T, addrs ...string) (string, []any) {
	recs := make([]string, len(addrs))
	for i, a := range addrs {
		recs[i] = "dnsaddr=" + a
	}
	return "boot.test", []any{txtServer(t, map[string][]string{"_dnsaddr.boot.test": recs})}
}

func p2pRun(target string, timeout time.Duration, cfg map[string]any) Result {
	return run("libp2p", target, timeout, cfg)
}

func TestLibP2PSinglePeerByMultiaddr(t *testing.T) {
	a := node(t, "celestia-node/1.2.3")
	r := p2pRun(tcpAddr(t, a), 5*time.Second, nil)
	if !r.OK || r.Detail["up"] != 1 || r.Detail["down"] != 0 {
		t.Fatalf("%+v", r)
	}
	res := r.Detail["results"].([]peerResult)
	if res[0].Agent != "celestia-node/1.2.3" || res[0].ID != a.ID().String() || !res[0].OK {
		t.Fatalf("identify record not read: %+v", res[0])
	}
}

func TestLibP2PListedInADNSAddrRecord(t *testing.T) {
	a, b, c := node(t, "a"), node(t, "b"), node(t, "c")
	target, resolvers := dnsaddr(t, tcpAddr(t, a), tcpAddr(t, b), tcpAddr(t, c))
	cfg := map[string]any{"resolvers": resolvers}
	if r := p2pRun(target, 8*time.Second, cfg); !r.OK || r.Detail["peers"] != 3 || r.Detail["up"] != 3 {
		t.Fatalf("%+v", r)
	}

	// One goes away. By default every peer must answer, and the one that did not is named.
	b.Close()
	r := p2pRun(target, 8*time.Second, cfg)
	if r.OK || r.Detail["up"] != 2 || r.Detail["down"] != 1 || !strings.Contains(r.Error, "2 of 3 peers answered") || !strings.Contains(r.Error, shortID(b.ID().String())) {
		t.Fatalf("a dead peer was not reported: %+v", r)
	}
	// min_up lets an operator tolerate some loss.
	cfg["min_up"] = 2.0
	if r := p2pRun(target, 8*time.Second, cfg); !r.OK {
		t.Fatalf("2 of 3 should satisfy min_up 2: %+v", r)
	}
	cfg["min_up"] = 3.0
	if r := p2pRun(target, 8*time.Second, cfg); r.OK {
		t.Fatalf("2 of 3 satisfied min_up 3")
	}
}

func TestLibP2PPeerCountFloor(t *testing.T) {
	a, b := node(t, "a"), node(t, "b")
	target, resolvers := dnsaddr(t, tcpAddr(t, a), tcpAddr(t, b))
	if r := p2pRun(target, 5*time.Second, map[string]any{"resolvers": resolvers, "min_peers": 2.0}); !r.OK {
		t.Fatalf("%+v", r)
	}
	// The list shrank below what is expected, though every listed peer is fine.
	r := p2pRun(target, 5*time.Second, map[string]any{"resolvers": resolvers, "min_peers": 3.0})
	if r.OK || !strings.Contains(r.Error, "lists 2 peers, fewer than the 3 expected") {
		t.Fatalf("%+v", r)
	}
}

func TestLibP2PAddressForTheWrongPeerFails(t *testing.T) {
	a, b := node(t, "a"), node(t, "b")
	// a's address, labelled with b's identity: someone else answering at that address.
	forged := strings.Split(tcpAddr(t, a), "/p2p/")[0] + "/p2p/" + b.ID().String()
	r := p2pRun(forged, 5*time.Second, nil)
	if r.OK || r.Detail["down"] != 1 {
		t.Fatalf("an impostor passed: %+v", r)
	}
}

func TestLibP2PNonTCPPeersAreUnsupportedNotDown(t *testing.T) {
	a := node(t, "a")
	quicOnly := "/ip4/127.0.0.1/udp/4001/quic-v1/p2p/" + randomID(t).String()
	wss := "/ip4/127.0.0.1/tcp/443/tls/ws/p2p/" + randomID(t).String()
	target, resolvers := dnsaddr(t, tcpAddr(t, a), quicOnly, wss)
	r := p2pRun(target, 5*time.Second, map[string]any{"resolvers": resolvers})
	if !r.OK || r.Detail["up"] != 1 || r.Detail["down"] != 0 || r.Detail["unsupported"] != 2 || r.Detail["peers"] != 3 {
		t.Fatalf("%+v", r)
	}
	// Nothing this check can dial is a failure, not a vacuous pass.
	target, resolvers = dnsaddr(t, quicOnly, wss)
	if r := p2pRun(target, 5*time.Second, map[string]any{"resolvers": resolvers}); r.OK || !strings.Contains(r.Error, "TCP address") {
		t.Fatalf("%+v", r)
	}
}

func TestLibP2PTargetProblems(t *testing.T) {
	a := node(t, "a")
	// Resolvable name with nothing usable in it.
	target, resolvers := dnsaddr(t, "/ip4/127.0.0.1/tcp/4001") // no /p2p/ id
	if r := p2pRun(target, 3*time.Second, map[string]any{"resolvers": resolvers}); r.OK || !strings.Contains(r.Error, "no peers") {
		t.Fatalf("%+v", r)
	}
	// A name with no record at all.
	if r := p2pRun("absent.test", 3*time.Second, map[string]any{"resolvers": resolvers}); r.OK || !strings.Contains(r.Error, "could not resolve") {
		t.Fatalf("%+v", r)
	}
	if r := p2pRun("/not/a/multiaddr", 3*time.Second, nil); r.OK || !strings.Contains(r.Error, "not a multiaddr") {
		t.Fatalf("%+v", r)
	}
	// Too many peers is refused rather than scanned. They sit under sub-names, which also
	// exercises recursive _dnsaddr lookups.
	recs := map[string][]string{}
	var top []string
	for g := 0; g < 5; g++ {
		name := fmt.Sprintf("s%d.boot.test", g)
		top = append(top, "dnsaddr=/dnsaddr/"+name)
		for i := 0; i < 11; i++ {
			recs["_dnsaddr."+name] = append(recs["_dnsaddr."+name], fmt.Sprintf("dnsaddr=/ip4/127.0.0.1/tcp/%d/p2p/%s", 4000+g*11+i, randomID(t)))
		}
	}
	recs["_dnsaddr.boot.test"] = top
	if r := p2pRun("boot.test", 3*time.Second, map[string]any{"resolvers": []any{txtServer(t, recs)}}); r.OK || !strings.Contains(r.Error, "55 peers; at most 50") {
		t.Fatalf("%+v", r)
	}
	_ = a
}

func TestLibP2PSilentAndWrongProtocolPeersFailQuickly(t *testing.T) {
	// Accepts the connection and says nothing.
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	// Answers with something that is not libp2p.
	junk, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer junk.Close()
	go func() {
		for {
			c, err := junk.Accept()
			if err != nil {
				return
			}
			c.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
			c.Close()
		}
	}()
	for name, l := range map[string]net.Listener{"silent": silent, "junk": junk} {
		addr := fmt.Sprintf("/ip4/127.0.0.1/tcp/%d/p2p/%s", l.Addr().(*net.TCPAddr).Port, randomID(t))
		start := time.Now()
		r := p2pRun(addr, 1500*time.Millisecond, nil)
		if r.OK || time.Since(start) > 4*time.Second {
			t.Errorf("%s: ok=%v after %v: %+v", name, r.OK, time.Since(start), r)
		}
	}
}

func TestLibP2PPeerGrouping(t *testing.T) {
	id1, id2 := randomID(t).String(), randomID(t).String()
	mk := func(s string) ma.Multiaddr { return ma.StringCast(s) }
	got := groupPeers([]ma.Multiaddr{
		mk("/ip4/1.1.1.1/tcp/1/p2p/" + id1), mk("/ip6/::1/tcp/1/p2p/" + id1), mk("/ip4/1.1.1.1/udp/1/quic-v1/p2p/" + id1),
		mk("/ip4/2.2.2.2/tcp/443/wss/p2p/" + id2), mk("/ip4/9.9.9.9/tcp/1"), // no peer id: dropped
	})
	if len(got) != 2 {
		t.Fatalf("%v", got)
	}
	if got[0].ID >= got[1].ID {
		t.Fatalf("peers are not in a stable order: %v", got)
	}
	for _, p := range got {
		switch p.ID.String() {
		case id1:
			if len(p.Addrs) != 2 {
				t.Errorf("a peer keeps all its tcp addresses and none of the others: %v", p.Addrs)
			}
		case id2:
			if len(p.Addrs) != 0 {
				t.Errorf("a websocket-only peer is not dialable: %v", p.Addrs)
			}
		}
	}
}

func TestLibP2PNestedListsLoopsAndLimits(t *testing.T) {
	a := node(t, "a")
	good := tcpAddr(t, a)
	// A list that points at itself and at a second list; the second also points back.
	recs := map[string][]string{
		"_dnsaddr.boot.test": {"dnsaddr=/dnsaddr/boot.test", "dnsaddr=/dnsaddr/two.test", "dnsaddr=/dnsaddr/gone.test"},
		"_dnsaddr.two.test":  {"dnsaddr=/dnsaddr/boot.test", "dnsaddr=" + good},
	}
	cfg := map[string]any{"resolvers": []any{txtServer(t, recs)}}
	r := p2pRun("boot.test", 5*time.Second, cfg)
	if !r.OK || r.Detail["peers"] != 1 {
		t.Fatalf("a loop, or a list that no longer exists, hid the working peer: %+v", r)
	}
	// Chains deeper than the limit are refused.
	chain := map[string][]string{}
	for i := 0; i < 8; i++ {
		chain[fmt.Sprintf("_dnsaddr.l%d.test", i)] = []string{fmt.Sprintf("dnsaddr=/dnsaddr/l%d.test", i+1)}
	}
	chain["_dnsaddr.l8.test"] = []string{"dnsaddr=" + good}
	if r := p2pRun("l0.test", 5*time.Second, map[string]any{"resolvers": []any{txtServer(t, chain)}}); r.OK || !strings.Contains(r.Error, "levels deep") {
		t.Fatalf("%+v", r)
	}
	// A wide tree of lists runs into the lookup cap (5 groups of 9 lists: 51 lookups).
	wide := map[string][]string{}
	var top []string
	for g := 0; g < 5; g++ {
		group := fmt.Sprintf("g%d.test", g)
		top = append(top, "dnsaddr=/dnsaddr/"+group)
		for i := 0; i < 9; i++ {
			leaf := fmt.Sprintf("w%d-%d.test", g, i)
			wide["_dnsaddr."+group] = append(wide["_dnsaddr."+group], "dnsaddr=/dnsaddr/"+leaf)
			wide["_dnsaddr."+leaf] = []string{"dnsaddr=" + good}
		}
	}
	wide["_dnsaddr.boot.test"] = top
	if r := p2pRun("boot.test", 5*time.Second, map[string]any{"resolvers": []any{txtServer(t, wide)}}); r.OK || !strings.Contains(r.Error, "lookups") {
		t.Fatalf("%+v", r)
	}
}

// Websocket and TLS-wrapped addresses ride on TCP but need other transports than the one this
// check has, so each spelling must be recognised on its own.
func TestLibP2PTransportsItCannotDial(t *testing.T) {
	id := randomID(t).String()
	for _, a := range []string{"/ip4/1.1.1.1/tcp/80/ws", "/ip4/1.1.1.1/tcp/443/wss", "/ip4/1.1.1.1/tcp/443/tls/ws", "/ip4/1.1.1.1/tcp/443/tls"} {
		m, err := ma.NewMultiaddr(a)
		if err != nil {
			t.Fatalf("%s: %v", a, err)
		}
		if isTCP([]ma.Multiaddr{m}) {
			t.Errorf("%s was taken for plain TCP", a)
		}
	}
	for _, a := range []string{"/ip4/1.1.1.1/tcp/4001", "/ip6/::1/tcp/4001", "/dns4/x.test/tcp/4001"} {
		if !isTCP([]ma.Multiaddr{ma.StringCast(a)}) {
			t.Errorf("%s is plain TCP", a)
		}
	}
	_ = id
}
