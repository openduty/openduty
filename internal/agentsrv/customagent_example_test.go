package agentsrv_test

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/openduty/openduty/examples/custom-agent/banner"
	"github.com/openduty/openduty/internal/agentpb"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/tenancy"
)

// TestExampleCustomAgentRunsACustomKindEndToEnd runs examples/custom-agent against a real core: the agent enrols,
// declares "banner" and a check of the kind is validated against that declaration, assigned to it, run and reported.
func TestExampleCustomAgentRunsACustomKindEndToEnd(t *testing.T) {
	e := setup(t)
	greeting := "220 hello ready"
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				fmt.Fprintf(c, "%s\n", greeting)
			}()
		}
	}()

	resp, err := agentpb.NewAgentClient(e.conn()).Enroll(context.Background(), &agentpb.EnrollRequest{EnrolmentToken: e.enrolmentToken(`{"site":"lab"}`), ProtocolMinor: banner.ProtocolMinor, Name: "banner"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = banner.Run(ctx, e.conn(), resp.SessionToken, nil) }()

	eventually(t, 10*time.Second, "core stores the kind the agent declared", func() bool {
		return e.q(`SELECT count(*) FROM agent_kind WHERE name = 'banner'`) == 1
	})
	// The same validation the API applies: a bad option is refused, a good one accepted.
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		ds, err := checks.DeclarationsFor(ctx, tx, "custom:banner", map[string]string{"site": "lab"})
		if err != nil || len(ds) != 1 {
			t.Fatalf("declarations %v %v", ds, err)
		}
		if err := ds[0].ValidateAgainst(map[string]any{"expect": "220", "read_timeout_ms": 5.0}); err == nil {
			t.Error("a read timeout below the declared minimum must be refused")
		}
		return ds[0].ValidateAgainst(map[string]any{"expect": "220"})
	})
	c := e.addCustomCheck("custom:banner", l.Addr().String(), `{"expect":"220"}`, `{"site":"lab"}`)
	eventually(t, 10*time.Second, "the agent runs the custom check and reports ok", func() bool {
		return e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid AND ok`, c) >= 1
	})
	if n := e.q(`SELECT count(*) FROM check_result WHERE check_id = $1::uuid AND NOT ok`, c); n != 0 {
		t.Fatalf("%d failures while the banner was right", n)
	}
}
