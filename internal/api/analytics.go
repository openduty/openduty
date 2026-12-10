package api

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/openduty/openduty/internal/analytics"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) analyticsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/analytics", s.with(tenancy.ActionRead, s.getAnalytics))
}

// incidentCTE selects the incidents that started in the period. "paged" means someone was actually
// told at the time: incidents parked as flapping, or held for maintenance, did not page anyone when
// they started, so their time-to-acknowledge and time-to-resolve would only measure the quiet period.
const incidentCTE = `WITH inc AS (
  SELECT i.service_id, i.state, i.urgency, i.triggered_at, i.acked_at, i.resolved_at,
         (i.state <> 'suppressed' AND NOT EXISTS (SELECT 1 FROM incident_event e WHERE e.incident_id = i.id AND e.kind = 'held')) AS paged
    FROM incident i WHERE i.triggered_at >= $1 AND i.triggered_at < $2)`

const ackSecs = `greatest(0, extract(epoch FROM acked_at - triggered_at))::float8`
const resSecs = `greatest(0, extract(epoch FROM resolved_at - triggered_at))::float8`

// statsCols are the shared aggregates, in the order the scans below read them.
const statsCols = `count(*), count(*) FILTER (WHERE state = 'resolved'),
  count(*) FILTER (WHERE state IN ('triggered','acknowledged','maintenance')), count(*) FILTER (WHERE paged), count(*) FILTER (WHERE urgency = 'high'),
  count(*) FILTER (WHERE paged AND acked_at IS NOT NULL),
  avg(` + ackSecs + `) FILTER (WHERE paged AND acked_at IS NOT NULL),
  percentile_cont(0.5) WITHIN GROUP (ORDER BY ` + ackSecs + `) FILTER (WHERE paged AND acked_at IS NOT NULL),
  count(*) FILTER (WHERE paged AND resolved_at IS NOT NULL),
  avg(` + resSecs + `) FILTER (WHERE paged AND resolved_at IS NOT NULL),
  percentile_cont(0.5) WITHIN GROUP (ORDER BY ` + resSecs + `) FILTER (WHERE paged AND resolved_at IS NOT NULL)`

type stats struct {
	Incidents   int      `json:"incidents"`
	Resolved    int      `json:"resolved"`
	Open        int      `json:"open"`
	Paged       int      `json:"paged"`
	HighUrgency int      `json:"high_urgency"`
	Acked       int      `json:"acknowledged"`
	MTTAMean    *float64 `json:"mtta_mean_seconds"`
	MTTAMedian  *float64 `json:"mtta_median_seconds"`
	ResolvedN   int      `json:"resolved_paged"`
	MTTRMean    *float64 `json:"mttr_mean_seconds"`
	MTTRMedian  *float64 `json:"mttr_median_seconds"`
}

func (st *stats) dest() []any {
	return []any{&st.Incidents, &st.Resolved, &st.Open, &st.Paged, &st.HighUrgency, &st.Acked, &st.MTTAMean, &st.MTTAMedian, &st.ResolvedN, &st.MTTRMean, &st.MTTRMedian}
}

type serviceRow struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Alerts int    `json:"alerts"`
	stats
}

type personRow struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Paged        int     `json:"incidents_paged"`
	NightPaged   int     `json:"night_incidents_paged"`
	Acknowledged int     `json:"acknowledged"`
	Resolved     int     `json:"resolved"`
	OnCallHours  float64 `json:"on_call_hours"`
}

