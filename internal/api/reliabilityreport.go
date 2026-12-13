package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/reliability"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) reliabilityRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/reports/reliability", s.with(tenancy.ActionRead, s.getReliability))
	mux.HandleFunc("GET /api/v1/reports/reliability/settings", s.with(tenancy.ActionRead, s.getReliabilitySettings))
	mux.HandleFunc("PUT /api/v1/reports/reliability/settings", s.with(tenancy.ActionManage, s.putReliabilitySettings))
	mux.HandleFunc("PUT /api/v1/me/reliability-report", s.with(tenancy.ActionRead, s.putReliabilityPref))
	mux.HandleFunc("DELETE /api/v1/me/reliability-report", s.with(tenancy.ActionRead, s.deleteReliabilityPref))
	mux.HandleFunc("POST /api/v1/reports/reliability/send-to-me", s.with(tenancy.ActionRead, s.sendReliabilityToMe))
}

func (s *Server) base() string { return strings.TrimRight(s.BaseURL, "/") }

// reliabilityPeriod reads the period and time zone of a request. With nothing given it is the seven days that
// end now, in the organization's report zone.
func (s *Server) reliabilityPeriod(ctx context.Context, tx tenancy.TenantTx, r *http.Request) (time.Time, time.Time, string, error) {
	set, err := reliability.LoadSettings(ctx, tx)
	if err != nil {
		return time.Time{}, time.Time{}, "", err
	}
	q := r.URL.Query()
	tz := set.TimeZone
	if v := q.Get("tz"); v != "" {
		if !reliability.KnownZone(ctx, tx, v) {
			return time.Time{}, time.Time{}, "", bad("tz must be an IANA time zone name such as Europe/Berlin")
		}
		tz = v
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return time.Time{}, time.Time{}, "", err
	}
	var from, to time.Time
	if v := q.Get("to"); v != "" {
		if to, err = time.Parse(time.RFC3339, v); err != nil {
			return from, to, "", bad("to must be an RFC 3339 time")
		}
	} else {
		to = now
	}
	if v := q.Get("from"); v != "" {
		if from, err = time.Parse(time.RFC3339, v); err != nil {
			return from, to, "", bad("from must be an RFC 3339 time")
		}
	} else {
		from, _ = reliability.WeekEnding(to, reliability.Location(tz))
	}
	if err := reliability.Window(from, to); err != nil {
		return from, to, "", bad(err.Error())
	}
	return from.UTC(), to.UTC(), tz, nil
}

// getReliability previews the report for any period. The report itself holds only counts by service,
// objective and hour of day. Per-person load is added only when asked for by someone who can manage the
// organization, and never goes into the emailed report.
func (s *Server) getReliability(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	from, to, tz, err := s.reliabilityPeriod(ctx, tx, r)
	if err != nil {
		return nil, 0, err
	}
	wantPeople := r.URL.Query().Get("include_people") == "true"
	if wantPeople {
		role, err := tx.RoleOf(ctx, userID)
		if err != nil {
			return nil, 0, err
		}
		if !tenancy.Can(role, tenancy.ActionManage) {
			return nil, 0, apiError{http.StatusForbidden, "per-person load is visible to administrators and owners"}
		}
	}
	rep, err := reliability.Build(ctx, tx, reliability.Options{From: from, To: to, TimeZone: tz, BaseURL: s.base()})
	if err != nil {
		return nil, 0, err
	}
	out := map[string]any{"report": rep, "text": rep.Text(s.base() + "/app/reports/")}
	if wantPeople {
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
			return nil, 0, err
		}
		people, err := s.peopleLoad(ctx, tx, from, to, now)
		if err != nil {
			return nil, 0, err
		}
		out["people"] = people
	}
	return out, http.StatusOK, nil
}

