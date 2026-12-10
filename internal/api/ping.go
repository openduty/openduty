package api

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/openduty/openduty/internal/heartbeat"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) pingRoutes(mux *http.ServeMux) {
	for _, m := range []string{"GET", "POST", "HEAD", "PUT"} {
		mux.HandleFunc(m+" /ping/{token}", s.handlePing("success"))
		mux.HandleFunc(m+" /ping/{token}/start", s.handlePing("start"))
		mux.HandleFunc(m+" /ping/{token}/fail", s.handlePing("fail"))
	}
	mux.HandleFunc("GET /api/v1/heartbeats", s.with(tenancy.ActionRead, s.listHeartbeats))
	mux.HandleFunc("POST /api/v1/heartbeats", s.with(tenancy.ActionManage, s.createHeartbeat))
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
		res, err := heartbeat.Ping(r.Context(), s.Store, s.Engine, r.PathValue("token"), kind, body)
		switch {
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
	rows, err := tx.Query(ctx, `SELECT id::text, service_id::text, name, state, interval_seconds, grace_seconds, last_ping_at, expected_by FROM heartbeat ORDER BY name`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, svc, name, state string
		var iv, gr int
		var last *time.Time
		var exp time.Time
		if err := rows.Scan(&id, &svc, &name, &state, &iv, &gr, &last, &exp); err != nil {
			return nil, 0, err
		}
		out = append(out, map[string]any{"id": id, "service_id": svc, "name": name, "state": state,
			"interval_seconds": iv, "grace_seconds": gr, "last_ping_at": last, "expected_by": exp})
	}
	return map[string]any{"heartbeats": out}, http.StatusOK, rows.Err()
}

func (s *Server) createHeartbeat(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		ServiceID       string `json:"service_id"`
		Name            string
		IntervalSeconds int `json:"interval_seconds"`
		GraceSeconds    int `json:"grace_seconds"`
	}
	if err := decodeBody(r, &in); err != nil || in.ServiceID == "" || in.Name == "" || in.IntervalSeconds < 10 {
		return nil, 0, bad("service_id, name and interval_seconds (>= 10) are required")
	}
	id, tok, err := heartbeat.Create(ctx, tx, in.ServiceID, in.Name, time.Duration(in.IntervalSeconds)*time.Second, time.Duration(in.GraceSeconds)*time.Second)
	if err != nil {
		return nil, 0, bad("could not create heartbeat (duplicate name or unknown service)")
	}
	return map[string]any{"id": id, "ping_path": "/ping/" + tok}, http.StatusCreated, nil
}
