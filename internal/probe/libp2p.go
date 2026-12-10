package probe

import (
	"context"
	"crypto/rand"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/peerstore"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/core/sec"
	"github.com/libp2p/go-libp2p/p2p/host/eventbus"
	"github.com/libp2p/go-libp2p/p2p/host/peerstore/pstoremem"
	"github.com/libp2p/go-libp2p/p2p/muxer/yamux"
	"github.com/libp2p/go-libp2p/p2p/net/swarm"
	"github.com/libp2p/go-libp2p/p2p/net/upgrader"
	"github.com/libp2p/go-libp2p/p2p/protocol/identify"
	"github.com/libp2p/go-libp2p/p2p/protocol/identify/pb"
	"github.com/libp2p/go-libp2p/p2p/security/noise"
	"github.com/libp2p/go-libp2p/p2p/transport/tcp"
	"github.com/libp2p/go-msgio/pbio"
	ma "github.com/multiformats/go-multiaddr"
	madns "github.com/multiformats/go-multiaddr-dns"
	mstream "github.com/multiformats/go-multistream"
)

// Limits that keep one check from turning into a scan.
const (
	libp2pMaxPeers      = 50
	libp2pParallel      = 8
	libp2pIdentifyBytes = 64 << 10
)

// runLibP2P resolves target (a hostname with a _dnsaddr record, or a multiaddr), dials every
// peer it lists over TCP + Noise + yamux, and asks each for its identify record. Config:
// min_up (peers that must answer; default every dialable peer), min_peers (peers the record
// must list), resolvers (DNS servers for the lookups).
//
// Only TCP is dialled. A peer that lists no TCP address is counted as "unsupported", not as down.
func runLibP2P(ctx context.Context, s Spec) Result {
	target := strings.TrimSpace(s.Target)
	if !strings.HasPrefix(target, "/") {
		target = "/dnsaddr/" + target
	}
	root, err := ma.NewMultiaddr(target)
	if err != nil {
		return Result{Error: "target is not a multiaddr or hostname"}
	}
	resolver, err := madns.NewResolver(madns.WithDefaultResolver(newResolver(cfgStrings(s.Config, "resolvers"))))
	if err != nil {
		return Result{Error: oneLine(err.Error())}
	}
	addrs, err := resolveAll(ctx, resolver, root)
	if err != nil {
		return Result{Error: oneLine("could not resolve " + s.Target + ": " + err.Error())}
	}
	peers := groupPeers(addrs)
	if len(peers) == 0 {
		return Result{Error: "no peers (addresses ending in /p2p/<id>) found at " + s.Target}
	}
	if len(peers) > libp2pMaxPeers {
		return Result{Error: fmt.Sprintf("%s lists %d peers; at most %d are checked", s.Target, len(peers), libp2pMaxPeers)}
	}

	sw, err := newDialer()
	if err != nil {
		return Result{Error: oneLine(err.Error())}
	}
	defer sw.Close()

	results := make([]peerResult, len(peers))
	sem := make(chan struct{}, libp2pParallel)
	var wg sync.WaitGroup
	for i := range peers {
		i := i
		results[i] = peerResult{ID: peers[i].ID.String(), Addrs: addrStrings(peers[i].Addrs)}
		if len(peers[i].Addrs) == 0 {
			results[i].Unsupported = true
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			t0 := time.Now()
			agent, err := dialIdentify(ctx, sw, peers[i])
			results[i].MS = int(time.Since(t0) / time.Millisecond)
			if err != nil {
				results[i].Error = oneLine(err.Error())
				return
			}
			results[i].OK, results[i].Agent = true, agent
		}()
	}
	wg.Wait()

	var up, down, unsupported, slowest int
	var downNames []string
	for _, r := range results {
		switch {
		case r.Unsupported:
			unsupported++
		case r.OK:
			up++
			if r.MS > slowest {
				slowest = r.MS
			}
		default:
			down++
			downNames = append(downNames, fmt.Sprintf("%s (%s)", shortID(r.ID), r.Error))
		}
	}
	sort.Strings(downNames)
	detail := map[string]any{"peers": len(peers), "up": up, "down": down, "unsupported": unsupported, "results": results}
	r := Result{LatencyMS: slowest, Detail: detail}

	dialable := up + down
	minUp := dialable
	if v, ok := s.Config["min_up"].(float64); ok {
		minUp = int(v)
	}
	switch {
	case dialable == 0:
		r.Error = fmt.Sprintf("none of the %d peers has a TCP address, which is all this check can dial", len(peers))
	case func() bool { v, ok := s.Config["min_peers"].(float64); return ok && float64(len(peers)) < v }():
		r.Error = fmt.Sprintf("%s lists %d peers, fewer than the %d expected", s.Target, len(peers), int(s.Config["min_peers"].(float64)))
	case up < minUp:
		r.Error = fmt.Sprintf("%d of %d peers answered, fewer than the %d required: %s", up, dialable, minUp, strings.Join(downNames, "; "))
	default:
		r.OK = true
	}
	return r
}

type peerResult struct {
	ID          string   `json:"id"`
	Addrs       []string `json:"addrs"`
	OK          bool     `json:"ok"`
	Unsupported bool     `json:"unsupported,omitempty"`
	MS          int      `json:"ms"`
	Agent       string   `json:"agent,omitempty"`
	Error       string   `json:"error,omitempty"`
}

func shortID(id string) string {
	if len(id) > 14 {
		return id[:6] + "…" + id[len(id)-6:]
	}
	return id
}

func addrStrings(as []ma.Multiaddr) []string {
	out := make([]string, 0, len(as))
	for _, a := range as {
		out = append(out, a.String())
	}
	return out
}

