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

func (s *Server) changeRoutes(mux *routeMux) {
	mux.HandleFunc("POST /api/v1/changes", s.handleChange)
	mux.HandleFunc("GET /api/v1/changes", s.with(tenancy.ActionRead, s.listChanges))
	// By hand, from the web app: a signed-in member with the manage role records or removes a change.
	mux.HandleFunc("POST /api/v1/changes/manual", s.with(tenancy.ActionManage, s.addChange))
	mux.HandleFunc("DELETE /api/v1/changes/{id}", s.with(tenancy.ActionManage, s.deleteChange))
	mux.HandleFunc("GET /api/v1/org/retention", s.with(tenancy.ActionRead, s.getRetention))
	mux.HandleFunc("PATCH /api/v1/org/retention", s.with(tenancy.ActionManage, s.setRetention))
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

// cleanedChange is a change event whose fields passed validation.
type cleanedChange struct {
	title, kind, link, actor, ext string
	at                            time.Time
}

// cleanChange validates a posted change. It returns what is wrong, in words for the sender, or "".
func (s *Server) cleanChange(in changeIn) (cleanedChange, string) {
	var c cleanedChange
	title, okT := cleanLine(in.Title)
	switch {
	case !okT || title == "":
		return c, "title is required and must be one line"
	case utf8.RuneCountInString(title) > 200:
		return c, "title is at most 200 characters"
	}
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if kind == "" {
		kind = "deploy"
	}
	if !changeKinds[kind] {
		return c, "kind must be one of deploy, config, flag, other"
	}
	link := strings.TrimSpace(in.URL)
	if link != "" {
		u, err := url.Parse(link)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || len(link) > 500 {
			return c, "url must be an http(s) link of at most 500 characters"
		}
	}
	actor, okA := cleanLine(in.Actor)
	if !okA || utf8.RuneCountInString(actor) > 100 {
		return c, "actor is at most 100 characters on one line"
	}
	ext, okE := cleanLine(in.ExternalID)
	if !okE || utf8.RuneCountInString(ext) > 100 {
		return c, "external_id is at most 100 characters on one line"
	}
	now := s.now()
	at := now
	if t := strings.TrimSpace(in.Time); t != "" {
		var err error
		at, err = time.Parse(time.RFC3339, t)
		if err != nil {
			return c, "time must be RFC 3339, such as 2026-05-01T12:00:00Z"
		}
		if at.After(now.Add(maxChangeFuture)) || at.Before(now.Add(-maxChangeAge)) {
			return c, "time must be within the last 30 days and not in the future"
		}
	}
	return cleanedChange{title: title, kind: kind, link: link, actor: actor, ext: ext, at: at}, ""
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
	c, problem := s.cleanChange(in)
	if problem != "" {
		httpErr(w, http.StatusBadRequest, problem)
		return
	}
	title, kind, link, actor, ext, at := c.title, c.kind, c.link, c.actor, c.ext, c.at
	var id string
	dup, archived := false, false
	err = s.Store.InTenant(r.Context(), org, "", func(tx tenancy.TenantTx) error {
		if err := tx.QueryRow(r.Context(), `SELECT archived_at IS NOT NULL FROM service WHERE id = $1::uuid`, svc).Scan(&archived); err != nil || archived {
			return err
		}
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
	if archived {
		httpErr(w, http.StatusConflict, archivedAlertMsg)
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

// addChange records a change by hand. The service must exist in this organization and not be archived (an
// archived service takes no new records of any kind). The actor is the member who added it unless they name another.
func (s *Server) addChange(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in struct {
		changeIn
		ServiceID string `json:"service_id"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("invalid body")
	}
	if !uuidRE.MatchString(strings.ToLower(in.ServiceID)) {
		return nil, 0, bad("service_id is required")
	}
	c, why := s.cleanChange(in.changeIn)
	if why != "" {
		return nil, 0, bad(why)
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM service WHERE id = $1::uuid)`, in.ServiceID).Scan(&exists); err != nil || !exists {
		return nil, 0, notFound("service not found")
	}
	if err := requireActiveService(ctx, tx, in.ServiceID); err != nil {
		return nil, 0, err
	}
	if c.actor == "" {
		var name string
		if err := tx.QueryRow(ctx, `SELECT coalesce(nullif(name,''), email) FROM app_user WHERE id = $1::uuid`, userID).Scan(&name); err == nil {
			c.actor = truncRunes(name, 100)
		}
	}
	var extArg any
	if c.ext != "" {
		extArg = c.ext
	}
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO change_event (org_id, service_id, ts, kind, title, url, actor, external_id, created_by)
		VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6,$7,$8,$9::uuid)
		ON CONFLICT (org_id, service_id, external_id) WHERE external_id IS NOT NULL DO NOTHING RETURNING id::text`,
		tx.OrgID(), in.ServiceID, c.at, c.kind, c.title, c.link, c.actor, extArg, userID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, conflict("a change with that external_id is already recorded for this service")
	}
	if err != nil {
		return nil, 0, err
	}
	return map[string]any{"id": id}, http.StatusCreated, tx.Audit(ctx, "user:"+userID, "change.add", id, map[string]any{"title": c.title, "service_id": in.ServiceID, "kind": c.kind})
}

func truncRunes(v string, n int) string {
	if utf8.RuneCountInString(v) <= n {
		return v
	}
	return string([]rune(v)[:n])
}

// deleteChange removes a wrong change event. It is audit-logged with what it was.
func (s *Server) deleteChange(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	id := strings.ToLower(r.PathValue("id"))
	if !uuidRE.MatchString(id) {
		return nil, 0, notFound("change not found")
	}
	var title, svc, kind string
	if err := tx.QueryRow(ctx, `DELETE FROM change_event WHERE id = $1::uuid RETURNING title, service_id::text, kind`, id).Scan(&title, &svc, &kind); err != nil {
		return nil, 0, notFound("change not found")
	}
	return map[string]any{"deleted": true}, http.StatusOK, tx.Audit(ctx, "user:"+userID, "change.delete", id, map[string]any{"title": title, "service_id": svc, "kind": kind})
}

func (s *Server) getRetention(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	var change, evidence, delivery int
	if err := tx.QueryRow(ctx, `SELECT change_retention_days, evidence_retention_days, delivery_retention_days FROM org WHERE id = $1::uuid`, tx.OrgID()).Scan(&change, &evidence, &delivery); err != nil {
		return nil, 0, err
	}
	return map[string]any{"change_retention_days": change, "evidence_retention_days": evidence, "delivery_retention_days": delivery}, http.StatusOK, nil
}

func (s *Server) setRetention(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in struct {
		ChangeDays   *int `json:"change_retention_days"`
		DeliveryDays *int `json:"delivery_retention_days"`
		EvidenceDays *int `json:"evidence_retention_days"`
	}
	if err := decodeBody(r, &in); err != nil || (in.ChangeDays == nil && in.EvidenceDays == nil && in.DeliveryDays == nil) {
		return nil, 0, bad("give change_retention_days, evidence_retention_days or delivery_retention_days")
	}
	for _, v := range []*int{in.ChangeDays, in.EvidenceDays, in.DeliveryDays} {
		if v != nil && (*v < 1 || *v > 3650) {
			return nil, 0, bad("retention must be from 1 to 3650 days")
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE org SET change_retention_days = coalesce($2, change_retention_days),
	      evidence_retention_days = coalesce($3, evidence_retention_days),
	      delivery_retention_days = coalesce($4, delivery_retention_days) WHERE id = $1::uuid`, tx.OrgID(), in.ChangeDays, in.EvidenceDays, in.DeliveryDays); err != nil {
		return nil, 0, err
	}
	out, _, err := s.getRetention(ctx, tx, userID, r)
	if err != nil {
		return nil, 0, err
	}
	return out, http.StatusOK, tx.Audit(ctx, "user:"+userID, "retention.change", tx.OrgID(), map[string]any{"change_retention_days": in.ChangeDays, "evidence_retention_days": in.EvidenceDays, "delivery_retention_days": in.DeliveryDays})
}
