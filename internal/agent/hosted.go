package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
)

// Hosted runs one location of an operator's shared pool. It does not hold one identity: it holds one per
// customer organization that turned the location on, each an ordinary agent of that organization, with its
// own state directory, result buffer and stream. A customer's checks therefore reach only that customer's
// agent, and their results are written under that customer alone. Every probe is public-only.
//
// It learns who to serve from core, with the location's own token: a list of organizations, and for each new
// one a single-use enrolment. Nothing it is told can make it do more than run the checks of those
// organizations from this location.
type Hosted struct {
	API      string // base URL of core's HTTP API, e.g. https://app.openduty.com
	Token    string // this location's token
	Location string // its slug, used for log lines only: core decides what the token means
	Conn     grpc.ClientConnInterface
	Dir      string // state root: one directory per organization inside it
	Version  string
	BufMax   int
	// SyncEvery is how often the list of organizations is refreshed (default 30s).
	SyncEvery time.Duration
	HTTP      *http.Client
	Log       *slog.Logger
	// IntervalOverride is for tests.
	IntervalOverride time.Duration
	FlushEvery       time.Duration

	mu      sync.Mutex
	tenants map[string]*tenant
}

type tenant struct {
	cancel context.CancelFunc
	done   chan struct{}
	drop   atomic.Bool // the organization is no longer served: delete its state when stopping
}

var orgIDRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (h *Hosted) log() *slog.Logger {
	if h.Log != nil {
		return h.Log
	}
	return slog.Default()
}

func (h *Hosted) client() *http.Client {
	if h.HTTP != nil {
		return h.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// Run blocks until ctx is cancelled.
func (h *Hosted) Run(ctx context.Context) error {
	if h.SyncEvery <= 0 {
		h.SyncEvery = 30 * time.Second
	}
	h.mu.Lock()
	h.tenants = map[string]*tenant{}
	h.mu.Unlock()
	defer h.stopAll()
	for {
		if err := h.Sync(ctx); err != nil && ctx.Err() == nil {
			h.log().Warn("hosted sync failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(h.SyncEvery):
		}
	}
}

func (h *Hosted) stopAll() {
	h.mu.Lock()
	ts := h.tenants
	h.tenants = map[string]*tenant{}
	h.mu.Unlock()
	for _, t := range ts {
		t.cancel()
	}
	for _, t := range ts {
		<-t.done
	}
}

// Sync asks core who to serve and starts or stops tenants to match.
func (h *Hosted) Sync(ctx context.Context) error {
	var resp struct {
		Tenants []string `json:"tenants"`
	}
	if err := h.call(ctx, http.MethodGet, "/hosted/v1/tenants", &resp); err != nil {
		return err
	}
	want := map[string]bool{}
	for _, o := range resp.Tenants {
		if !orgIDRE.MatchString(o) { // never build a path from something core did not send as an id
			h.log().Warn("ignoring a malformed organization id from core")
			continue
		}
		want[o] = true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for org, t := range h.tenants {
		select {
		case <-t.done: // finished (revoked, or stopped as unwanted): forget it, so a wanted one starts afresh below
			delete(h.tenants, org)
			continue
		default:
		}
		if !want[org] {
			t.drop.Store(true)
			t.cancel()
		}
	}
	for org := range want {
		if _, exists := h.tenants[org]; exists { // running, or still stopping: not before it has finished
			continue
		}
		tctx, cancel := context.WithCancel(ctx)
		t := &tenant{cancel: cancel, done: make(chan struct{})}
		h.tenants[org] = t
		go func(org string) {
			defer close(t.done)
			if err := h.serve(tctx, org, t); err != nil && tctx.Err() == nil {
				h.log().Warn("hosted tenant stopped", "org", org, "err", err)
			}
		}(org)
	}
	return nil
}

// Serving reports which organizations are being served (for tests and status).
func (h *Hosted) Serving() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for o, t := range h.tenants {
		select {
		case <-t.done:
		default:
			out = append(out, o)
		}
	}
	return out
}

// forget removes the state of an organization that is no longer served.
func (h *Hosted) forget(org string) { _ = os.RemoveAll(filepath.Join(h.Dir, org)) }

// serve runs the agent of one organization until it is cancelled or revoked.
func (h *Hosted) serve(ctx context.Context, org string, t *tenant) error {
	dir := filepath.Join(h.Dir, org)
	st, err := LoadState(dir)
	if err != nil {
		return err
	}
	if st.Session == "" {
		var resp struct {
			Token string `json:"enrolment_token"`
			Name  string `json:"name"`
		}
		if err := h.call(ctx, http.MethodPost, "/hosted/v1/tenants/"+url.PathEscape(org)+"/enrolment", &resp); err != nil {
			return fmt.Errorf("enrolment: %w", err)
		}
		if err := Enroll(ctx, h.Conn, st, resp.Token, resp.Name, h.Version); err != nil {
			return fmt.Errorf("enrol: %w", err)
		}
		h.log().Info("serving a new organization", "location", h.Location, "org", org)
	}
	max := h.BufMax
	if max <= 0 {
		max = 20000
	}
	buf, err := OpenBuffer(dir, max)
	if err != nil {
		return err
	}
	a := &Agent{Conn: h.Conn, State: st, Buffer: buf, Log: h.log().With("org", org), Version: h.Version,
		PublicOnly: true, IntervalOverride: h.IntervalOverride, FlushEvery: h.FlushEvery}
	err = a.Run(ctx)
	if a.Revoked() || t.drop.Load() {
		// Either its identity is dead (the next sync enrols a new one if the organization still wants us) or the
		// organization turned the location off. Either way nothing of theirs stays on this machine.
		h.forget(org)
		return nil
	}
	return err
}

// call makes an authenticated request to core's operator API and decodes the answer.
func (h *Hosted) call(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, h.API+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+h.Token)
	resp, err := h.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("core answered %d: %s", resp.StatusCode, oneLine(string(body)))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New("core sent something that is not JSON")
	}
	return nil
}

func oneLine(s string) string {
	if len(s) > 200 {
		s = s[:200]
	}
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r < 0x20 {
			r = ' '
		}
		out = append(out, r)
	}
	return string(out)
}
