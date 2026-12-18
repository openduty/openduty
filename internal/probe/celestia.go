package probe

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/check"
)

const mainnetRPC = "https://public-endpoint.celestia-mainnet.quiknode.pro"

type celestiaClient struct {
	chain, label, env string
	ctx               context.Context
	client            http.Client
}

func (c celestiaClient) get(base, path string, out any) error {
	req, err := http.NewRequestWithContext(c.ctx, "GET", strings.TrimSuffix(base, "/")+path, nil)
	if err != nil {
		return fmt.Errorf("invalid RPC origin")
	}
	return c.read(req, out)
}
func (c celestiaClient) read(req *http.Request, out any) error {
	res, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("RPC unreachable")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("RPC HTTP %d", res.StatusCode)
	}
	const limit = 512 << 10
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(b) > limit || json.Unmarshal(b, out) != nil {
		return fmt.Errorf("invalid or oversized RPC response")
	}
	return nil
}

type syncInfo struct {
	Height   int64     `json:"latest_block_height,string"`
	Time     time.Time `json:"latest_block_time"`
	Catching *bool     `json:"catching_up"`
}

func (c celestiaClient) status(base string) (syncInfo, error) {
	var r struct {
		Result struct {
			Node struct{ Network string } `json:"node_info"`
			Sync syncInfo                 `json:"sync_info"`
		}
	}
	if err := c.get(base, "/status", &r); err != nil {
		return syncInfo{}, err
	}
	v := r.Result.Sync
	if r.Result.Node.Network != c.chain || v.Height < 2 || v.Catching == nil || v.Time.IsZero() || time.Until(v.Time) > 30*time.Second {
		return syncInfo{}, fmt.Errorf("invalid %s mainnet status", c.label)
	}
	return v, nil
}

type vote struct {
	Address   string `json:"validator_address"`
	Flag      int    `json:"block_id_flag"`
	Signature string
}

type commitResponse struct {
	ID     int64
	Result struct {
		Canonical bool
		Header    struct {
			Header struct {
				Chain  string `json:"chain_id"`
				Height int64  `json:"height,string"`
			}
			Commit struct {
				Height     int64 `json:"height,string"`
				Signatures []vote
			}
		} `json:"signed_header"`
	}
}

func (c celestiaClient) vote(base, addr string, h int64, r commitResponse) (byte, error) {
	sh := r.Result.Header
	votes := sh.Commit.Signatures
	if !r.Result.Canonical || sh.Header.Chain != c.chain || sh.Header.Height != h || sh.Commit.Height != h || len(votes) == 0 {
		return 0, fmt.Errorf("invalid canonical commit at %d", h)
	}
	for _, v := range votes {
		if strings.EqualFold(v.Address, addr) {
			if v.Signature == "" || v.Flag != 2 && v.Flag != 3 {
				return 0, fmt.Errorf("invalid precommit at %d", h)
			}
			if v.Flag == 3 {
				return 'N', nil
			}
			return 'S', nil
		}
	}
	// Absent votes have no address. Match the validator's slot at this height.
	for offset := 0; offset < len(votes) && offset < 500; offset += 100 {
		var set struct {
			Result struct {
				Height     int64 `json:"block_height,string"`
				Total      int   `json:"total,string"`
				Validators []struct{ Address string }
			}
		}
		if err := c.get(base, fmt.Sprintf("/validators?height=%d&per_page=100&page=%d", h, offset/100+1), &set); err != nil {
			return 0, err
		}
		vals := set.Result.Validators
		if set.Result.Height != h || set.Result.Total != len(votes) || len(vals) != min(100, len(votes)-offset) || len(votes) > 500 {
			return 0, fmt.Errorf("incomplete validator set at %d", h)
		}
		for i, v := range vals {
			if _, err := hex.DecodeString(v.Address); err != nil || len(v.Address) != 40 {
				return 0, fmt.Errorf("invalid validator address at %d", h)
			}
			if strings.EqualFold(v.Address, addr) {
				if votes[offset+i].Flag != 1 || votes[offset+i].Address != "" {
					return 0, fmt.Errorf("inconsistent validator slot at %d", h)
				}
				return 'M', nil
			}
		}
	}
	return 'I', nil
}

// A scheduler owns one window per assignment. A gap resets the sample rather
// than treating unobserved heights as missed votes.
type SigningWindow struct {
	height  int64
	votes   string
	failing bool
}

