package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/openduty/openduty/internal/related"
	"github.com/openduty/openduty/internal/tenancy"
)

// Related incidents: suggestions from deterministic signals, and a person's decision to link two. A link shows
// incidents together; it never merges, silences or delays a page.
func (s *Server) relatedRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/incidents/{id}/related", s.with(tenancy.ActionRead, s.getRelated))
	mux.HandleFunc("PUT /api/v1/incidents/{id}/related/{other}", s.with(tenancy.ActionRespond, s.putRelated))
	mux.HandleFunc("DELETE /api/v1/incidents/{id}/related/{other}", s.with(tenancy.ActionRespond, s.deleteRelated))
}

var relatedUntrusted = []string{"linked[].title", "suggestions[].title", "linked[].reasons[].text", "suggestions[].reasons[].text"}

func relatedErr(err error) error {
	switch {
	case errors.Is(err, related.ErrNotFound):
		return notFound("incident not found")
	case errors.Is(err, related.ErrSame):
		return bad(err.Error())
	}
	return err
}

func (s *Server) getRelated(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	if !uuidRe.MatchString(id) {
		return nil, 0, bad("invalid incident id")
	}
	res, err := related.Find(ctx, tx, id)
	if err != nil {
		return nil, 0, relatedErr(err)
	}
	return map[string]any{"linked": res.Linked, "suggestions": res.Suggestions, "untrusted_fields": relatedUntrusted, "notice": untrustedNotice,
		"note": "Suggestions are hints from timing, dependencies, labels and changes. Nothing is merged or silenced: every incident pages by its own policy."}, http.StatusOK, nil
}

func (s *Server) putRelated(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	id, other := r.PathValue("id"), r.PathValue("other")
	if !uuidRe.MatchString(id) || !uuidRe.MatchString(other) {
		return nil, 0, bad("invalid incident id")
	}
	var in struct {
		State string `json:"state"`
	}
	if err := decodeBody(r, &in); err != nil || (in.State != "linked" && in.State != "dismissed") {
		return nil, 0, bad(`state must be "linked" or "dismissed"`)
	}
	if err := related.Decide(ctx, tx, id, other, in.State, uid); err != nil {
		return nil, 0, relatedErr(err)
	}
	if in.State == "linked" {
		if err := linkEvents(ctx, tx, "incident_linked", id, other, uid); err != nil {
			return nil, 0, err
		}
	}
	return map[string]string{"status": in.State}, http.StatusOK, nil
}

func (s *Server) deleteRelated(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	id, other := r.PathValue("id"), r.PathValue("other")
	if !uuidRe.MatchString(id) || !uuidRe.MatchString(other) {
		return nil, 0, bad("invalid incident id")
	}
	var was string
	_ = tx.QueryRow(ctx, `SELECT state FROM incident_link WHERE a_id = LEAST($1::uuid, $2::uuid) AND b_id = GREATEST($1::uuid, $2::uuid)`, id, other).Scan(&was)
	ok, err := related.Undo(ctx, tx, id, other)
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, notFound("no decision about these two incidents")
	}
	if was == "linked" {
		if err := linkEvents(ctx, tx, "incident_unlinked", id, other, uid); err != nil {
			return nil, 0, err
		}
	}
	return map[string]string{"status": "removed"}, http.StatusOK, nil
}

// linkEvents writes the timeline entry on both incidents.
func linkEvents(ctx context.Context, tx tenancy.TenantTx, kind, a, b, uid string) error {
	for _, pair := range [][2]string{{a, b}, {b, a}} {
		var title string
		if err := tx.QueryRow(ctx, `SELECT title FROM incident WHERE id = $1::uuid`, pair[1]).Scan(&title); err != nil {
			return err
		}
		d, _ := json.Marshal(map[string]string{"incident_id": pair[1], "title": title})
		if _, err := tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, detail_json) VALUES ($1::uuid, $2::uuid, $3, $4, $5::jsonb)`,
			tx.OrgID(), pair[0], kind, "user:"+uid, d); err != nil {
			return err
		}
	}
	return nil
}
