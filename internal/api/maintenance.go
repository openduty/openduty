package api

import (
	"context"
	"net/http"
	"time"

	"github.com/openduty/openduty/internal/maintenance"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) maintenanceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/maintenance-windows", s.with(tenancy.ActionRead, s.listWindows))
	mux.HandleFunc("POST /api/v1/maintenance-windows", s.with(tenancy.ActionManage, s.createWindow))
	mux.HandleFunc("PATCH /api/v1/maintenance-windows/{id}", s.with(tenancy.ActionManage, s.updateWindow))
	mux.HandleFunc("DELETE /api/v1/maintenance-windows/{id}", s.with(tenancy.ActionManage, s.cancelWindow))
}

type windowIn struct {
	Name        *string    `json:"name"`
	ServiceID   *string    `json:"service_id"` // null/absent on create = every service
	StartsAt    *time.Time `json:"starts_at"`
	EndsAt      *time.Time `json:"ends_at"`
	Recurrence  *string    `json:"recurrence"`
	RepeatUntil *time.Time `json:"repeat_until"`
	Timezone    *string    `json:"timezone"`
	PublicNote  *string    `json:"public_note"`
}

func (s *Server) createWindow(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in windowIn
	if err := decodeBody(r, &in); err != nil || in.Name == nil || *in.Name == "" || in.StartsAt == nil || in.EndsAt == nil {
		return nil, 0, bad("name, starts_at and ends_at are required")
	}
	rec, zone, note := "none", "UTC", ""
	if in.Recurrence != nil {
		rec = *in.Recurrence
	}
	if in.Timezone != nil && *in.Timezone != "" {
		zone = *in.Timezone
	}
	if in.PublicNote != nil {
		note = *in.PublicNote
	}
	w := maintenance.Window{Start: *in.StartsAt, End: *in.EndsAt, Recurrence: rec, Until: in.RepeatUntil, Zone: zone}
	if err := w.Validate(); err != nil {
		return nil, 0, bad(err.Error())
	}
	if rec == "none" && !in.EndsAt.After(time.Now()) {
		return nil, 0, bad("ends_at is in the past")
	}
	if len(note) > 500 {
		return nil, 0, bad("public_note is limited to 500 characters")
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO maintenance_window (org_id, service_id, name, starts_at, ends_at, recurrence, repeat_until, timezone, public_note, created_by)
	    VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9, $10::uuid) RETURNING id::text`,
		tx.OrgID(), in.ServiceID, *in.Name, w.Start, w.End, rec, w.Until, zone, note, userID).Scan(&id); err != nil {
		return nil, 0, bad("could not create the window (unknown service, or a name over 200 characters)")
	}
	return map[string]any{"id": id}, http.StatusCreated, nil
}

func (s *Server) listWindows(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, service_id::text, name, starts_at, ends_at, recurrence, repeat_until, timezone, public_note, cancelled_at, now()
	    FROM maintenance_window ORDER BY starts_at DESC LIMIT 200`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, name, rec, zone, note string
		var svc *string
		var w maintenance.Window
		var cancelled *time.Time
		var now time.Time
		if err := rows.Scan(&id, &svc, &name, &w.Start, &w.End, &rec, &w.Until, &zone, &note, &cancelled, &now); err != nil {
			return nil, 0, err
		}
		w.Recurrence, w.Zone = rec, zone
		status := "ended"
		var current, next any
		switch end, active := w.ActiveAt(now); {
		case cancelled != nil:
			status = "cancelled"
		case active:
			status, current = "active", end
		default:
			if n, ok := w.NextStart(now); ok {
				status, next = "upcoming", n
			}
		}
		out = append(out, map[string]any{"id": id, "service_id": svc, "name": name, "starts_at": w.Start, "ends_at": w.End,
			"recurrence": rec, "repeat_until": w.Until, "timezone": zone, "public_note": note, "status": status,
			"active_until": current, "next_start": next})
	}
	return map[string]any{"maintenance_windows": out}, http.StatusOK, rows.Err()
}

// updateWindow changes a window. Anything held that is no longer covered (the
// window was shortened) is paged now; anything still covered keeps waiting, and
// extending a window simply moves the moment it is released.
func (s *Server) updateWindow(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	var in windowIn
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("invalid body")
	}
	var w maintenance.Window
	var rec, zone string
	if err := tx.QueryRow(ctx, `SELECT starts_at, ends_at, recurrence, repeat_until, timezone FROM maintenance_window WHERE id = $1::uuid AND cancelled_at IS NULL`, id).
		Scan(&w.Start, &w.End, &rec, &w.Until, &zone); err != nil {
		return nil, 0, notFound("window not found (or already cancelled)")
	}
	w.Recurrence, w.Zone = rec, zone
	if in.StartsAt != nil {
		w.Start = *in.StartsAt
	}
	if in.EndsAt != nil {
		w.End = *in.EndsAt
	}
	if in.RepeatUntil != nil {
		w.Until = in.RepeatUntil
	}
	if err := w.Validate(); err != nil {
		return nil, 0, bad(err.Error())
	}
	if in.PublicNote != nil && len(*in.PublicNote) > 500 {
		return nil, 0, bad("public_note is limited to 500 characters")
	}
	if _, err := tx.Exec(ctx, `UPDATE maintenance_window SET name = coalesce($2, name), starts_at = $3, ends_at = $4, repeat_until = $5,
	    public_note = coalesce($6, public_note) WHERE id = $1::uuid`, id, in.Name, w.Start, w.End, w.Until, in.PublicNote); err != nil {
		return nil, 0, bad("could not update the window")
	}
	n, err := s.Engine.ReleaseHeld(ctx, tx)
	return map[string]any{"status": "updated", "released_incidents": n}, http.StatusOK, err
}

func (s *Server) cancelWindow(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	ct, err := tx.Exec(ctx, `UPDATE maintenance_window SET cancelled_at = now() WHERE id = $1::uuid AND cancelled_at IS NULL`, r.PathValue("id"))
	if err != nil {
		return nil, 0, bad("invalid id")
	}
	if ct.RowsAffected() == 0 {
		return nil, 0, notFound("window not found (or already cancelled)")
	}
	n, err := s.Engine.ReleaseHeld(ctx, tx)
	return map[string]any{"status": "cancelled", "released_incidents": n}, http.StatusOK, err
}
