package agent

import (
	"context"
	"encoding/json"
	"math/rand"
	"sync"
	"time"

	"github.com/openduty/openduty/internal/probe"
)

// Scheduler runs the assigned checks locally. Each check has its own loop with
// ±10% jitter on every period and a random initial offset, so a fleet of agents
// does not hit targets in lockstep. A check that is still running is never
// started again (no overlap).
type Scheduler struct {
	Emit        func(Entry)
	MaxParallel int
	Now         func() time.Time
	// IntervalOverride (tests only) replaces every check interval.
	IntervalOverride time.Duration
	// PublicOnly limits every probe to public internet addresses. A hosted location sets it.
	PublicOnly bool

	mu      sync.Mutex
	cancels map[string]context.CancelFunc
	vers    map[string]uint64
	sem     chan struct{}
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Apply replaces the running set with specs: new checks start, removed ones
// stop, changed ones restart.
func (s *Scheduler) Apply(ctx context.Context, specs []Spec) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancels == nil {
		s.cancels, s.vers = map[string]context.CancelFunc{}, map[string]uint64{}
		n := s.MaxParallel
		if n <= 0 {
			n = 32
		}
		s.sem = make(chan struct{}, n)
	}
	want := map[string]Spec{}
	for _, sp := range specs {
		want[sp.ID] = sp
	}
	for id, cancel := range s.cancels {
		if sp, ok := want[id]; !ok || sp.Version != s.vers[id] {
			cancel()
			delete(s.cancels, id)
			delete(s.vers, id)
		}
	}
	for id, sp := range want {
		if _, running := s.cancels[id]; running {
			continue
		}
		cctx, cancel := context.WithCancel(ctx)
		s.cancels[id], s.vers[id] = cancel, sp.Version
		go s.loop(cctx, sp)
	}
}

// Stop cancels everything.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, c := range s.cancels {
		c()
		delete(s.cancels, id)
	}
}

// Running returns the ids currently scheduled.
func (s *Scheduler) Running() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for id := range s.cancels {
		out = append(out, id)
	}
	return out
}

func jitter(d time.Duration, frac float64) time.Duration {
	return d + time.Duration((rand.Float64()*2-1)*frac*float64(d))
}

func (s *Scheduler) loop(ctx context.Context, sp Spec) {
	interval := time.Duration(sp.IntervalSeconds) * time.Second
	timeout := time.Duration(sp.TimeoutSeconds) * time.Second
	if s.IntervalOverride > 0 {
		interval = s.IntervalOverride
	}
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	// Hard timeout strictly below the interval.
	if timeout <= 0 || timeout >= interval {
		timeout = interval * 9 / 10
	}
	if s.IntervalOverride > 0 && timeout > time.Second {
		timeout = time.Second
	}
	var cfg map[string]any
	_ = json.Unmarshal([]byte(sp.ConfigJSON), &cfg)
	var signing probe.SigningWindow
	// Random initial offset within one interval.
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Duration(rand.Float64() * float64(interval))):
	}
	for {
		select {
		case s.sem <- struct{}{}:
			start := s.now()
			r := probe.Run(ctx, probe.Spec{ID: sp.ID, Kind: sp.Kind, Target: sp.Target, Timeout: timeout, Config: cfg, Public: s.PublicOnly, Signing: &signing})
			<-s.sem
			if ctx.Err() != nil {
				return
			}
			s.Emit(Entry{CheckID: sp.ID, TSMillis: start.UnixMilli(), OK: r.OK, LatencyMS: r.LatencyMS, Error: r.Error, Detail: r.DetailJSON()})
		case <-ctx.Done():
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(jitter(interval, 0.10)):
		}
	}
}
