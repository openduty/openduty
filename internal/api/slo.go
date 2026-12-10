package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/tenancy"
)

const maxSLOs = 200

func (s *Server) sloRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/slos", s.with(tenancy.ActionRead, s.listSLOs))
	mux.HandleFunc("POST /api/v1/slos", s.with(tenancy.ActionManage, s.createSLO))
	mux.HandleFunc("PATCH /api/v1/slos/{id}", s.with(tenancy.ActionManage, s.updateSLO))
	mux.HandleFunc("DELETE /api/v1/slos/{id}", s.with(tenancy.ActionManage, s.deleteSLO))
}

type sloIn struct {
	CheckID    *string  `json:"check_id"`
	Name       *string  `json:"name"`
	Target     *float64 `json:"target"`
	WindowDays *int     `json:"window_days"`
	Enabled    *bool    `json:"enabled"`
}

type sloOut struct {
	ID         string           `json:"id"`
	CheckID    string           `json:"check_id"`
	CheckName  string           `json:"check_name"`
	Name       string           `json:"name"`
	Target     float64          `json:"target"`
	WindowDays int              `json:"window_days"`
	Enabled    bool             `json:"enabled"`
	Status     checks.SLOStatus `json:"status"`
}

func validSLO(name string, target float64, days int) error {
	switch {
	case strings.TrimSpace(name) == "" || len(name) > 120:
		return bad("name is required, up to 120 characters")
	case target < 90 || target >= 100:
		return bad("target must be at least 90 and below 100 (a percentage, for example 99.9)")
	case !slices.Contains(checks.SLOWindows, days):
		return bad("window_days must be one of 7, 14, 28 or 30")
	}
	return nil
}

func (s *Server) loadSLO(ctx context.Context, tx tenancy.TenantTx, where string, args ...any) ([]sloOut, error) {
	rows, err := tx.Query(ctx, `SELECT s.id::text, s.check_id::text, c.name, s.name, s.target::float8, s.window_days, s.enabled, s.state
	    FROM slo s JOIN check_def c ON c.org_id = s.org_id AND c.id = s.check_id `+where+` ORDER BY s.name, s.id LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	type row struct {
		sloOut
		state string
	}
	var found []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.ID, &r.CheckID, &r.CheckName, &r.Name, &r.Target, &r.WindowDays, &r.Enabled, &r.state); err != nil {
			rows.Close()
			return nil, err
		}
		found = append(found, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	out := make([]sloOut, 0, len(found))
	for _, r := range found {
		c, err := checks.SLOCounts(ctx, tx, r.CheckID, r.WindowDays, now)
		if err != nil {
			return nil, err
		}
		r.Status = checks.Status(c, r.Target, r.WindowDays, r.state)
		out = append(out, r.sloOut)
	}
	return out, nil
}

func (s *Server) listSLOs(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	where, args := "", []any{}
	if id := r.URL.Query().Get("check_id"); id != "" {
		where, args = "WHERE s.check_id = $1::uuid ", append(args, id)
	}
	out, err := s.loadSLO(ctx, tx, where, args...)
	if err != nil {
		return nil, 0, bad("check_id is not valid")
	}
	return map[string]any{"slos": out}, http.StatusOK, nil
}

func (s *Server) createSLO(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in sloIn
	if err := decodeBody(r, &in); err != nil || in.CheckID == nil || in.Name == nil || in.Target == nil || in.WindowDays == nil {
		return nil, 0, bad("check_id, name, target and window_days are required")
	}
	if err := validSLO(*in.Name, *in.Target, *in.WindowDays); err != nil {
		return nil, 0, err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM slo`).Scan(&n); err != nil {
		return nil, 0, err
	}
	if n >= maxSLOs {
		return nil, 0, bad("an organization can have at most 200 objectives")
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM check_def WHERE id::text = lower($1))`, *in.CheckID).Scan(&exists); err != nil || !exists {
		return nil, 0, bad("check_id does not name a check")
	}
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM slo WHERE name = $1)`, *in.Name).Scan(&exists); err != nil {
		return nil, 0, err
	} else if exists {
		return nil, 0, conflict("an objective with that name already exists")
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO slo (org_id, check_id, name, target, window_days, created_by)
	    VALUES ($1::uuid, $2::uuid, $3, $4, $5, nullif($6,'')::uuid) RETURNING id::text`,
		tx.OrgID(), *in.CheckID, *in.Name, *in.Target, *in.WindowDays, userID).Scan(&id); err != nil {
		return nil, 0, err
	}
	if err := checks.ScheduleSLO(ctx, tx, id); err != nil {
		return nil, 0, err
	}
	// An objective created while the check is already burning says so now, not a minute later.
	if _, err := checks.EvaluateSLO(ctx, tx, s.Engine.Raiser(), id, time.Now()); err != nil {
		return nil, 0, err
	}
	got, err := s.loadSLO(ctx, tx, "WHERE s.id = $1::uuid ", id)
	if err != nil || len(got) != 1 {
		return nil, 0, err
	}
	return got[0], http.StatusCreated, nil
}

func (s *Server) updateSLO(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	var in sloIn
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("invalid body")
	}
	var name string
	var target float64
	var days int
	var enabled bool
	err := tx.QueryRow(ctx, `SELECT id::text, name, target::float8, window_days, enabled FROM slo WHERE id::text = lower($1) FOR UPDATE`, id).Scan(&id, &name, &target, &days, &enabled)
	if err != nil {
		return nil, 0, notFound("objective not found")
	}
	wasEnabled := enabled
	if in.Name != nil {
		name = *in.Name
	}
	if in.Target != nil {
		target = *in.Target
	}
	if in.WindowDays != nil {
		days = *in.WindowDays
	}
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	if err := validSLO(name, target, days); err != nil {
		return nil, 0, err
	}
	var taken bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM slo WHERE name = $1 AND id::text <> lower($2))`, name, id).Scan(&taken); err != nil {
		return nil, 0, err
	} else if taken {
		return nil, 0, conflict("an objective with that name already exists")
	}
	if _, err := tx.Exec(ctx, `UPDATE slo SET name = $2, target = $3, window_days = $4, enabled = $5 WHERE id::text = lower($1)`, id, name, target, days, enabled); err != nil {
		return nil, 0, err
	}
	// The alert in force may no longer match the new numbers (or the objective was switched off):
	// settle it now rather than at the next minute. Switching on arms the timer again.
	if _, err := checks.EvaluateSLO(ctx, tx, s.Engine.Raiser(), id, time.Now()); err != nil {
		return nil, 0, err
	}
	if enabled && !wasEnabled {
		if err := checks.ScheduleSLO(ctx, tx, id); err != nil {
			return nil, 0, err
		}
	}
	got, err := s.loadSLO(ctx, tx, "WHERE s.id::text = lower($1) ", id)
	if err != nil || len(got) != 1 {
		return nil, 0, err
	}
	return got[0], http.StatusOK, nil
}

func (s *Server) deleteSLO(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM slo WHERE id::text = lower($1))`, id).Scan(&exists); err != nil || !exists {
		return nil, 0, notFound("objective not found")
	}
	if err := checks.ResolveSLO(ctx, tx, s.Engine.Raiser(), strings.ToLower(id)); err != nil {
		return nil, 0, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM slo WHERE id::text = lower($1)`, id); err != nil {
		return nil, 0, err
	}
	return map[string]string{"state": "deleted"}, http.StatusOK, nil
}