func (s *Server) getReliabilitySettings(ctx context.Context, tx tenancy.TenantTx, me string, _ *http.Request) (any, int, error) {
	set, err := reliability.LoadSettings(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	var cm string
	err = tx.QueryRow(ctx, `SELECT contact_method_id::text FROM reliability_report_pref WHERE user_id = $1::uuid`, me).Scan(&cm)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM reliability_report_pref`).Scan(&n); err != nil {
		return nil, 0, err
	}
	return map[string]any{"schedule": set, "subscribed": cm != "", "contact_method_id": cm, "recipients": n}, http.StatusOK, nil
}

func (s *Server) putReliabilitySettings(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in struct {
		Enabled  *bool   `json:"enabled"`
		Weekday  *int    `json:"weekday"`
		Hour     *int    `json:"hour"`
		TimeZone *string `json:"time_zone"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("invalid body")
	}
	cur, err := reliability.LoadSettings(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	next := cur
	if in.Enabled != nil {
		next.Enabled = *in.Enabled
	}
	if in.Weekday != nil {
		next.Weekday = *in.Weekday
	}
	if in.Hour != nil {
		next.Hour = *in.Hour
	}
	if in.TimeZone != nil {
		next.TimeZone = *in.TimeZone
	}
	if next.Weekday < 0 || next.Weekday > 6 {
		return nil, 0, bad("weekday is 0 (Sunday) to 6 (Saturday)")
	}
	if next.Hour < 0 || next.Hour > 23 {
		return nil, 0, bad("hour is 0 to 23")
	}
	if !reliability.KnownZone(ctx, tx, next.TimeZone) {
		return nil, 0, bad("time_zone must be an IANA time zone name such as Europe/Berlin")
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return nil, 0, err
	}
	// Switching on (or moving the schedule) starts from now: the first report is the next one that comes due,
	// not a catch-up for a boundary that already passed.
	last := cur.LastPeriodEnd
	if (next.Enabled && !cur.Enabled) || next.Weekday != cur.Weekday || next.Hour != cur.Hour || next.TimeZone != cur.TimeZone {
		b := reliability.LastBoundary(now, reliability.Location(next.TimeZone), next.Weekday, next.Hour)
		last = &b
	}
	if _, err := tx.Exec(ctx, `INSERT INTO reliability_report (org_id, enabled, weekday, hour, timezone, last_period_end, updated_at)
	    VALUES ($1::uuid, $2, $3, $4, $5, $6, now())
	    ON CONFLICT (org_id) DO UPDATE SET enabled = EXCLUDED.enabled, weekday = EXCLUDED.weekday, hour = EXCLUDED.hour,
	      timezone = EXCLUDED.timezone, last_period_end = EXCLUDED.last_period_end, updated_at = now()`,
		tx.OrgID(), next.Enabled, next.Weekday, next.Hour, next.TimeZone, last); err != nil {
		return nil, 0, err
	}
	if next.Enabled {
		if err := reliability.Arm(ctx, tx); err != nil {
			return nil, 0, err
		}
	}
	if next != cur {
		if err := tx.Audit(ctx, "user:"+userID, "reliability_report.settings", tx.OrgID(), map[string]any{
			"enabled": next.Enabled, "weekday": next.Weekday, "hour": next.Hour, "time_zone": next.TimeZone}); err != nil {
			return nil, 0, err
		}
	}
	next.LastPeriodEnd = last
	return map[string]any{"schedule": next}, http.StatusOK, nil
}

func (s *Server) putReliabilityPref(ctx context.Context, tx tenancy.TenantTx, me string, r *http.Request) (any, int, error) {
	var in struct {
		Method string `json:"contact_method_id"`
	}
	if err := decodeBody(r, &in); err != nil || in.Method == "" {
		return nil, 0, bad("contact_method_id is required")
	}
	// Contact methods are readable only by their owner, so this also proves the method is the caller's own.
	var kind string
	err := tx.QueryRow(ctx, `SELECT kind FROM contact_method WHERE id = $1::uuid AND user_id = $2::uuid`, in.Method, me).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, bad("contact_method_id is not one of your contact methods")
	}
	if err != nil {
		return nil, 0, bad("contact_method_id is not valid")
	}
	if kind != "email" {
		return nil, 0, bad("the report is long and goes by email only, not " + kind)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO reliability_report_pref (org_id, user_id, contact_method_id) VALUES ($1::uuid, $2::uuid, $3::uuid)
	    ON CONFLICT (org_id, user_id) DO UPDATE SET contact_method_id = EXCLUDED.contact_method_id`, tx.OrgID(), me, in.Method); err != nil {
		return nil, 0, err
	}
	return map[string]any{"subscribed": true, "contact_method_id": in.Method}, http.StatusOK, nil
}

func (s *Server) deleteReliabilityPref(ctx context.Context, tx tenancy.TenantTx, me string, _ *http.Request) (any, int, error) {
	_, err := tx.Exec(ctx, `DELETE FROM reliability_report_pref WHERE user_id = $1::uuid`, me)
	return map[string]any{"subscribed": false}, http.StatusOK, err
}

// sendReliabilityToMe emails the caller the report for the last seven days now, so they can see what the
// weekly one will look like. It goes through the same queue, retries included.
func (s *Server) sendReliabilityToMe(ctx context.Context, tx tenancy.TenantTx, me string, r *http.Request) (any, int, error) {
	var has bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM reliability_report_pref WHERE user_id = $1::uuid)`, me).Scan(&has); err != nil {
		return nil, 0, err
	}
	if !has {
		return nil, 0, conflict("choose an email address for the report first")
	}
	from, to, tz, err := s.reliabilityPeriod(ctx, tx, r)
	if err != nil {
		return nil, 0, err
	}
	rep, err := reliability.Build(ctx, tx, reliability.Options{From: from, To: to, TimeZone: tz, BaseURL: s.base()})
	if err != nil {
		return nil, 0, err
	}
	var org string
	_ = tx.QueryRow(ctx, `SELECT name FROM org WHERE id = $1::uuid`, tx.OrgID()).Scan(&org)
	// Keyed by the minute as well as the period, so pressing the button twice in a row sends one, but a later
	// press (after changing something) sends another.
	rep.Period.To = rep.Period.To.Truncate(time.Minute)
	n, err := reliability.Queue(ctx, tx, rep, org, s.base()+"/app/reports/", []string{me})
	if err != nil {
		return nil, 0, err
	}
	return map[string]any{"queued": n}, http.StatusAccepted, nil
}
