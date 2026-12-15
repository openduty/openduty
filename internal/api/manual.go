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
		Kind     string
		Priority *string `json:"priority"`
		Target   *string `json:"target_id"`
		Request  string  `json:"request_id"`
	}
	if decodeBody(r, &in) != nil || !uuidRe.MatchString(in.Request) {
		return nil, 0, bad("provide a request_id UUID")
	}
	if in.Priority != nil && in.Kind != "priority" {
		return nil, 0, bad("unexpected priority")
	}
	var target string
	if in.Target != nil {
		target = strings.ToLower(*in.Target)
	}
	status, code := "queued", 202
	switch in.Kind {
	case "next":
		if target != "" {
			return nil, 0, bad("next takes no target")
		}
	case "priority":
		if target != "" || in.Priority == nil || !slices.Contains([]string{"P1", "P2", "P3", "P4", "P5", ""}, *in.Priority) {
			return nil, 0, bad("expected P1 to P5 or empty priority")
		}
		target = *in.Priority
		status, code = "saved", 200
	case "commander":
		if in.Target == nil || (target != "" && !uuidRe.MatchString(target)) {
			return nil, 0, bad("invalid commander")
		}
		status, code = "saved", 200
	case "user", "policy", "responder":
		if !uuidRe.MatchString(target) {
			return nil, 0, bad("provide a target_id UUID")
		}
	default:
		return nil, 0, bad("invalid incident action")
	}
	return map[string]string{"status": status}, code, s.Engine.Route(ctx, tx, id, actorFor(r, uid), strings.ToLower(in.Request), in.Kind, target)
}

func (s *Server) bulkIncidents(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	var in struct {
		Action  string
		IDs     []string
		Request string `json:"request_id"`
	}
	if decodeBody(r, &in) != nil || len(in.IDs) == 0 || len(in.IDs) > 100 || (in.Action != "ack" && in.Action != "resolve") {
		return nil, 0, bad("provide ack or resolve and 1 to 100 incident IDs")
	}
	if in.Request != "" && !uuidRe.MatchString(in.Request) {
		return nil, 0, bad("invalid request_id")
	}
	in.Request = strings.ToLower(in.Request)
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
		status, err := s.Engine.BulkItem(ctx, tx, id, uid, actor, in.Action, in.Request)
		if err != nil {
			return nil, 0, err
		}
		results[id] = status
	}
	return map[string]any{"results": results}, 200, nil
}
