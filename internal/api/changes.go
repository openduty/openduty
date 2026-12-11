package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/tenancy"
)

// Change events are what happened to a service just before it broke: a deploy, a config change, a flag.
// They are posted by CI or a deploy tool with the same service token alerts use, and read by people.
// They never page anyone.

func (s *Server) changeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/changes", s.handleChange)
	mux.HandleFunc("GET /api/v1/changes", s.with(tenancy.ActionRead, s.listChanges))
}

var changeKinds = map[string]bool{"deploy": true, "config": true, "flag": true, "other": true}

const (
	maxChangeAge    = 30 * 24 * time.Hour // a change can be back-dated this far
	maxChangeFuture = 5 * time.Minute     // and forward-dated only for clock skew
)

type changeIn struct {
	Title      string `json:"title"`
	Kind       string `json:"kind"`
	URL        string `json:"url"`
	Actor      string `json:"actor"`
	Time       string `json:"time"`
	ExternalID string `json:"external_id"`
}

// cleanLine trims and rejects control characters, so a title cannot break a log line or a chat message.
func cleanLine(v string) (string, bool) {
	v = strings.TrimSpace(v)
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	return v, true
}

func (s *Server) handleChange(w http.ResponseWriter, r *http.Request) {
	org, svc, ok, err := s.resolveService(r.Context(), bearer(r))
	if err != nil {
		s.log().Error("resolve service token", "err", err)
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !ok {
		httpErr(w, http.StatusUnauthorized, "invalid token")
		return
	}
	var in changeIn
	if !s.decode(w, r, &in) {
		return
	}
	title, okT := cleanLine(in.Title)
	switch {
	case !okT || title == "":
		httpErr(w, http.StatusBadRequest, "title is required and must be one line")
		return
	case utf8.RuneCountInString(title) > 200:
		httpErr(w, http.StatusBadRequest, "title is at most 200 characters")
		return
	}
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if kind == "" {
		kind = "deploy"
	}
	if !changeKinds[kind] {
		httpErr(w, http.StatusBadRequest, "kind must be one of deploy, config, flag, other")
		return
	}
	link := strings.TrimSpace(in.URL)
	if link != "" {
		u, err := url.Parse(link)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || len(link) > 500 {
			httpErr(w, http.StatusBadRequest, "url must be an http(s) link of at most 500 characters")
			return
		}
	}
	actor, okA := cleanLine(in.Actor)
	if !okA || utf8.RuneCountInString(actor) > 100 {
		httpErr(w, http.StatusBadRequest, "actor is at most 100 characters on one line")
		return
	}
	ext, okE := cleanLine(in.ExternalID)
	if !okE || utf8.RuneCountInString(ext) > 100 {
		httpErr(w, http.StatusBadRequest, "external_id is at most 100 characters on one line")
		return
	}
	now := s.now()
	at := now
	if t := strings.TrimSpace(in.Time); t != "" {
		at, err = time.Parse(time.RFC3339, t)
		if err != nil {
			httpErr(w, http.StatusBadRequest, "time must be RFC 3339, such as 2026-05-01T12:00:00Z")
			return
		}
		if at.After(now.Add(maxChangeFuture)) || at.Before(now.Add(-maxChangeAge)) {
			httpErr(w, http.StatusBadRequest, "time must be within the last 30 days and not in the future")
			return
		}
	}
	var id string
	dup := false
	err = s.Store.InTenant(r.Context(), org, "", func(tx tenancy.TenantTx) error {
		var extArg any
		if ext != "" {
			extArg = ext
		}
		err := tx.QueryRow(r.Context(), `INSERT INTO change_event (org_id, service_id, ts, kind, title, url, actor, external_id)
			VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6,$7,$8)
			ON CONFLICT (org_id, service_id, external_id) WHERE external_id IS NOT NULL DO NOTHING
			RETURNING id::text`, org, svc, at, kind, title, link, actor, extArg).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			dup = true
			return tx.QueryRow(r.Context(), `SELECT id::text FROM change_event WHERE service_id = $1::uuid AND external_id = $2`, svc, ext).Scan(&id)
		}
		return err
	})
	if err != nil {
		s.log().Error("record change", "err", err)
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	code := http.StatusCreated
	if dup {
		code = http.StatusOK
	}
	writeJSON(w, code, map[string]any{"id": id, "duplicate": dup})
}

type changeOut struct {
	ID          string    `json:"id"`
	ServiceID   string    `json:"service_id"`
	ServiceName string    `json:"service_name"`
	Time        time.Time `json:"time"`
	Kind        string    `json:"kind"`
	Title       string    `json:"title"`
	URL         string    `json:"url"`
	Actor       string    `json:"actor"`
}

func (s *Server) listChanges(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 200 {
			return nil, 0, bad("limit must be 1-200")
		}
		limit = n
	}
	svc := r.URL.Query().Get("service")
	rows, err := tx.Query(ctx, `SELECT c.id::text, c.service_id::text, s.name, c.ts, c.kind, c.title, c.url, c.actor
		FROM change_event c JOIN service s ON s.org_id = c.org_id AND s.id = c.service_id
		WHERE ($1 = '' OR c.service_id::text = lower($1))
		ORDER BY c.ts DESC, c.id LIMIT $2`, svc, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []changeOut{}
	for rows.Next() {
		var c changeOut
		if err := rows.Scan(&c.ID, &c.ServiceID, &c.ServiceName, &c.Time, &c.Kind, &c.Title, &c.URL, &c.Actor); err != nil {
			return nil, 0, err
		}
		out = append(out, c)
	}
	return map[string]any{"changes": out}, http.StatusOK, rows.Err()
}

// incidentChanges are the changes to the incident's service from two hours before it opened until it
// closed (or now). offset_minutes is how long before the incident the change was: negative if after.
func incidentChanges(ctx context.Context, tx tenancy.TenantTx, serviceID string, opened time.Time, resolved *time.Time) ([]map[string]any, error) {
	until := time.Now()
	if resolved != nil {
		until = *resolved
	}
	rows, err := tx.Query(ctx, `SELECT id::text, ts, kind, title, url, actor FROM change_event
		WHERE service_id = $1::uuid AND ts >= $2 AND ts <= $3 ORDER BY ts DESC LIMIT 20`,
		serviceID, opened.Add(-incident.ChangeWindow), until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, kind, title, link, actor string
		var ts time.Time
		if err := rows.Scan(&id, &ts, &kind, &title, &link, &actor); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"id": id, "time": ts, "kind": kind, "title": title, "url": link, "actor": actor,
			"offset_minutes": int(opened.Sub(ts).Minutes())})
	}
	return out, rows.Err()
}
