package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/ical"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) icalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/me/ical", s.with(tenancy.ActionRead, s.getICal))
	mux.HandleFunc("POST /api/v1/me/ical", s.with(tenancy.ActionRead, s.createICal))
	mux.HandleFunc("DELETE /api/v1/me/ical", s.with(tenancy.ActionRead, s.deleteICal))
	// The address itself is the credential; it is not behind a login.
	mux.HandleFunc("GET /ical/{file}", s.serveICal)
}

func (s *Server) getICal(ctx context.Context, tx tenancy.TenantTx, me string, _ *http.Request) (any, int, error) {
	var created *time.Time
	err := tx.QueryRow(ctx, `SELECT min(created_at) FROM ical_token WHERE user_id = $1::uuid`, me).Scan(&created)
	return map[string]any{"enabled": created != nil, "created_at": created}, http.StatusOK, err
}

// createICal makes a new secret address, replacing any earlier one. The address is returned once
// and cannot be read back; losing it means making another.
func (s *Server) createICal(ctx context.Context, tx tenancy.TenantTx, me string, r *http.Request) (any, int, error) {
	tok, hash, err := tenancy.NewFeedToken()
	if err != nil {
		return nil, 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ical_token (org_id, user_id, token_hash) VALUES ($1::uuid, $2::uuid, $3)
	    ON CONFLICT (org_id, user_id) DO UPDATE SET token_hash = EXCLUDED.token_hash, created_at = now()`, tx.OrgID(), me, hash); err != nil {
		return nil, 0, err
	}
	base := strings.TrimRight(s.BaseURL, "/")
	if base == "" {
		base = "http://" + r.Host
	}
	return map[string]any{"url": base + "/ical/" + tok + ".ics"}, http.StatusCreated, nil
}

func (s *Server) deleteICal(ctx context.Context, tx tenancy.TenantTx, me string, _ *http.Request) (any, int, error) {
	_, err := tx.Exec(ctx, `DELETE FROM ical_token WHERE user_id = $1::uuid`, me)
	return map[string]string{"status": "revoked"}, http.StatusOK, err
}

func (s *Server) serveICal(w http.ResponseWriter, r *http.Request) {
	tok, ok := strings.CutSuffix(r.PathValue("file"), ".ics")
	if !ok {
		http.NotFound(w, r)
		return
	}
	f, found, err := s.Store.ICalFeed(r.Context(), tok)
	if err != nil {
		s.log().Error("ical feed", "err", err)
		http.Error(w, "unavailable", http.StatusInternalServerError)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	domain := "openduty"
	if u, err := url.Parse(s.BaseURL); err == nil && u.Hostname() != "" {
		domain = u.Hostname()
	}
	h := w.Header()
	h.Set("Content-Type", "text/calendar; charset=utf-8")
	h.Set("Cache-Control", "private, max-age=300")
	h.Set("X-Robots-Tag", "noindex")
	h.Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(ical.Calendar(f.Person, f.Org, f.Shifts, s.now(), domain)))
}