func (s *Server) getAnalytics(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	q := r.URL.Query()
	var from, to time.Time
	var err error
	if v := q.Get("from"); v != "" {
		if from, err = time.Parse(time.RFC3339, v); err != nil {
			return nil, 0, bad("from must be an RFC 3339 time")
		}
	}
	if v := q.Get("to"); v != "" {
		if to, err = time.Parse(time.RFC3339, v); err != nil {
			return nil, 0, bad("to must be an RFC 3339 time")
		}
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return nil, 0, err
	}
	// days=N is "the last N days up to now", for callers that cannot know the server's clock.
	if v := q.Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 366 {
			return nil, 0, bad("days must be a whole number from 1 to 366")
		}
		if !from.IsZero() || !to.IsZero() {
			return nil, 0, bad("use either days or from and to, not both")
		}
		from = now.Add(-time.Duration(n) * 24 * time.Hour)
	}
	from, to, err = analytics.Period(from, to, now)
	if err != nil {
		return nil, 0, bad(err.Error())
	}

	var total stats
	if err := tx.QueryRow(ctx, incidentCTE+` SELECT `+statsCols+` FROM inc`, from, to).Scan(total.dest()...); err != nil {
		return nil, 0, err
	}
	var alerts int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM alert WHERE action = 'trigger' AND received_at >= $1 AND received_at < $2`, from, to).Scan(&alerts); err != nil {
		return nil, 0, err
	}

	// Per service.
	perSvc := map[string]*serviceRow{}
	rows, err := tx.Query(ctx, incidentCTE+` SELECT service_id::text, `+statsCols+` FROM inc GROUP BY service_id`, from, to)
	if err != nil {
		return nil, 0, err
	}
	for rows.Next() {
		sr := &serviceRow{}
		if err := rows.Scan(append([]any{&sr.ID}, sr.dest()...)...); err != nil {
			rows.Close()
			return nil, 0, err
		}
		perSvc[sr.ID] = sr
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	arows, err := tx.Query(ctx, `SELECT service_id::text, count(*) FROM alert WHERE action = 'trigger' AND received_at >= $1 AND received_at < $2 GROUP BY service_id`, from, to)
	if err != nil {
		return nil, 0, err
	}
	for arows.Next() {
		var id string
		var n int
		if err := arows.Scan(&id, &n); err != nil {
			arows.Close()
			return nil, 0, err
		}
		if perSvc[id] == nil {
			perSvc[id] = &serviceRow{ID: id}
		}
		perSvc[id].Alerts = n
	}
	arows.Close()
	if err := arows.Err(); err != nil {
		return nil, 0, err
	}
	names := map[string]string{}
	nrows, err := tx.Query(ctx, `SELECT id::text, name FROM service`)
	if err != nil {
		return nil, 0, err
	}
	for nrows.Next() {
		var id, name string
		if err := nrows.Scan(&id, &name); err != nil {
			nrows.Close()
			return nil, 0, err
		}
		names[id] = name
	}
	nrows.Close()
	services := []serviceRow{}
	for id, sr := range perSvc {
		sr.Name = names[id]
		services = append(services, *sr)
	}
	sort.Slice(services, func(i, j int) bool {
		if services[i].Incidents != services[j].Incidents {
			return services[i].Incidents > services[j].Incidents
		}
		return services[i].Name < services[j].Name
	})

	// Per day (UTC).
	var days []analytics.Day
	drows, err := tx.Query(ctx, `SELECT d, sum(i), sum(a) FROM (
	    SELECT (date_trunc('day', triggered_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC') AS d, 1 AS i, 0 AS a FROM incident WHERE triggered_at >= $1 AND triggered_at < $2
	    UNION ALL
	    SELECT (date_trunc('day', received_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'), 0, 1 FROM alert WHERE action = 'trigger' AND received_at >= $1 AND received_at < $2) x
	  GROUP BY d`, from, to)
	if err != nil {
		return nil, 0, err
	}
	for drows.Next() {
		var d analytics.Day
		if err := drows.Scan(&d.Day, &d.Incidents, &d.Alerts); err != nil {
			drows.Close()
			return nil, 0, err
		}
		days = append(days, d)
	}
	drows.Close()
	if err := drows.Err(); err != nil {
		return nil, 0, err
	}

	people, err := s.peopleLoad(ctx, tx, from, to, now)
	if err != nil {
		return nil, 0, err
	}
	return map[string]any{
		"period":   map[string]any{"from": from, "to": to},
		"summary":  map[string]any{"alerts": alerts, "stats": total},
		"daily":    analytics.FillDays(from, to, days),
		"services": services,
		"people":   people,
	}, http.StatusOK, nil
}

// peopleLoad answers "who carried the pager": incidents that paged each person (and how many first
// reached them at night, 22:00 to 08:00 in their own time zone), what they acknowledged and resolved,
// and hours on call. Hours cover only time that has already passed, and only where shifts were recorded.
func (s *Server) peopleLoad(ctx context.Context, tx tenancy.TenantTx, from, to, now time.Time) ([]personRow, error) {
	byID := map[string]*personRow{}
	get := func(id string) *personRow {
		if p := byID[id]; p != nil {
			return p
		}
		p := &personRow{ID: id}
		byID[id] = p
		return p
	}

	// One row per (person, incident): the local hour of the first notification that was delivered.
	// A zone name the database does not know falls back to UTC rather than failing the report.
	rows, err := tx.Query(ctx, `WITH tz AS (SELECT name FROM pg_timezone_names)
	  SELECT DISTINCT ON (n.user_id, n.incident_id) n.user_id::text,
	         extract(hour FROM coalesce(n.delivered_at, n.created_at) AT TIME ZONE coalesce(z.name, 'UTC'))::int
	    FROM notification n JOIN app_user u ON u.id = n.user_id LEFT JOIN tz z ON z.name = u.timezone
	   WHERE n.purpose = 'incident' AND n.state = 'sent' AND coalesce(n.delivered_at, n.created_at) >= $1 AND coalesce(n.delivered_at, n.created_at) < $2
	   ORDER BY n.user_id, n.incident_id, coalesce(n.delivered_at, n.created_at)`, from, to)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var hour int
		if err := rows.Scan(&id, &hour); err != nil {
			rows.Close()
			return nil, err
		}
		p := get(id)
		p.Paged++
		if analytics.NightHour(hour) {
			p.NightPaged++
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	erows, err := tx.Query(ctx, `SELECT substr(actor, 6), kind, count(DISTINCT incident_id) FROM incident_event
	   WHERE kind IN ('acknowledged','resolved') AND actor LIKE 'user:%' AND ts >= $1 AND ts < $2 GROUP BY 1, 2`, from, to)
	if err != nil {
		return nil, err
	}
	for erows.Next() {
		var id, kind string
		var n int
		if err := erows.Scan(&id, &kind, &n); err != nil {
			erows.Close()
			return nil, err
		}
		if kind == "acknowledged" {
			get(id).Acknowledged = n
		} else {
			get(id).Resolved = n
		}
	}
	erows.Close()
	if err := erows.Err(); err != nil {
		return nil, err
	}

	end := to
	if now.Before(end) {
		end = now // a shift that has not happened yet is not load
	}
	spans := map[string][]analytics.Span{}
	if end.After(from) {
		srows, err := tx.Query(ctx, `SELECT user_id::text, starts_at_utc, ends_at_utc FROM shift WHERE ends_at_utc > $1 AND starts_at_utc < $2 LIMIT 200000`, from, end)
		if err != nil {
			return nil, err
		}
		for srows.Next() {
			var id string
			var sp analytics.Span
			if err := srows.Scan(&id, &sp.Start, &sp.End); err != nil {
				srows.Close()
				return nil, err
			}
			spans[id] = append(spans[id], sp)
		}
		srows.Close()
		if err := srows.Err(); err != nil {
			return nil, err
		}
		for id, sp := range spans {
			get(id).OnCallHours = analytics.MergedHours(sp, from, end)
		}
	}

	names := map[string]string{}
	nrows, err := tx.Query(ctx, `SELECT u.id::text, u.name FROM membership m JOIN app_user u ON u.id = m.user_id`)
	if err != nil {
		return nil, err
	}
	for nrows.Next() {
		var id, name string
		if err := nrows.Scan(&id, &name); err != nil {
			nrows.Close()
			return nil, err
		}
		names[id] = name
	}
	nrows.Close()
	if err := nrows.Err(); err != nil {
		return nil, err
	}
	out := []personRow{}
	for id, p := range byID {
		p.Name = names[id]
		if p.Name == "" {
			p.Name = "Former member"
		}
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Paged != out[j].Paged {
			return out[i].Paged > out[j].Paged
		}
		if out[i].OnCallHours != out[j].OnCallHours {
			return out[i].OnCallHours > out[j].OnCallHours
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}
