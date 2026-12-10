// Package watchdog is the last line of defence: a tiny loop that notices when
// the pipeline cannot page anyone and tells a human directly, bypassing the
// queues it is watching. It keeps an in-memory snapshot of who is on call so
// it can still reach them while the database is unreachable.
package watchdog

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/notify"
	"github.com/openduty/openduty/internal/schedule"
	"github.com/openduty/openduty/internal/selfmon"
	"github.com/openduty/openduty/internal/tenancy"
)

// Target is one person the watchdog may contact directly.
type Target struct {
	UserID  string
	Kind    string
	Address string
}

// Snapshot is who to tell, captured while the database was healthy.
type Snapshot struct {
	At      time.Time
	Targets []Target
}

type Watchdog struct {
	Pool       *pgxpool.Pool
	Store      *tenancy.Store
	OrgID      string // the org whose fallback service names who to wake
	Notifiers  map[string]notify.Notifier
	Cfg        notify.Config
	Thresholds selfmon.Thresholds
	Interval   time.Duration // check cadence (default 15s)
	Refresh    time.Duration // snapshot refresh (default 5m)
	Renotify   time.Duration // repeat an unresolved alarm (default 15m)
	Log        *slog.Logger

	mu       sync.Mutex
	snap     Snapshot
	lastSent time.Time
	alarming bool
	Now      func() time.Time
}

func (w *Watchdog) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func (w *Watchdog) log() *slog.Logger {
	if w.Log != nil {
		return w.Log
	}
	return slog.Default()
}

// Snapshot returns the current snapshot (for tests and diagnostics).
func (w *Watchdog) Snapshot() Snapshot { w.mu.Lock(); defer w.mu.Unlock(); return w.snap }

// RefreshSnapshot resolves, from the org's fallback service, who is on call
// for the first escalation step and their direct contact addresses.
func (w *Watchdog) RefreshSnapshot(ctx context.Context) error {
	var targets []Target
	err := w.Store.InTenant(ctx, w.OrgID, "", func(tx tenancy.TenantTx) error {
		var fb *string
		if err := tx.QueryRow(ctx, `SELECT fallback_service_id::text FROM org WHERE id = $1::uuid`, w.OrgID).Scan(&fb); err != nil {
			return err
		}
		if fb == nil {
			return fmt.Errorf("watchdog: org has no fallback service configured")
		}
		var kind, target string
		if err := tx.QueryRow(ctx, `SELECT s.target_kind, s.target_id::text FROM service sv
		        JOIN escalation_step s ON s.policy_id = sv.escalation_policy_id AND s.step_index = 0
		       WHERE sv.id = $1::uuid`, *fb).Scan(&kind, &target); err != nil {
			return fmt.Errorf("watchdog: fallback policy has no first step: %w", err)
		}
		users := []string{target}
		if kind == "schedule" {
			u, ok, err := schedule.OnCall(ctx, tx, target, w.now())
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("watchdog: nobody is on call for the fallback schedule")
			}
			users = []string{u}
		}
		for _, u := range users {
			plan, err := tx.EffectivePlan(ctx, u)
			if err != nil {
				return err
			}
			for _, st := range plan {
				if st.DelaySeconds != 0 {
					continue // only the immediate contact methods
				}
				k, addr, ok, err := tx.ResolveAddress(ctx, u, st.ContactMethodID)
				if err != nil {
					return err
				}
				if ok {
					targets = append(targets, Target{UserID: u, Kind: k, Address: addr})
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.mu.Lock()
	w.snap = Snapshot{At: w.now(), Targets: targets}
	w.mu.Unlock()
	return nil
}

// Check runs one cycle: refresh the snapshot if due and healthy, evaluate the
// gauges, and alarm directly if the pipeline is down. It returns the problems
// found (nil if healthy).
func (w *Watchdog) Check(ctx context.Context) []string {
	g, err := selfmon.Collect(ctx, w.Pool)
	var problems []string
	if err != nil {
		problems = []string{"database unreachable: " + err.Error()}
	} else {
		problems = w.Thresholds.Problems(g)
		refresh := w.Refresh
		if refresh <= 0 {
			refresh = 5 * time.Minute
		}
		w.mu.Lock()
		stale := w.snap.At.IsZero() || w.now().Sub(w.snap.At) > refresh
		w.mu.Unlock()
		if stale {
			if err := w.RefreshSnapshot(ctx); err != nil {
				w.log().Warn("watchdog: snapshot refresh failed", "err", err)
			}
		}
	}
	if len(problems) == 0 {
		w.mu.Lock()
		was := w.alarming
		w.alarming = false
		w.mu.Unlock()
		if was {
			w.send(ctx, "OpenDuty recovered", "The pipeline is healthy again.")
		}
		return nil
	}
	w.mu.Lock()
	renotify := w.Renotify
	if renotify <= 0 {
		renotify = 15 * time.Minute
	}
	due := !w.alarming || w.now().Sub(w.lastSent) >= renotify
	if due {
		w.alarming, w.lastSent = true, w.now()
	}
	w.mu.Unlock()
	if due {
		w.send(ctx, "OpenDuty cannot page reliably", joinLines(problems))
	}
	return problems
}

func joinLines(p []string) string {
	out := ""
	for i, s := range p {
		if i > 0 {
			out += "; "
		}
		out += s
	}
	return out
}

// send notifies every snapshot target directly through its adapter. A failing
// target never stops the others.
func (w *Watchdog) send(ctx context.Context, title, body string) {
	snap := w.Snapshot()
	if len(snap.Targets) == 0 {
		w.log().Error("watchdog: alarm with nobody to tell (no snapshot)", "title", title, "body", body)
		return
	}
	for _, t := range snap.Targets {
		n, ok := w.Notifiers[t.Kind]
		if !ok {
			w.log().Warn("watchdog: no adapter for contact kind", "kind", t.Kind)
			continue
		}
		d := notify.Delivery{
			Notification: notify.Notification{Urgency: "high"},
			Address:      t.Address,
			Message:      notify.Message{Title: title, Body: body, Urgency: "high"},
		}
		sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		_, err := n.Send(sctx, d)
		cancel()
		if err != nil {
			w.log().Error("watchdog: direct notification failed", "kind", t.Kind, "err", err)
		}
	}
	w.log().Warn("watchdog alarm sent", "title", title, "targets", len(snap.Targets))
}

// Run blocks until ctx is done.
func (w *Watchdog) Run(ctx context.Context) {
	iv := w.Interval
	if iv <= 0 {
		iv = 15 * time.Second
	}
	t := time.NewTicker(iv)
	defer t.Stop()
	for {
		w.Check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