func (w *SigningWindow) update(c celestiaClient, base, addr string, tip int64, limit int) error {
	if tip < w.height {
		return fmt.Errorf("reference height regressed")
	}
	if tip == w.height {
		return nil
	}
	first := w.height + 1
	history := w.votes
	if w.height == 0 || tip-w.height > 40 {
		first = max(1, tip-int64(max(limit, 3))+1)
		history = ""
	}
	failing := w.failing
	missing := strings.Repeat("M", limit)
	// Ten commits per request keeps the response below the RPC read limit.
	for low := first; low <= tip; low += 10 {
		high := min(tip, low+9)
		batch := make([]map[string]any, 0, 10)
		for h := low; h <= high; h++ {
			batch = append(batch, map[string]any{"jsonrpc": "2.0", "id": h, "method": "commit", "params": map[string]string{"height": fmt.Sprint(h)}})
		}
		buf, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(c.ctx, "POST", strings.TrimSuffix(base, "/")+"/", bytes.NewReader(buf))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		var responses []commitResponse
		if err := c.read(req, &responses); err != nil {
			return err
		}
		if len(responses) != len(batch) {
			return fmt.Errorf("incomplete commit batch")
		}
		votes := make([]byte, len(batch))
		for _, r := range responses {
			if r.ID < low || r.ID > high || votes[r.ID-low] != 0 {
				return fmt.Errorf("unexpected commit height")
			}
			v, err := c.vote(base, addr, r.ID, r)
			if err != nil {
				return err
			}
			votes[r.ID-low] = v
		}
		start := len(history)
		history += string(votes)
		for i := start; i < len(history); i++ {
			if history[i] == 'I' || strings.HasSuffix(history[:i+1], missing) {
				failing = true
			} else if strings.HasSuffix(history[:i+1], "SSS") {
				failing = false
			}
		}
	}
	// Only current active-set participation contributes to the rolling rate.
	if i := strings.LastIndexByte(history, 'I'); i >= 0 && i < len(history)-1 {
		history = history[i+1:]
	}
	w.failing = failing
	w.votes = history[max(0, len(history)-100):]
	w.height = tip
	return nil
}

func runCelestia(ctx context.Context, s Spec) Result {
	t := &http.Transport{DialContext: dialerFor(s).DialContext}
	defer t.CloseIdleConnections()
	c := celestiaClient{chain: "celestia", label: "Celestia", env: "OPENDUTY_CELESTIA", client: http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if s.Kind == "cosmos_validator" {
		c.chain, c.label, c.env = "cosmoshub-4", "Cosmos Hub", "OPENDUTY_COSMOS"
	}
	origins := os.Getenv(c.env + "_RPC")
	if origins == "" && c.chain == "celestia" {
		origins = mainnetRPC
	}
	bases := strings.Split(origins, ",")
	var result Result
	failures := 0
	for i, base := range bases {
		deadline, _ := ctx.Deadline()
		attempt, cancel := context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(bases)-i))
		c.ctx = attempt
		result = c.observe(s, strings.TrimSpace(base))
		cancel()
		if result.Detail["observation_error"] != true {
			break
		}
		failures++
	}
	if failures > 0 {
		result.Detail["reference_failures"] = failures
	}
	return result
}

