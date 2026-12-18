package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/core"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

// TimerSLO is the timer kind that evaluates one objective, once a minute.
const TimerSLO = "slo.eval"

// SLOWindows are the rolling windows an objective may use, in days.
var SLOWindows = []int{7, 14, 28, 30}

// MinBurnFailures is how many failed events a burn alert needs in its long window. With one probe a
// minute a single failure would otherwise look like a 17x burn of a 99.9% objective.
const MinBurnFailures = 3

// The multi-window, multi-burn-rate scheme: a fast burn spends 2% of the whole budget in an
// hour and must be visible over the last 5 minutes too (so it has not already stopped); a slow
// burn spends 5% in 6 hours, confirmed over 30 minutes. Thresholds scale with the window.
const (
	fastBudgetShare = 0.02
	slowBudgetShare = 0.05
)

// Counts are good and failed events (probe results, summed over every agent) over several spans
// ending now.
type Counts struct {
	Window, H6, H1, M30, M5 Events
}

type Events struct{ Total, Failed int64 }

// SLOStatus is what an objective looks like right now.
type SLOStatus struct {
	SLI             *float64 `json:"sli"`              // percent of events that succeeded; nil when there were none
	BudgetRemaining *float64 `json:"budget_remaining"` // percent of the error budget left; negative when overspent
	Events          int64    `json:"events"`
	Failed          int64    `json:"failed"`
	BurnH1          float64  `json:"burn_1h"` // 1 = spending the budget exactly as fast as it accrues
	BurnH6          float64  `json:"burn_6h"`
	FastThreshold   float64  `json:"fast_threshold"`
	SlowThreshold   float64  `json:"slow_threshold"`
	Met             *bool    `json:"met"`   // whether the objective currently holds; nil without data
	Alert           string   `json:"alert"` // "ok", "slow" or "fast": the burn alert that is up
}

// Thresholds are the burn rates that raise a slow and a fast alert for a window.
func Thresholds(windowDays int) (fast, slow float64) {
	hours := float64(windowDays) * 24
	return fastBudgetShare * hours / 1, slowBudgetShare * hours / 6
}

// Burn is how many times faster than allowed the budget is being spent: the error ratio over the
// span divided by the ratio the objective allows. Zero when nothing happened.
func Burn(e Events, target float64) float64 {
	allowed := 1 - target/100
	if e.Total <= 0 || allowed <= 0 {
		return 0
	}
	return float64(e.Failed) / float64(e.Total) / allowed
}

// Decide returns the alert level the counts call for: "fast" when the last hour and the last five
// minutes both burn at the fast rate, "slow" for six hours and thirty minutes at the slow rate,
// otherwise "ok". A level also needs MinBurnFailures failures in its long span.
func Decide(c Counts, target float64, windowDays int) string {
	fast, slow := Thresholds(windowDays)
	if c.H1.Failed >= MinBurnFailures && Burn(c.H1, target) >= fast && Burn(c.M5, target) >= fast {
		return "fast"
	}
	if c.H6.Failed >= MinBurnFailures && Burn(c.H6, target) >= slow && Burn(c.M30, target) >= slow {
		return "slow"
	}
	return "ok"
}

// Status computes the numbers for an objective at now.
func Status(c Counts, target float64, windowDays int, alert string) SLOStatus {
	fast, slow := Thresholds(windowDays)
	s := SLOStatus{Events: c.Window.Total, Failed: c.Window.Failed, BurnH1: Burn(c.H1, target), BurnH6: Burn(c.H6, target),
		FastThreshold: fast, SlowThreshold: slow, Alert: alert}
	if c.Window.Total > 0 {
		sli := 100 * (1 - float64(c.Window.Failed)/float64(c.Window.Total))
		s.SLI = &sli
		met := sli >= target
		s.Met = &met
		if allowed := (1 - target/100) * float64(c.Window.Total); allowed > 0 {
			rem := 100 * (1 - float64(c.Window.Failed)/allowed)
			s.BudgetRemaining = &rem
		}
	}
	return s
}

// SLOCounts reads good and failed events for a check across the storage tiers (raw results, then
// 1-minute and hourly rollups for older data; the tiers never overlap). A rollup bucket counts only
// when it lies wholly inside the span.
func SLOCounts(ctx context.Context, tx tenancy.TenantTx, checkID string, windowDays int, now time.Time) (Counts, error) {
	from := now.Add(-time.Duration(windowDays) * 24 * time.Hour)
	var c Counts
	var w, w6, w1, w30, w5 [2]int64
	err := tx.QueryRow(ctx, `
	  WITH ev AS (
	    SELECT ts AS at, 1::bigint AS n, (CASE WHEN ok THEN 0 ELSE 1 END)::bigint AS f
	      FROM check_result WHERE NOT observation_error AND check_id = $1::uuid AND ts >= $2 AND ts < $3
	    UNION ALL
	    SELECT bucket, total, failed FROM check_rollup_1m
	     WHERE check_id = $1::uuid AND bucket >= $2 AND bucket + interval '1 minute' <= $3
	    UNION ALL
	    SELECT bucket, total, failed FROM check_rollup_1h
	     WHERE check_id = $1::uuid AND bucket >= $2 AND bucket + interval '1 hour' <= $3)
	  SELECT coalesce(sum(n),0), coalesce(sum(f),0),
	         coalesce(sum(n) FILTER (WHERE at >= $3 - interval '6 hours'),0),  coalesce(sum(f) FILTER (WHERE at >= $3 - interval '6 hours'),0),
	         coalesce(sum(n) FILTER (WHERE at >= $3 - interval '1 hour'),0),   coalesce(sum(f) FILTER (WHERE at >= $3 - interval '1 hour'),0),
	         coalesce(sum(n) FILTER (WHERE at >= $3 - interval '30 minutes'),0), coalesce(sum(f) FILTER (WHERE at >= $3 - interval '30 minutes'),0),
	         coalesce(sum(n) FILTER (WHERE at >= $3 - interval '5 minutes'),0), coalesce(sum(f) FILTER (WHERE at >= $3 - interval '5 minutes'),0)
	    FROM ev`, checkID, from, now).Scan(&w[0], &w[1], &w6[0], &w6[1], &w1[0], &w1[1], &w30[0], &w30[1], &w5[0], &w5[1])
	if err != nil {
		return c, err
	}
	c.Window, c.H6, c.H1, c.M30, c.M5 = Events{w[0], w[1]}, Events{w6[0], w6[1]}, Events{w1[0], w1[1]}, Events{w30[0], w30[1]}, Events{w5[0], w5[1]}
	return c, nil
}

