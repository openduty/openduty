package api

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) routeIncident(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	id, err := validID(r, "incident")
	if err != nil {
		return nil, 0, err
	}
	var in struct {
		Kind    string
		Target  string `json:"target_id"`
		Request string `json:"request_id"`
	}
	if decodeBody(r, &in) != nil || !uuidRe.MatchString(in.Request) || !(in.Kind == "next" && in.Target == "" || (in.Kind == "user" || in.Kind == "policy") && uuidRe.MatchString(in.Target)) {
		return nil, 0, bad("provide a request_id UUID and next, user or policy with the corresponding target_id")
	}
	return map[string]string{"status": "queued"}, 202, s.Engine.Route(ctx, tx, id, actorFor(r, uid), strings.ToLower(in.Request), in.Kind, strings.ToLower(in.Target))
}

func (s *Server) bulkIncidents(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	var in struct {
		Action string
		IDs    []string
	}
	if decodeBody(r, &in) != nil || len(in.IDs) == 0 || len(in.IDs) > 100 || (in.Action != "ack" && in.Action != "resolve") {
		return nil, 0, bad("provide ack or resolve and 1 to 100 incident IDs")
	}
	// Acquire locks in deterministic order for overlapping batches.
	for i, id := range in.IDs {
		in.IDs[i] = strings.ToLower(id)
	}
	slices.Sort(in.IDs)
	results := map[string]string{}
	actor := actorFor(r, uid)
	for _, id := range slices.Compact(in.IDs) {
		if !uuidRe.MatchString(id) {
			results[id] = "invalid"
			continue
		}
		status, err := s.Engine.BulkItem(ctx, tx, id, uid, actor, in.Action)
		if err != nil {
			return nil, 0, err
		}
		results[id] = status
		if status == "resolved" || status == "acknowledged" {
			if err = tx.Audit(ctx, actor, "incident.bulk."+in.Action, id, nil); err != nil {
				return nil, 0, err
			}
		}
	}
	return map[string]any{"results": results}, 200, nil
}