func (c celestiaClient) observe(s Spec, base string) Result {
	d := map[string]any{"chain": c.chain, "jailed": nil}
	fail := func(format string, args ...any) Result {
		return Result{Error: c.label + " " + fmt.Sprintf(format, args...), Detail: d}
	}
	unknown := func(format string, args ...any) Result { d["observation_error"] = true; return fail(format, args...) }
	if check.CelestiaNode(base) != nil {
		return unknown("invalid reference RPC configuration")
	}
	maxAge := cfgInt(s.Config, "max_age_seconds", 60)
	ref, err := c.status(base)
	if err != nil {
		return unknown("reference: %v", err)
	}
	d["network_height"] = ref.Height
	if *ref.Catching || time.Since(ref.Time) > time.Duration(maxAge)*time.Second {
		d["stale"] = true
		return unknown("network or reference stalled at %d", ref.Height)
	}
	if s.Kind == "celestia_node" {
		if err := check.CelestiaNode(s.Target); err != nil {
			return fail("%v", err)
		}
		node, err := c.status(s.Target)
		if err != nil {
			return fail("node: %v", err)
		}
		lag := max(int64(0), ref.Height-node.Height)
		age := max(0, int(time.Since(node.Time).Seconds()))
		d["height"], d["lag"], d["age_seconds"], d["catching_up"] = node.Height, lag, age, *node.Catching
		if age >= maxAge || lag >= int64(cfgInt(s.Config, "max_lag", 15)) || *node.Catching {
			return fail("node at %d, %d blocks behind, head age %ds, catching up: %t", node.Height, lag, age, *node.Catching)
		}
		if n := cfgInt(s.Config, "min_peers", 0); n > 0 {
			var peers struct {
				Result struct {
					Count *int `json:"n_peers,string"`
				}
			}
			if c.get(s.Target, "/net_info", &peers) != nil || peers.Result.Count == nil {
				return fail("peer count unavailable")
			}
			d["peers"] = *peers.Result.Count
			if *peers.Result.Count < n {
				return fail("node has %d peers, needs %d", *peers.Result.Count, n)
			}
		}
		return Result{OK: true, Detail: d}
	}
	addr, cons, err := check.ValidatorAddress(s.Kind, s.Target)
	if err != nil {
		return fail("%v", err)
	}
	limit := cfgInt(s.Config, "missed_blocks", 5)
	if limit < 1 || limit > 20 {
		return fail("invalid missed block threshold")
	}
	w := s.Signing
	if w == nil {
		w = &SigningWindow{}
	}
	next := *w
	if err := next.update(c, base, addr, ref.Height-1, limit); err != nil {
		return unknown("signing observation: %v", err)
	}
	budget := cfgInt(s.Config, "missed_window_limit", 0)
	rest := os.Getenv(c.env + "_REST")
	if rest == "" && budget > 0 && c.chain == "celestia" {
		rest = mainnetRPC
	}
	if rest != "" {
		var info struct {
			Signing struct {
				Address    string
				Missed     *int      `json:"missed_blocks_counter,string"`
				Until      time.Time `json:"jailed_until"`
				Tombstoned *bool
			} `json:"val_signing_info"`
		}
		var node struct {
			Info struct{ Network string } `json:"default_node_info"`
		}
		if check.CelestiaNode(rest) != nil || c.get(rest, "/cosmos/base/tendermint/v1beta1/node_info", &node) != nil || node.Info.Network != c.chain {
			return unknown("signing info unavailable")
		}
		if c.get(rest, "/cosmos/slashing/v1beta1/signing_infos/"+cons, &info) != nil || info.Signing.Address != cons || info.Signing.Missed == nil || *info.Signing.Missed < 0 || info.Signing.Until.IsZero() || info.Signing.Tombstoned == nil {
			return unknown("signing info unavailable")
		}
		d["window_missed"] = *info.Signing.Missed
		d["jailed"] = *info.Signing.Tombstoned || info.Signing.Until.After(time.Now())
	} else if budget > 0 {
		return unknown("signing info unavailable")
	}
	*w = next
	misses := len(w.votes) - len(strings.TrimRight(w.votes, "M"))
	signed := strings.Count(w.votes, "S")
	d["votes"], d["missed"], d["signed"], d["height"] = w.votes, misses, signed, w.height
	d["window_size"], d["missed_blocks"] = len(w.votes), strings.Count(w.votes, "M")
	if i := strings.LastIndexByte(w.votes, 'S'); i >= 0 {
		d["last_signed"] = w.height - int64(len(w.votes)-1-i)
	}
	if strings.HasSuffix(w.votes, "I") {
		d["missing"] = true
		return fail("validator outside active set at %d", w.height)
	}
	if misses >= limit {
		return fail("validator missed %d consecutive commits through height %d", misses, w.height)
	}
	if w.failing {
		return fail("validator awaiting three consecutive signed commits at %d", w.height)
	}
	if len(w.votes) == 100 && signed < cfgInt(s.Config, "min_signed_percent", 95) {
		return fail("validator signed %d of the last 100 blocks", signed)
	}
	if d["jailed"] == true {
		return fail("validator tombstoned or in jail period")
	}
	if missed, ok := d["window_missed"].(int); ok && budget > 0 && missed >= budget {
		return fail("slashing window: %d missed blocks", missed)
	}
	return Result{OK: true, Detail: d}
}
