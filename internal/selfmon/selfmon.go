// Package selfmon exposes OpenDuty's own health: queue gauges in Prometheus
// text format, a readiness verdict, and an outbound heartbeat that proves the
// pipeline works end to end. It contains no tenant data.
package selfmon

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/notify"
	"github.com/openduty/openduty/internal/schedule"
	"github.com/openduty/openduty/internal/timerq"
)

// Gauges is a point-in-time view of the pipeline.
type Gauges struct {
	PingOverloaded bool
	Timers         timerq.Stats
	Notifications  notify.Stats
	MinHorizonSecs float64 // shortest materialized-shift horizon; -1 if no schedules
	CollectedAt    time.Time
}

// Collect reads all gauges with the app role. It runs a few cheap aggregates.
func Collect(ctx context.Context, pool *pgxpool.Pool) (Gauges, error) {
	g := Gauges{CollectedAt: time.Now()}
	var err error
	if g.Timers, err = timerq.GetStats(ctx, pool); err != nil {
		return g, fmt.Errorf("timer stats: %w", err)
	}
	if g.Notifications, err = notify.GetStats(ctx, pool); err != nil {
		return g, fmt.Errorf("notification stats: %w", err)
	}
	if err = pool.QueryRow(ctx, `SELECT coalesce(min(horizon_seconds), -1)::float8, ping_overloaded() FROM schedule_horizons()`).Scan(&g.MinHorizonSecs, &g.PingOverloaded); err != nil {
		return g, fmt.Errorf("horizons: %w", err)
	}
	return g, nil
}

// Thresholds decide when the pipeline counts as stalled. A due item that
// nobody has claimed for longer than StallAfter means the workers are gone or
// wedged; this is the failure paging itself cannot report.
type Thresholds struct {
	StallAfter time.Duration
}

func (t Thresholds) stall() float64 {
	if t.StallAfter <= 0 {
		return 60
	}
	return t.StallAfter.Seconds()
}

// Problems lists what is wrong, empty if healthy.
func (t Thresholds) Problems(g Gauges) []string {
	var p []string
	if g.Timers.OldestDueAgeSeconds > t.stall() {
		p = append(p, fmt.Sprintf("timer queue stalled: oldest due item unclaimed for %.0fs", g.Timers.OldestDueAgeSeconds))
	}
	if g.Notifications.OldestDueAgeSeconds > t.stall() {
		p = append(p, fmt.Sprintf("notification queue stalled: oldest due item unclaimed for %.0fs", g.Notifications.OldestDueAgeSeconds))
	}
	if g.Timers.Stuck > 0 {
		p = append(p, fmt.Sprintf("%d timer(s) exhausted their retries", g.Timers.Stuck))
	}
	if g.Notifications.Stranded > 0 {
		p = append(p, fmt.Sprintf("%d notification(s) lost their final lease", g.Notifications.Stranded))
	}
	if g.Notifications.Failed > 0 {
		// Informational for delivery: individual failures are on incident timelines.
		_ = g
	}
	if g.MinHorizonSecs >= 0 && g.MinHorizonSecs < schedule.MinHorizon.Seconds() {
		p = append(p, fmt.Sprintf("a schedule has only %.1f days of shifts materialized", g.MinHorizonSecs/86400))
	}
	return p
}

// WriteMetrics renders Prometheus text exposition (version 0.0.4).
func WriteMetrics(w io.Writer, g Gauges) {
	metric := func(name, help, typ string, v any) {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n%s %v\n", name, help, name, typ, name, v)
	}
	metric("openduty_timer_queue_depth", "Pending timers.", "gauge", g.Timers.Depth)
	metric("openduty_timer_due_unclaimed", "Timers due and not claimed.", "gauge", g.Timers.DueUnclaimed)
	metric("openduty_timer_oldest_due_age_seconds", "Age of the oldest due unclaimed timer.", "gauge", g.Timers.OldestDueAgeSeconds)
	metric("openduty_timer_stuck", "Timers that exhausted their retries.", "gauge", g.Timers.Stuck)
	metric("openduty_notification_queue_depth", "Pending notifications.", "gauge", g.Notifications.Pending)
	metric("openduty_notification_due_unclaimed", "Notifications due and not claimed.", "gauge", g.Notifications.DueUnclaimed)
	metric("openduty_notification_oldest_due_age_seconds", "Age of the oldest due unclaimed notification.", "gauge", g.Notifications.OldestDueAgeSeconds)
	pressure := 0
	if g.PingOverloaded {
		pressure = 1
	}
	metric("openduty_ping_overloaded", "Missed heartbeat checks delayed after slow writes.", "gauge", pressure)
	metric("openduty_notification_stranded", "Pending notifications whose final lease expired.", "gauge", g.Notifications.Stranded)
	metric("openduty_notification_failed", "Notifications that permanently failed.", "gauge", g.Notifications.Failed)
	last := float64(0)
	if g.Notifications.LastDeliveredAt != nil {
		last = float64(g.Notifications.LastDeliveredAt.Unix())
	}
	metric("openduty_notification_last_delivered_timestamp_seconds", "Unix time of the last successful delivery.", "gauge", last)
	metric("openduty_schedule_min_horizon_seconds", "Shortest materialized-shift horizon across schedules (-1: none).", "gauge", g.MinHorizonSecs)
}

// MetricsHandler serves /metrics. When the database is unreachable it answers
// 503 rather than stale numbers.
func MetricsHandler(pool *pgxpool.Pool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		g, err := Collect(ctx, pool)
		if err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		WriteMetrics(w, g)
	})
}

// Pinger calls an external URL on an interval, but only while the pipeline is
// healthy. The receiving end (any dead-man switch, including another
// OpenDuty) alarms on silence, which covers the failure where OpenDuty itself
// is down and cannot page anyone.
type Pinger struct {
	URL        string
	Interval   time.Duration
	Pool       *pgxpool.Pool
	Thresholds Thresholds
	Client     *http.Client
	Log        interface{ Warn(string, ...any) }
}

// Run blocks until ctx is done.
func (p *Pinger) Run(ctx context.Context) {
	if p.URL == "" {
		return
	}
	iv := p.Interval
	if iv <= 0 {
		iv = time.Minute
	}
	cl := p.Client
	if cl == nil {
		cl = &http.Client{Timeout: 10 * time.Second}
	}
	t := time.NewTicker(iv)
	defer t.Stop()
	for {
		p.once(ctx, cl)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (p *Pinger) once(ctx context.Context, cl *http.Client) {
	g, err := Collect(ctx, p.Pool)
	if err != nil {
		p.warn("self-heartbeat withheld: cannot read gauges", "err", err)
		return
	}
	if probs := p.Thresholds.Problems(g); len(probs) > 0 {
		p.warn("self-heartbeat withheld: pipeline unhealthy", "problems", probs)
		return
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, p.URL, nil)
	resp, err := cl.Do(req)
	if err != nil {
		p.warn("self-heartbeat failed", "err", err)
		return
	}
	resp.Body.Close()
}

func (p *Pinger) warn(msg string, kv ...any) {
	if p.Log != nil {
		p.Log.Warn(msg, kv...)
	}
}