// groupPeers collects addresses by peer, keeping only the TCP ones a peer can be dialled on
// (the peer stays listed without them so it can be reported as unsupported).
func groupPeers(addrs []ma.Multiaddr) []peer.AddrInfo {
	by := map[peer.ID]*peer.AddrInfo{}
	var order []peer.ID
	for _, a := range addrs {
		info, err := peer.AddrInfoFromP2pAddr(a)
		if err != nil {
			continue // no /p2p/<id> part
		}
		p := by[info.ID]
		if p == nil {
			p = &peer.AddrInfo{ID: info.ID}
			by[info.ID] = p
			order = append(order, info.ID)
		}
		if isTCP(info.Addrs) {
			p.Addrs = append(p.Addrs, info.Addrs...)
		}
	}
	sort.Slice(order, func(i, j int) bool { return order[i] < order[j] })
	out := make([]peer.AddrInfo, 0, len(order))
	for _, id := range order {
		out = append(out, *by[id])
	}
	return out
}

func isTCP(as []ma.Multiaddr) bool {
	for _, a := range as {
		if _, err := a.ValueForProtocol(ma.P_TCP); err != nil {
			return false
		}
		if _, err := a.ValueForProtocol(ma.P_WS); err == nil {
			return false
		}
		if _, err := a.ValueForProtocol(ma.P_WSS); err == nil {
			return false
		}
		if _, err := a.ValueForProtocol(ma.P_TLS); err == nil {
			return false
		}
	}
	return len(as) > 0
}

// newDialer is a swarm that can only dial: a throwaway identity, TCP, Noise, yamux, and no
// listener, resource manager or relay. It is built from the lower layers rather than the
// all-in-one constructor, which links a resource manager that shells out to read memory size.
func newDialer() (*swarm.Swarm, error) {
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		return nil, err
	}
	id, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		return nil, err
	}
	ps, err := pstoremem.NewPeerstore()
	if err != nil {
		return nil, err
	}
	muxers := []upgrader.StreamMuxer{{ID: yamux.ID, Muxer: yamux.DefaultTransport}}
	nz, err := noise.New(noise.ID, priv, muxers)
	if err != nil {
		return nil, err
	}
	rm := &network.NullResourceManager{}
	up, err := upgrader.New([]sec.SecureTransport{nz}, muxers, nil, rm, nil)
	if err != nil {
		return nil, err
	}
	tr, err := tcp.NewTCPTransport(up, rm, nil)
	if err != nil {
		return nil, err
	}
	sw, err := swarm.NewSwarm(id, ps, eventbus.NewBus(), swarm.WithResourceManager(rm), swarm.WithDialTimeout(15*time.Second))
	if err != nil {
		return nil, err
	}
	if err := sw.AddTransport(tr); err != nil {
		sw.Close()
		return nil, err
	}
	return sw, nil
}

// dialIdentify connects to the peer (the handshake proves it holds the key for its id) and reads
// its identify message, returning the agent version it reports.
func dialIdentify(ctx context.Context, sw *swarm.Swarm, p peer.AddrInfo) (string, error) {
	sw.Peerstore().AddAddrs(p.ID, p.Addrs, peerstore.TempAddrTTL)
	st, err := sw.NewStream(ctx, p.ID)
	if err != nil {
		return "", err
	}
	defer st.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = st.SetDeadline(dl)
	}
	if err := mstream.SelectProtoOrFail(protocol.ID(identify.ID), st); err != nil {
		return "", fmt.Errorf("connected, but identify failed: %w", err)
	}
	var msg pb.Identify
	if err := pbio.NewDelimitedReader(st, libp2pIdentifyBytes).ReadMsg(&msg); err != nil {
		return "", fmt.Errorf("connected, but identify failed: %w", err)
	}
	return msg.GetAgentVersion(), nil
}

// Bounds on recursive _dnsaddr lookups, so a loop or a huge tree cannot keep a check busy.
const (
	libp2pMaxDepth    = 4
	libp2pMaxResolved = 500
	libp2pMaxLookups  = 40
)

// resolveAll resolves root and follows any /dnsaddr entries it returns (a list often points at
// other lists), up to a few levels. madns itself resolves one level at a time.
func resolveAll(ctx context.Context, r *madns.Resolver, root ma.Multiaddr) ([]ma.Multiaddr, error) {
	var out []ma.Multiaddr
	seen := map[string]bool{}
	level := []ma.Multiaddr{root}
	lookups := 0
	for depth := 0; len(level) > 0; depth++ {
		var next []ma.Multiaddr
		for _, a := range level {
			if k := a.String(); seen[k] {
				continue
			} else {
				seen[k] = true
			}
			if !madns.Matches(a) {
				out = append(out, a)
				continue
			}
			if depth >= libp2pMaxDepth {
				return nil, fmt.Errorf("lists nest more than %d levels deep", libp2pMaxDepth)
			}
			if lookups++; lookups > libp2pMaxLookups {
				return nil, fmt.Errorf("needs more than %d lookups", libp2pMaxLookups)
			}
			got, err := r.Resolve(ctx, a)
			if err != nil {
				if depth == 0 {
					return nil, err
				}
				continue // a broken sub-list is a missing peer set, not a reason to hide the rest
			}
			for _, g := range got {
				if g.Equal(a) {
					out = append(out, g) // resolves to itself: leave it
				} else {
					next = append(next, g)
				}
			}
		}
		if len(out)+len(next) > libp2pMaxResolved {
			return nil, fmt.Errorf("resolves to more than %d addresses", libp2pMaxResolved)
		}
		level = next
	}
	return out, nil
}