func sloKey(id, level string) string { return "slo:" + id + ":" + level }

// EvaluateSLO recomputes one objective and raises or resolves its burn alert on a change of level.
// A fast burn replaces a slow one. An alert someone closed by hand is not raised again until the
// burn has stopped and returned. Returns the level now in force ("" when the objective is gone or off).
func EvaluateSLO(ctx context.Context, tx tenancy.TenantTx, rz core.Raiser, id string, now time.Time) (string, error) {
	var name, checkID, serviceID, state string
	var target float64
	var days int
	var enabled bool
	err := tx.QueryRow(ctx, `SELECT s.name, s.check_id::text, c.service_id::text, s.target::float8, s.window_days, s.enabled, s.state
	      FROM slo s JOIN check_def c ON c.org_id = s.org_id AND c.id = s.check_id WHERE s.id = $1::uuid FOR UPDATE OF s`, id).
		Scan(&name, &checkID, &serviceID, &target, &days, &enabled, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	want := "ok"
	var c Counts
	if enabled {
		if c, err = SLOCounts(ctx, tx, checkID, days, now); err != nil {
			return state, err
		}
		want = Decide(c, target, days)
	}
	if want == state {
		return state, nil
	}
	fast, slow := Thresholds(days)
	payload, _ := json.Marshal(map[string]any{"slo": name, "target": target, "window_days": days, "burn_1h": Burn(c.H1, target), "burn_6h": Burn(c.H6, target),
		"failed_1h": c.H1.Failed, "events_1h": c.H1.Total})
	raise := func(level string) error {
		a := core.Alert{ServiceID: serviceID, DedupKey: sloKey(id, level), Source: "slo", Payload: payload}
		if level == "fast" {
			a.Severity, a.Urgency = "critical", "high"
			a.Summary = fmt.Sprintf("%s is burning its error budget fast (%.1fx, threshold %.1fx)", name, Burn(c.H1, target), fast)
		} else {
			a.Severity, a.Urgency = "warning", "low"
			a.Summary = fmt.Sprintf("%s is burning its error budget (%.1fx over 6 hours, threshold %.1fx)", name, Burn(c.H6, target), slow)
		}
		_, err := rz.Trigger(ctx, tx, a)
		return err
	}
	switch want {
	case "fast", "slow":
		if err := raise(want); err != nil {
			return state, err
		}
		if state != "ok" {
			if err := rz.Resolve(ctx, tx, serviceID, sloKey(id, state), "slo"); err != nil {
				return state, err
			}
		}
	default:
		if err := rz.Resolve(ctx, tx, serviceID, sloKey(id, state), "slo"); err != nil {
			return state, err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE slo SET state = $2 WHERE id = $1::uuid`, id, want)
	return want, err
}

// ResolveSLO closes whatever burn alert an objective has up, before it is switched off or deleted.
func ResolveSLO(ctx context.Context, tx tenancy.TenantTx, rz core.Raiser, id string) error {
	var serviceID, state string
	err := tx.QueryRow(ctx, `SELECT c.service_id::text, s.state FROM slo s JOIN check_def c ON c.org_id = s.org_id AND c.id = s.check_id
	      WHERE s.id = $1::uuid FOR UPDATE OF s`, id).Scan(&serviceID, &state)
	if errors.Is(err, pgx.ErrNoRows) || state == "ok" {
		return nil
	}
	if err != nil {
		return err
	}
	if err := rz.Resolve(ctx, tx, serviceID, sloKey(id, state), "slo"); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE slo SET state = 'ok' WHERE id = $1::uuid`, id)
	return err
}

// ScheduleSLO arms the objective's evaluation timer. Safe to call again: a timer already set stays.
func ScheduleSLO(ctx context.Context, tx tenancy.TenantTx, id string) error {
	_, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: TimerSLO, SubjectID: id, DedupeKey: "slo:" + id, Delay: time.Minute})
	return err
}

// SLOHandler is the timer handler: evaluate, then look again in a minute. It stops when the
// objective is deleted or switched off (switching on arms a new timer).
func SLOHandler(rz core.Raiser) timerq.Handler {
	return func(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
		var enabled bool
		err := h.Tx.QueryRow(ctx, `SELECT enabled FROM slo WHERE id = $1::uuid`, h.Timer.SubjectID).Scan(&enabled)
		if errors.Is(err, pgx.ErrNoRows) {
			return timerq.Done, nil
		}
		if err != nil {
			return timerq.Done, err
		}
		if _, err := EvaluateSLO(ctx, h.Tx, rz, h.Timer.SubjectID, time.Now()); err != nil {
			return timerq.Done, err
		}
		if !enabled {
			return timerq.Done, nil
		}
		return timerq.RescheduleAfter(time.Minute), nil
	}
}
