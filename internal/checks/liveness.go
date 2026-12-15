package checks

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/core"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

const (
	TimerLiveness = "agent_liveness"
	StaleAfter    = 5 * time.Minute
)

// LivenessHandler raises an incident (on the org's fallback service) for an
// agent that has stopped reporting, and resolves it when the agent returns. The
// agent's checks are not counted as failures meanwhile (Evaluate ignores quiet
// agents), so one dead vantage point does not look like an outage.
func LivenessHandler(rz core.Raiser) timerq.Handler {
	return func(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
		var fb *string
		if err := h.Tx.QueryRow(ctx, `SELECT fallback_service_id::text FROM org WHERE id = $1::uuid`, h.Tx.OrgID()).Scan(&fb); err != nil {
			return timerq.Done, err
		}
		if fb != nil {
			rows, err := h.Tx.Query(ctx, `SELECT id::text, name, last_seen_at < now() - make_interval(secs => $1), state FROM agent WHERE last_seen_at IS NOT NULL`, StaleAfter.Seconds())
			if err != nil {
				return timerq.Done, err
			}
			type ag struct {
				id, name string
				stale    bool
				state    string
			}
			var all []ag
			for rows.Next() {
				var a ag
				if err := rows.Scan(&a.id, &a.name, &a.stale, &a.state); err != nil {
					rows.Close()
					return timerq.Done, err
				}
				all = append(all, a)
			}
			rows.Close()
			if err := rows.Err(); err != nil && err != pgx.ErrNoRows {
				return timerq.Done, err
			}
			for _, a := range all {
				key := "agent:" + a.id + ":stale"
				if a.state == "active" && a.stale {
					if _, err := rz.Trigger(ctx, h.Tx, core.Alert{ServiceID: *fb, DedupKey: key, Source: "agent", Severity: "warning", Urgency: "low",
						Summary: fmt.Sprintf("Agent %s has stopped reporting", a.name)}); err != nil {
						return timerq.Done, err
					}
				} else if err := rz.Resolve(ctx, h.Tx, *fb, key, "agent"); err != nil {
					return timerq.Done, err
				}
			}
		}
		return timerq.RescheduleAfter(time.Minute), nil
	}
}

// EnsureLivenessJob arms the per-org liveness job (idempotent).
func EnsureLivenessJob(ctx context.Context, tx tenancy.TenantTx) error {
	_, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: TimerLiveness, DedupeKey: TimerLiveness, Delay: time.Minute})
	return err
}

// MaintenanceHandler is the system-org timer that creates partitions ahead,
// rolls up and drops old raw data. Hourly.
func MaintenanceHandler(st *tenancy.Store) timerq.Handler {
	var lastPurge time.Time
	var mu sync.Mutex
	return func(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
		// A reclaimed singleton can overlap its previous handler in this process.
		mu.Lock()
		defer mu.Unlock()
		if _, _, err := st.CheckMaintenance(ctx); err != nil {
			return timerq.Done, err
		}
		if err := st.PurgeExpiredAuth(ctx); err != nil {
			slog.Error("purging expired authentication data", "err", err)
		}
		if err := st.PurgeDeliveryHistory(ctx); err != nil {
			slog.Error("purging delivery history", "err", err)
		}
		// Expired change events go once a day. A failure is retried with the next run and does not hold up the rest.
		if time.Since(lastPurge) >= 24*time.Hour {
			failed := false
			if _, err := st.PurgeChangeEvents(ctx); err != nil {
				slog.Error("purging expired change events", "err", err)
				failed = true
			}
			if _, err := st.PurgeCheckArtifacts(ctx); err != nil {
				slog.Error("purging expired check artifacts", "err", err)
				failed = true
			}
			if !failed {
				lastPurge = time.Now()
			}
		}
		return timerq.RescheduleAfter(time.Hour), nil
	}
}

const TimerMaintenance = "check_maintenance"
