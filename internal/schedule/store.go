package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

// Horizon is how far ahead shifts are materialized. A self-monitoring alarm
// fires if any active schedule drops below MinHorizon.
const (
	Horizon    = 90 * 24 * time.Hour
	MinHorizon = 30 * 24 * time.Hour
)

// RegenerateKind is the timer kind of the nightly regeneration job.
const RegenerateKind = "shift_regen"

// Regenerate rebuilds the schedule's shifts from `now` to now+Horizon.
//
// History is never rewritten: shifts that ended at or before now are
// untouched; the shift in progress is truncated at now (so the past stays as
// it was) and the rest of the timeline is regenerated.
func Regenerate(ctx context.Context, tx tenancy.TenantTx, scheduleID string, now time.Time) error {
	var tz string
	if err := tx.QueryRow(ctx, `SELECT timezone FROM schedule WHERE id = $1::uuid FOR NO KEY UPDATE`, scheduleID).Scan(&tz); err != nil {
		return err
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return fmt.Errorf("schedule timezone %q: %w", tz, err)
	}
	rows, err := tx.Query(ctx, `SELECT layer_index, rotation_kind, coalesce(shift_length_seconds,0), handoff_at_utc, users_json, windows, timezone
	                              FROM schedule_layer WHERE schedule_id = $1::uuid ORDER BY layer_index`, scheduleID)
	if err != nil {
		return err
	}
	var layers []Layer
	for rows.Next() {
		var l Layer
		var secs int
		var users []byte
		if err := rows.Scan(&l.Index, &l.Kind, &secs, &l.Anchor, &users, &l.Windows, &l.Timezone); err != nil {
			rows.Close()
			return err
		}
		l.ShiftLength = time.Duration(secs) * time.Second
		if err := json.Unmarshal(users, &l.Users); err != nil {
			rows.Close()
			return fmt.Errorf("layer %d users_json: %w", l.Index, err)
		}
		layers = append(layers, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	orows, err := tx.Query(ctx, `SELECT user_id::text, starts_at_utc, ends_at_utc FROM override
	                              WHERE schedule_id = $1::uuid AND ends_at_utc > $2`, scheduleID, now)
	if err != nil {
		return err
	}
	var ovs []Override
	for orows.Next() {
		var o Override
		if err := orows.Scan(&o.UserID, &o.Start, &o.End); err != nil {
			orows.Close()
			return err
		}
		ovs = append(ovs, o)
	}
	orows.Close()
	if err := orows.Err(); err != nil {
		return err
	}
	segs, err := Generate(loc, layers, ovs, now, now.Add(Horizon))
	if err != nil {
		return err
	}
	// Keep history: truncate the in-progress shift, drop everything later.
	if _, err := tx.Exec(ctx, `UPDATE shift SET ends_at_utc = $2
	                             WHERE schedule_id = $1::uuid AND starts_at_utc < $2 AND ends_at_utc > $2`, scheduleID, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM shift WHERE schedule_id = $1::uuid AND starts_at_utc >= $2`, scheduleID, now); err != nil {
		return err
	}
	for _, s := range segs {
		if _, err := tx.Exec(ctx, `INSERT INTO shift (org_id, schedule_id, user_id, starts_at_utc, ends_at_utc, source)
		                            VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6)`,
			tx.OrgID(), scheduleID, s.UserID, s.Start, s.End, s.Source); err != nil {
			return err
		}
	}
	return nil
}

// OnCall returns who is on call for the schedule at `at`. ok is false for a gap.
func OnCall(ctx context.Context, tx tenancy.TenantTx, scheduleID string, at time.Time) (userID string, ok bool, err error) {
	err = tx.QueryRow(ctx, `SELECT user_id::text FROM shift
	                         WHERE schedule_id = $1::uuid AND starts_at_utc <= $2 AND ends_at_utc > $2
	                         ORDER BY (source = 'override') DESC LIMIT 1`, scheduleID, at).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return userID, err == nil, err
}

// AddOverride records an override and rebuilds the schedule so it takes effect.
func AddOverride(ctx context.Context, tx tenancy.TenantTx, scheduleID, userID string, start, end time.Time, now time.Time) error {
	if _, err := tx.Exec(ctx, `INSERT INTO override (org_id, schedule_id, user_id, starts_at_utc, ends_at_utc)
	                            VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5)`, tx.OrgID(), scheduleID, userID, start, end); err != nil {
		return err
	}
	return Regenerate(ctx, tx, scheduleID, now)
}

// RegenerateAllHandler is the timer handler for the nightly job: it rebuilds
// every schedule in the org and re-arms itself for 24h later.
func RegenerateAllHandler(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
	rows, err := h.Tx.Query(ctx, `SELECT id::text FROM schedule`)
	if err != nil {
		return timerq.Done, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return timerq.Done, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return timerq.Done, err
	}
	var now time.Time
	if err := h.Tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil { // database clock
		return timerq.Done, err
	}
	for _, id := range ids {
		if err := Regenerate(ctx, h.Tx, id, now); err != nil {
			return timerq.Done, fmt.Errorf("schedule %s: %w", id, err)
		}
	}
	return timerq.RescheduleAfter(24 * time.Hour), nil
}

// EnsureNightlyJob arms the per-org regeneration job (idempotent).
func EnsureNightlyJob(ctx context.Context, tx tenancy.TenantTx) error {
	_, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: RegenerateKind, DedupeKey: RegenerateKind, Delay: time.Hour})
	return err
}

// HorizonAlarms lists schedules with less than MinHorizon of materialized shifts.
func HorizonAlarms(ctx context.Context, tx tenancy.TenantTx) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT s.id::text FROM schedule_horizons() h JOIN schedule s ON s.id = h.schedule_id
	                              WHERE h.horizon_seconds < $1`, MinHorizon.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Segments returns the materialized shifts of one schedule that overlap [from, to), in time order.
func Segments(ctx context.Context, tx tenancy.TenantTx, scheduleID string, from, to time.Time) ([]Segment, error) {
	rows, err := tx.Query(ctx, `SELECT user_id::text, starts_at_utc, ends_at_utc, source FROM shift
	                             WHERE schedule_id = $1::uuid AND ends_at_utc > $2 AND starts_at_utc < $3
	                             ORDER BY starts_at_utc, ends_at_utc LIMIT 20000`, scheduleID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Segment
	for rows.Next() {
		var s Segment
		if err := rows.Scan(&s.UserID, &s.Start, &s.End, &s.Source); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ReminderKind is the system timer that queues shift reminders.
const ReminderKind = "shift_reminders"

// ReminderHandler queues due shift reminders every minute.
func ReminderHandler(st *tenancy.Store) timerq.Handler {
	return func(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
		// A failed run must not end the job: log it and try again next minute (the work is idempotent).
		if _, err := st.EnqueueShiftReminders(ctx); err != nil {
			slog.Error("queue shift reminders", "err", err)
		}
		return timerq.RescheduleAfter(time.Minute), nil
	}
}
