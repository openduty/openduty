package api

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/github"
	"github.com/openduty/openduty/internal/heartbeat"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) pingRoutes(mux *routeMux) {
	for _, m := range []string{"GET", "POST", "HEAD", "PUT"} {
		mux.HandleFunc(m+" /ping/{token}", s.handlePing("success"))
		mux.HandleFunc(m+" /ping/{token}/start", s.handlePing("start"))
		mux.HandleFunc(m+" /ping/{token}/fail", s.handlePing("fail"))
	}
	mux.HandleFunc("GET /api/v1/heartbeats", s.with(tenancy.ActionRead, s.listHeartbeats))
	mux.HandleFunc("POST /api/v1/heartbeats", s.with(tenancy.ActionManage, s.createHeartbeat))
	mux.HandleFunc("PATCH /api/v1/heartbeats/{id}", s.with(tenancy.ActionManage, s.updateHeartbeat))
	mux.HandleFunc("DELETE /api/v1/heartbeats/{id}", s.with(tenancy.ActionManage, s.deleteHeartbeat))
}

// handlePing never reveals more than found/not-found, and keeps only a
// bounded prefix of any body (redacted by the evidence layer).
func (s *Server) handlePing(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body string
		if r.Body != nil && kind == "fail" {
			b, _ := io.ReadAll(io.LimitReader(r.Body, heartbeat.MaxBody))
			body = string(b)
		}
		store := s.PingStore
		if store == nil {
			store = s.Store
		}
		timeout := s.PingTimeout
		if timeout <= 0 {
			timeout = 5 * time.Second
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		ping := heartbeat.Ping
		if strings.HasPrefix(r.PathValue("token"), "ghw_") {
			ping = github.Ping
		}
		res, err := ping(ctx, store, s.Engine, r.PathValue("token"), kind, body)
		switch {
		case err != nil && ctx.Err() != nil:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "ping temporarily unavailable", http.StatusServiceUnavailable)
		case err != nil:
			s.log().Error("ping", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		case !res.Found:
			http.Error(w, "not found", http.StatusNotFound)
		default:
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = io.WriteString(w, "OK")
		}
	}
}

func (s *Server) listHeartbeats(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, service_id::text, name, state, interval_seconds, grace_seconds, last_ping_at, expected_by,
	        last_start_at, last_status, last_duration_ms, max_duration_seconds, overrun FROM heartbeat ORDER BY name`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, svc, name, state string
		var iv, gr int
		var last, lastStart *time.Time
		var exp time.Time
		var lastStatus *string
		var lastDur *int64
		var maxDur *int
		var overrun bool
		if err := rows.Scan(&id, &svc, &name, &state, &iv, &gr, &last, &exp, &lastStart, &lastStatus, &lastDur, &maxDur, &overrun); err != nil {
			return nil, 0, err
		}
		out = append(out, map[string]any{"id": id, "service_id": svc, "name": name, "state": state,
			"interval_seconds": iv, "grace_seconds": gr, "last_ping_at": last, "expected_by": exp,
			"last_start_at": lastStart, "last_duration_ms": lastDur, "max_duration_seconds": maxDur,
			// running: a start ping arrived and nothing has finished it since.
			"running": lastStatus != nil && *lastStatus == "start", "overrun": overrun})
	}
	return map[string]any{"heartbeats": out}, http.StatusOK, rows.Err()
}

func (s *Server) createHeartbeat(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		ServiceID       string `json:"service_id"`
		Name            string
		IntervalSeconds int `json:"interval_seconds"`
		GraceSeconds    int `json:"grace_seconds"`
		// MaxDurationSeconds is the longest a run may take between its /start and finish
		// pings before an incident is raised. 0 or absent means no limit.
		MaxDurationSeconds int `json:"max_duration_seconds"`
	}
	if err := decodeBody(r, &in); err != nil || in.ServiceID == "" || in.Name == "" || in.IntervalSeconds < 10 {
		return nil, 0, bad("service_id, name and interval_seconds (>= 10) are required")
	}
	if in.MaxDurationSeconds < 0 || in.MaxDurationSeconds > int(heartbeat.MaxDurationLimit/time.Second) {
		return nil, 0, bad("max_duration_seconds must be between 1 and 604800 (7 days), or 0 for no limit")
	}
	if err := requireActiveService(ctx, tx, in.ServiceID); err != nil {
		return nil, 0, err
	}
	id, tok, err := heartbeat.Create(ctx, tx, in.ServiceID, in.Name, time.Duration(in.IntervalSeconds)*time.Second, time.Duration(in.GraceSeconds)*time.Second,
		heartbeat.WithMaxDuration(time.Duration(in.MaxDurationSeconds)*time.Second))
	if err != nil {
		return nil, 0, bad("could not create heartbeat (duplicate name or unknown service)")
	}
	return map[string]any{"id": id, "ping_path": "/ping/" + tok}, http.StatusCreated, nil
}

// updateHeartbeat changes a heartbeat's name or timing. max_duration_seconds = 0
// removes the run-time limit.
func (s *Server) updateHeartbeat(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		Name               *string `json:"name"`
		IntervalSeconds    *int    `json:"interval_seconds"`
		GraceSeconds       *int    `json:"grace_seconds"`
		MaxDurationSeconds *int    `json:"max_duration_seconds"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("invalid body")
	}
	if (in.Name != nil && strings.TrimSpace(*in.Name) == "") || (in.IntervalSeconds != nil && *in.IntervalSeconds < 10) ||
		(in.GraceSeconds != nil && *in.GraceSeconds < 0) ||
		(in.MaxDurationSeconds != nil && (*in.MaxDurationSeconds < 0 || *in.MaxDurationSeconds > int(heartbeat.MaxDurationLimit/time.Second))) {
		return nil, 0, bad("name must not be empty, interval_seconds >= 10, grace_seconds >= 0, max_duration_seconds 0-604800")
	}
	// -1 means "leave alone"; 0 clears the limit.
	maxArg := -1
	if in.MaxDurationSeconds != nil {
		maxArg = *in.MaxDurationSeconds
	}
	tag, err := tx.Exec(ctx, `UPDATE heartbeat SET name = coalesce($2, name),
	      interval_seconds = coalesce($3, interval_seconds), grace_seconds = coalesce($4, grace_seconds),
	      max_duration_seconds = CASE WHEN $5::int < 0 THEN max_duration_seconds WHEN $5::int = 0 THEN NULL ELSE $5::int END
	    WHERE id = $1::uuid`, r.PathValue("id"), in.Name, in.IntervalSeconds, in.GraceSeconds, maxArg)
	if err != nil {
		return nil, 0, bad("could not update heartbeat (duplicate name?)")
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("heartbeat not found")
	}
	return map[string]string{"status": "updated"}, http.StatusOK, nil
}

func (s *Server) deleteHeartbeat(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM heartbeat WHERE id = $1::uuid`, r.PathValue("id"))
	if err != nil {
		return nil, 0, err
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("heartbeat not found")
	}
	return map[string]string{"status": "deleted"}, http.StatusOK, nil
}
