package agentsrv_test

import (
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/agentpb"
	"github.com/openduty/openduty/internal/agentsrv"
	"google.golang.org/grpc"
)

// tcpLB is a minimal TCP load balancer: each new connection goes to the next
// live backend. Stopping a backend closes its connections through the LB too.
type tcpLB struct {
	l      net.Listener
	mu     sync.Mutex
	addrs  []string
	down   []bool
	conns  [][]net.Conn
	next   int
	served [2]atomic.Int64
}

func newLB(t *testing.T, addrs ...string) *tcpLB {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	lb := &tcpLB{l: l, addrs: addrs, down: make([]bool, len(addrs)), conns: make([][]net.Conn, len(addrs))}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go lb.handle(c)
		}
	}()
	return lb
}

func (lb *tcpLB) handle(c net.Conn) {
	lb.mu.Lock()
	var idx = -1
	for i := 0; i < len(lb.addrs); i++ {
		k := (lb.next + i) % len(lb.addrs)
		if !lb.down[k] {
			idx = k
			lb.next = k + 1
			break
		}
	}
	lb.mu.Unlock()
	if idx < 0 {
		c.Close()
		return
	}
	b, err := net.DialTimeout("tcp", lb.addrs[idx], time.Second)
	if err != nil {
		c.Close()
		return
	}
	lb.mu.Lock()
	lb.conns[idx] = append(lb.conns[idx], c, b)
	lb.mu.Unlock()
	if idx < 2 {
		lb.served[idx].Add(1)
	}
	go func() { io.Copy(b, c); b.Close() }()
	go func() { io.Copy(c, b); c.Close() }()
}

// kill marks a backend down and cuts its live connections.
func (lb *tcpLB) kill(i int) {
	lb.mu.Lock()
	lb.down[i] = true
	cs := lb.conns[i]
	lb.conns[i] = nil
	lb.mu.Unlock()
	for _, c := range cs {
		c.Close()
	}
}

// Failover: an agent talking to a load-balanced pair of core replicas keeps
// working when the replica it is connected to dies. It reconnects (the session
// token lives in Postgres, so the other replica accepts it) with no operator action.
func TestAgentReconnectsTransparentlyWhenItsCoreReplicaDies(t *testing.T) {
	e := setup(t)
	mk := func() (*grpc.Server, string) {
		lis, _ := net.Listen("tcp", "127.0.0.1:0")
		gs := grpc.NewServer()
		agentpb.RegisterAgentServer(gs, &agentsrv.Server{Store: e.store, Raiser: e.engine.Raiser(), PollEvery: 200 * time.Millisecond})
		go gs.Serve(lis)
		t.Cleanup(gs.Stop)
		return gs, lis.Addr().String()
	}
	gsA, addrA := mk()
	_, addrB := mk()
	lb := newLB(t, addrA, addrB)
	e.addr = lb.l.Addr().String() // agents dial the load balancer, never a replica

	c := e.addCheck("ha", "tcp", lb.l.Addr().String(), `{}`, 1) // a target that is always up
	e.startAgent(t.TempDir(), `{}`, nil, nil)
	eventually(t, 10*time.Second, "agent streaming through the LB", func() bool {
		return e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid AND NOT replayed`, c) >= 3
	})
	first := lb.served[0].Load() + lb.served[1].Load()
	if first == 0 {
		t.Fatal("agent did not go through the LB")
	}
	connected := 0
	if lb.served[1].Load() > 0 {
		connected = 1
	}
	before := e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid`, c)

	// Kill the replica the agent is on (and the other one is the survivor).
	if connected == 0 {
		gsA.Stop()
	}
	lb.kill(connected)
	eventually(t, 25*time.Second, "results flowing again via the other replica", func() bool {
		return e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid`, c) >= before+4
	})
	if lb.served[1-connected].Load() == 0 {
		t.Fatal("agent did not fail over to the other replica")
	}
	// No action was needed and nothing was raised: the agent is not revoked, not stale, and no incident exists.
	if e.q(`SELECT count(*) FROM agent WHERE state = 'active'`) != 1 {
		t.Fatal("agent no longer active")
	}
	if n := e.openIncidents(); n != 0 {
		t.Fatalf("failover raised %d incidents", n)
	}
	_ = context.Background
}
