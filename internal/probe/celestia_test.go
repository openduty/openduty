package probe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/check"
)

const consensus = "A6AE5A4868BE44FF6BBA721467406E75F641C698"

func TestCelestiaLive(t *testing.T) {
	if os.Getenv("OPENDUTY_TEST_CELESTIA") != "1" {
		t.Skip("opt in to public mainnet reads")
	}
	for _, s := range []Spec{{Kind: "celestia_node", Target: "https://celestia-mainnet-rpc.itrocket.net"}, {Kind: "celestia_validator", Target: consensus, Config: map[string]any{"missed_window_limit": 10000}}} {
		s.Public = true
		r := Run(context.Background(), s)
		t.Log(s.Kind, r.Detail, r.Error)
		if !r.OK {
			t.Fail()
		}
	}
}

func TestCelestiaChecks(t *testing.T) {
	_, bech, err := check.CelestiaAddress(consensus)
	if err != nil {
		t.Fatal(err)
	}
	height := int64(200)
	flag := 1
	var signedFrom int64
	chain := "celestia"
	commitChain := "celestia"
	lag := 0
	catching := false
	stale := false
	jail := false
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status", "/node/status":
			h := height
			sync := false
			if strings.HasPrefix(r.URL.Path, "/node") {
				h -= int64(lag)
				sync = catching
			}
			now := time.Now()
			if stale {
				now = now.Add(-time.Minute * 5)
			}
			fmt.Fprintf(w, `{"result":{"node_info":{"network":%q},"sync_info":{"latest_block_height":"%d","latest_block_time":%q,"catching_up":%t}}}`, chain, h, now.UTC().Format(time.RFC3339), sync)
		case "/cosmos/base/tendermint/v1beta1/node_info":
			fmt.Fprintf(w, `{"default_node_info":{"network":%q}}`, chain)
		case "/validators":
			fmt.Fprintf(w, `{"result":{"block_height":%q,"total":"1","validators":[{"address":%q}]}}`, r.URL.Query().Get("height"), consensus)
		case "/cosmos/slashing/v1beta1/signing_infos/" + bech:
			fmt.Fprintf(w, `{"val_signing_info":{"address":%q,"missed_blocks_counter":"2","tombstoned":%t,"jailed_until":"1970-01-01T00:00:00Z"}}`, bech, jail)
		case "/":
			var jobs []struct{ ID int64 }
			if json.NewDecoder(r.Body).Decode(&jobs) != nil {
				http.Error(w, "bad batch", 400)
				return
			}
			var out []json.RawMessage
			addr := consensus
			if flag == 1 {
				addr = ""
			}
			for i := len(jobs) - 1; i >= 0; i-- {
				h := jobs[i].ID
				flag, addr := flag, addr
				if signedFrom > 0 && h >= signedFrom {
					flag, addr = 2, consensus
				}
				out = append(out, json.RawMessage(fmt.Sprintf(`{"id":%d,"result":{"canonical":true,"signed_header":{"header":{"height":"%d","chain_id":%q},"commit":{"height":"%d","signatures":[{"validator_address":%q,"block_id_flag":%d,"signature":"sig"}]}}}}`, h, h, commitChain, h, addr, flag)))
			}
			json.NewEncoder(w).Encode(out)
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(handler)
	defer srv.Close()
	t.Setenv("OPENDUTY_CELESTIA_RPC", srv.URL)
	t.Setenv("OPENDUTY_CELESTIA_REST", srv.URL)
	s := Spec{Kind: "celestia_validator", Target: bech, Signing: &SigningWindow{}, Config: map[string]any{"missed_window_limit": 10}}
	expect := func(msg string) {
		t.Helper()
		r := Run(context.Background(), s)
		if r.OK != (msg == "") || !strings.Contains(r.Error, msg) {
			t.Fatalf("want %q got %+v", msg, r)
		}
	}
	expect("missed 5")
	expect("missed 5")
	flag = 2
	height += 2
	expect("awaiting three")
	height++
	expect("")
	flag = 1
	height += 6
	signedFrom = height - 1
	expect("awaiting three")
	height += 2
	expect("")
	signedFrom = 0
	flag = 3
	height += 30
	expect("")
	height += 30
	expect("")
	height += 30
	expect("of the last 100")
	flag = 2
	height += 41
	expect("")
	jail = true
	expect("tombstoned")
	jail = false
	s.Config["missed_window_limit"] = 2
	expect("slashing window")
	chain = "wrong"
	expect("invalid Celestia")
	chain = "celestia"
	stale = true
	expect("reference stalled")
	stale = false
	s.Public = true
	expect("unreachable")
	s = Spec{Kind: "celestia_node", Target: srv.URL}
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/node" + r.URL.Path
		handler.ServeHTTP(w, r)
	}))
	defer node.Close()
	s.Target = node.URL
	expect("")
	lag = 15
	expect("15 blocks behind")
	lag = 0
	catching = true
	expect("catching up: true")

	chain = "cosmoshub-4"
	t.Setenv("OPENDUTY_COSMOS_REST", "")
	t.Setenv("OPENDUTY_COSMOS_RPC", srv.URL)
	s = Spec{Kind: "cosmos_validator", Target: consensus, Signing: &SigningWindow{}}
	expect("invalid canonical commit")
	if s.Signing.height != 0 {
		t.Fatal("wrong-chain commit advanced window")
	}
	commitChain = chain
	stale = true
	if r := Run(context.Background(), s); r.Detail["stale"] != true || r.Detail["observation_error"] != true || s.Signing.height != 0 {
		t.Fatalf("stale: %+v", r)
	}
	stale = false
	wrong := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"result":{"node_info":{"network":"celestia"},"sync_info":{"latest_block_height":"456","latest_block_time":%q,"catching_up":false}}}`, time.Now().UTC().Format(time.RFC3339))
	}))
	defer wrong.Close()
	t.Setenv("OPENDUTY_COSMOS_RPC", wrong.URL+","+srv.URL)
	if r := Run(context.Background(), s); !r.OK || r.Detail["reference_failures"] != 1 || r.Detail["votes"] != "SSSSS" || r.Detail["chain"] != chain {
		t.Fatalf("failover: %+v", r)
	}
	s.Signing = nil
	s.Target = strings.Repeat("0", 40)
	if r := Run(context.Background(), s); r.OK || r.Detail["missing"] != true || r.Detail["missed_blocks"] != 0 || r.Detail["observation_error"] != nil {
		t.Fatalf("missing: %+v", r)
	}

}
