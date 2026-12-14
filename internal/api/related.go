package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/related"
	"github.com/openduty/openduty/internal/tenancy"
)

// Related incidents: suggestions from deterministic signals, and a person's decision to link two. A link shows
// incidents together; it never merges, silences or delays a page. Only a person can merge one incident under another,
// which holds the child's further escalation while the primary is open (see internal/incident/merge.go).
func (s *Server) relatedRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/incidents/{id}/related", s.with(tenancy.ActionRead, s.getRelated))
	mux.HandleFunc("PUT /api/v1/incidents/{id}/related/{other}", s.with(tenancy.ActionRespond, s.putRelated))
	mux.HandleFunc("DELETE /api/v1/incidents/{id}/related/{other}", s.with(tenancy.ActionRespond, s.deleteRelated))
	mux.HandleFunc("GET /api/v1/related/report", s.with(tenancy.ActionRead, s.relatedReport))
	mux.HandleFunc("PUT /api/v1/incidents/{id}/merge", s.with(tenancy.ActionRespond, s.putMerge))
	mux.HandleFunc("DELETE /api/v1/incidents/{id}/merge", s.with(tenancy.ActionRespond, s.deleteMerge))
}

var relatedUntrusted = []string{"linked[].title", "suggestions[].title", "linked[].reasons[].text", "suggestions[].reasons[].text", "merged_into.title", "merged[].title"}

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
	return map[string]any{"linked": res.Linked, "suggestions": res.Suggestions, "merged_into": res.MergedInto, "merged": res.Merged, "untrusted_fields": relatedUntrusted, "notice": untrustedNotice,
		"note": "Suggestions are hints from timing, dependencies, labels and changes. Nothing is merged or silenced by them: every incident pages by its own policy unless a person merged it under another (merged_into)."}, http.StatusOK, nil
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
	if in.State == "dismissed" {
		if err := s.unmergePair(ctx, tx, id, other, r, uid); err != nil {
			return nil, 0, err
		}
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
	if err := s.unmergePair(ctx, tx, id, other, r, uid); err != nil {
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

// putMerge makes this incident covered by another that is open: its further escalation steps wait while that one is
// open. Only a person decides; automation tokens cannot.
func (s *Server) putMerge(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	var in struct {
		Into string `json:"into"`
	}
	if err := decodeBody(r, &in); err != nil || !uuidRe.MatchString(id) || !uuidRe.MatchString(in.Into) {
		return nil, 0, bad(`give the incident to merge into as {"into": "<incident id>"}`)
	}
	if err := s.Engine.Merge(ctx, tx, id, in.Into, uid, actorFor(r, uid)); err != nil {
		if errors.Is(err, incident.ErrMerge) {
			return nil, 0, conflict(strings.TrimPrefix(err.Error(), incident.ErrMerge.Error()+": "))
		}
		return nil, 0, err
	}
	// Merged incidents are also linked, so they show together on both pages.
	if err := related.Decide(ctx, tx, id, in.Into, "linked", uid); err != nil {
		return nil, 0, relatedErr(err)
	}
	return map[string]string{"status": "merged", "into": in.Into}, http.StatusOK, nil
}

// deleteMerge undoes a merge; the incident's escalation steps run again right away.
func (s *Server) deleteMerge(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	if !uuidRe.MatchString(id) {
		return nil, 0, bad("invalid incident id")
	}
	ok, err := s.Engine.Unmerge(ctx, tx, id, actorFor(r, uid))
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, notFound("this incident is not merged into another")
	}
	return map[string]string{"status": "unmerged"}, http.StatusOK, nil
}

// unmergePair undoes a merge between two incidents, whichever way round: saying they are not related, or removing
// the link, must not leave one of them waiting.
func (s *Server) unmergePair(ctx context.Context, tx tenancy.TenantTx, a, b string, r *http.Request, uid string) error {
	for _, child := range []string{a, b} {
		other := b
		if child == b {
			other = a
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM incident_merge WHERE child_id = $1::uuid AND primary_id = $2::uuid`, child, other).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			if _, err := s.Engine.Unmerge(ctx, tx, child, actorFor(r, uid)); err != nil {
				return err
			}
		}
	}
	return nil
}

// relatedReport says how the suggestions did, from what people decided about them. ?days= (default 90, up to 365).
func (s *Server) relatedReport(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	days := 90
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 365 {
			return nil, 0, bad("days must be between 1 and 365")
		}
		days = n
	}
	rep, err := related.Evaluate(ctx, tx, time.Now().Add(-time.Duration(days)*24*time.Hour))
	if err != nil {
		return nil, 0, err
	}
	return rep, http.StatusOK, nil
}
