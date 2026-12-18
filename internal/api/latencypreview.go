package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/adaptive"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) latencyPreviewRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/checks/{id}/latency-preview", s.with(tenancy.ActionRead, s.latencyPreview))
}

// latencyPreview shows what adaptive latency alerts would have done over a check's own history, next to a fixed
// limit if one is given. It only reads: it creates no alert, pages nobody, and changes no check or objective.
func (s *Server) latencyPreview(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	q := r.URL.Query()
	days := 21
	if v := q.Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < adaptive.LearnDays+1 || n > 60 {
			return nil, 0, bad("days must be a whole number from 8 to 60: the first 7 days are used for learning")
		}
		days = n
	}
	o := adaptive.Options{Sensitivity: 3}
	if v := q.Get("sensitivity"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f < 2 || f > 6 {
			return nil, 0, bad("sensitivity must be a number from 2 to 6")
		}
		o.Sensitivity = f
	}
	if v := q.Get("fixed_ms"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f <= 0 || f > 600000 {
			return nil, 0, bad("fixed_ms must be a number of milliseconds from 1 to 600000")
		}
		o.FixedMS = f
	}
	id := r.PathValue("id")
	var name, kind string
	err := tx.QueryRow(ctx, `SELECT name, kind FROM check_def WHERE id = $1::uuid`, id).Scan(&name, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, notFound("check not found")
	}
	if err != nil {
		return nil, 0, bad("invalid check id")
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT date_trunc('hour', now())`).Scan(&now); err != nil {
		return nil, 0, err
	}
	end := now.UTC() // the current, unfinished hour is left out
	start := end.Add(-time.Duration(days) * 24 * time.Hour)

	// Mean latency per hour across agents, from raw results and the two rollup tiers (which never overlap). A
	// rollup bucket counts only when it lies wholly inside the span, as for objectives.
	rows, err := tx.Query(ctx, `
	  WITH ev AS (
	    SELECT ts AS at, 1::bigint AS n, latency_ms::bigint AS lat FROM check_result WHERE NOT observation_error AND check_id = $1::uuid AND ts >= $2 AND ts < $3
	    UNION ALL
	    SELECT bucket, total, latency_sum_ms FROM check_rollup_1m WHERE check_id = $1::uuid AND bucket >= $2 AND bucket + interval '1 minute' <= $3
	    UNION ALL
	    SELECT bucket, total, latency_sum_ms FROM check_rollup_1h WHERE check_id = $1::uuid AND bucket >= $2 AND bucket + interval '1 hour' <= $3)
	  SELECT date_trunc('hour', at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', sum(lat)::float8 / nullif(sum(n), 0), sum(n)
	    FROM ev GROUP BY 1 ORDER BY 1`, id, start, end)
	if err != nil {
		return nil, 0, err
	}
	var hours []adaptive.Hour
	for rows.Next() {
		var h adaptive.Hour
		var mean *float64
		var n int64
		if err := rows.Scan(&h.Start, &mean, &n); err != nil {
			rows.Close()
			return nil, 0, err
		}
		if mean != nil {
			h.LatencyMS, h.Samples = *mean, int(n)
			hours = append(hours, h)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	res := adaptive.Analyze(hours, start, end, o)
	return map[string]any{
		"check":  map[string]any{"id": id, "name": name, "kind": kind},
		"period": map[string]any{"from": start, "to": end, "days": days},
		"preview": map[string]any{
			"enabled": false,
			"note": "A preview only: nothing here raises an alert or pages anyone. The first 7 days with results are used for learning and are not judged. " +
				"Hours with fewer than 3 results or none are left out and never extend a slowdown.",
		},
		"settings": map[string]any{"sensitivity": o.Sensitivity, "fixed_ms": o.FixedMS},
		"summary":  res.Summary,
		"windows":  res.Windows,
		"points":   res.Points,
	}, http.StatusOK, nil
}
