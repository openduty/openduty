package reliability

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

// TimerKind is the timer that prepares each organization's weekly report.
const TimerKind = "reliability_report"

// PollEvery is how often the timer looks at the clock. The report goes out within this long after its hour, and
// a change of day or hour in the settings takes effect within it. A report that was due while OpenDuty was down
// goes out, once, when it is back.
const PollEvery = 10 * time.Minute

// Settings are an organization's weekly schedule.
type Settings struct {
	Enabled       bool       `json:"enabled"`
	Weekday       int        `json:"weekday"` // 0 is Sunday
	Hour          int        `json:"hour"`
	TimeZone      string     `json:"time_zone"`
	LastPeriodEnd *time.Time `json:"last_period_end,omitempty"`
}

// LoadSettings reads the schedule; an organization that never set one gets the defaults, switched off.
func LoadSettings(ctx context.Context, tx tenancy.TenantTx) (Settings, error) {
	s := Settings{Weekday: 1, Hour: 8, TimeZone: "UTC"}
	err := tx.QueryRow(ctx, `SELECT enabled, weekday, hour, timezone, last_period_end FROM reliability_report`).
		Scan(&s.Enabled, &s.Weekday, &s.Hour, &s.TimeZone, &s.LastPeriodEnd)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, nil
	}
	return s, err
}

// KnownZone reports whether the database accepts this time zone name.
func KnownZone(ctx context.Context, tx tenancy.TenantTx, name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	if _, err := time.LoadLocation(name); err != nil {
		return false
	}
	var ok bool
	return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_timezone_names WHERE name = $1)`, name).Scan(&ok) == nil && ok
}

// Location is the zone to compute in: the stored one, or UTC if it is no longer known.
func Location(name string) *time.Location {
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.UTC
}

// Arm makes sure the organization's timer exists. Safe to call again.
func Arm(ctx context.Context, tx tenancy.TenantTx) error {
	_, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: TimerKind, DedupeKey: "relrep:" + tx.OrgID(), Delay: PollEvery})
	return err
}

// Queue puts the report on the notification queue, one email per person who chose to receive it (or just the
// given people). The idempotency key names the person and the period, so running it twice sends once. It
// returns how many were queued.
func Queue(ctx context.Context, tx tenancy.TenantTx, rep *Report, orgName, viewURL string, only []string) (int, error) {
	body := rep.Text(viewURL)
	subject := rep.Subject(orgName)
	tag, err := tx.Exec(ctx, `INSERT INTO notification (org_id, user_id, contact_method_id, kind, urgency, idempotency_key, send_after, purpose, subject, message)
	    SELECT p.org_id, p.user_id, p.contact_method_id, 'email', 'low',
	           'relrep:' || p.user_id || ':' || $1::bigint, now(), 'reliability_report', $2, $3
	      FROM reliability_report_pref p JOIN membership m ON m.user_id = p.user_id AND m.org_id = p.org_id
	     WHERE ($4::uuid[] IS NULL OR p.user_id = ANY($4::uuid[]))
	    ON CONFLICT (org_id, idempotency_key) DO NOTHING`, rep.Period.To.Unix(), subject, body, only)
	return int(tag.RowsAffected()), err
}

// Config is what the handler needs from the process.
type Config struct{ BaseURL string }

// Handler prepares the report when its hour has passed. It does no sending: the messages join the notification
// queue, which retries a failed delivery with backoff and gives up visibly.
func Handler(cfg Config) timerq.Handler {
	return func(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
		tx := h.Tx
		s, err := LoadSettings(ctx, tx)
		if err != nil {
			return timerq.Done, err
		}
		if !s.Enabled {
			return timerq.Done, nil // switching it on arms a new timer
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
			return timerq.Done, err
		}
		again := timerq.RescheduleAfter(PollEvery)
		loc := Location(s.TimeZone)
		end := LastBoundary(now, loc, s.Weekday, s.Hour)
		if s.LastPeriodEnd != nil && !end.After(*s.LastPeriodEnd) {
			return again, nil
		}
		from, to := WeekEnding(end, loc)
		rep, err := Build(ctx, tx, Options{From: from, To: to, TimeZone: loc.String(), BaseURL: cfg.BaseURL})
		if err != nil {
			return timerq.Done, err
		}
		var org string
		_ = tx.QueryRow(ctx, `SELECT name FROM org WHERE id = $1::uuid`, tx.OrgID()).Scan(&org)
		if _, err := Queue(ctx, tx, rep, org, cfg.BaseURL+"/app/reports/", nil); err != nil {
			return timerq.Done, err
		}
		if _, err := tx.Exec(ctx, `UPDATE reliability_report SET last_period_end = $1 WHERE enabled`, end); err != nil {
			return timerq.Done, err
		}
		return again, nil
	}
}
