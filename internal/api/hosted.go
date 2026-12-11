package api

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/openduty/openduty/internal/agentsrv"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/hosted"
	"github.com/openduty/openduty/internal/publicnet"
	"github.com/openduty/openduty/internal/tenancy"
)

// Hosted locations. An operator runs agents that serve every customer; a customer turns a location on
// for their organization, and the operator's agent then serves them through an ordinary agent of their own
// (see migration 0036). The operator side of this file is how that agent learns who to serve.

const maxHostedPerOrg = 5

func (s *Server) hostedRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/hosted/locations", s.with(tenancy.ActionRead, s.listHostedLocations))
	mux.HandleFunc("PUT /api/v1/hosted/locations/{slug}", s.with(tenancy.ActionManage, s.setHostedLocation))
	mux.HandleFunc("GET /hosted/v1/tenants", s.handleHostedTenants)
	mux.HandleFunc("POST /hosted/v1/tenants/{org}/enrolment", s.handleHostedEnrolment)
}

// ---- customer side ----

func (s *Server) listHostedLocations(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	on := map[string]bool{}
	rows, err := tx.Query(ctx, `SELECT location FROM hosted_enable`)
	if err != nil {
		return nil, 0, err
	}
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			rows.Close()
			return nil, 0, err
		}
		on[l] = true
	}
	rows.Close()
	seen := map[string]*time.Time{}
	rows, err = tx.Query(ctx, `SELECT labels->>'hosted_location', max(last_seen_at) FROM agent
	                             WHERE state = 'active' AND labels ? 'hosted_location' GROUP BY 1`)
	if err != nil {
		return nil, 0, err
	}
	for rows.Next() {
		var l string
		var t *time.Time
		if err := rows.Scan(&l, &t); err != nil {
			rows.Close()
			return nil, 0, err
		}
		seen[l] = t
	}
	rows.Close()
	out := []map[string]any{}
	for _, l := range s.Hosted {
		e := map[string]any{"slug": l.Slug, "name": l.Name, "enabled": on[l.Slug], "connected": false, "last_seen": nil}
		if t := seen[l.Slug]; on[l.Slug] && t != nil {
			e["last_seen"] = t
			e["connected"] = time.Since(*t) < 2*time.Minute
		}
		out = append(out, e)
	}
	return map[string]any{"locations": out, "max_enabled": maxHostedPerOrg}, http.StatusOK, nil
}

func (s *Server) setHostedLocation(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	slug := r.PathValue("slug")
	if _, ok := s.Hosted.Get(slug); !ok {
		return nil, 0, notFound("no such location")
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeBody(r, &in); err != nil || in.Enabled == nil {
		return nil, 0, bad(`send {"enabled": true} or {"enabled": false}`)
	}
	if *in.Enabled {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM hosted_enable WHERE location <> $1`, slug).Scan(&n); err != nil {
			return nil, 0, err
		}
		if n >= maxHostedPerOrg {
			return nil, 0, conflict("an organization can use at most 5 hosted locations")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO hosted_enable (org_id, location) VALUES ($1::uuid, $2) ON CONFLICT DO NOTHING`, tx.OrgID(), slug); err != nil {
			return nil, 0, err
		}
		return map[string]any{"slug": slug, "enabled": true}, http.StatusOK, nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM hosted_enable WHERE location = $1`, slug); err != nil {
		return nil, 0, err
	}
	// The operator's agent for this organization stops at once; its checks have nowhere to run until
	// the location is enabled again or they are pointed elsewhere.
	if _, err := tx.Exec(ctx, `UPDATE agent SET state = 'revoked' WHERE state = 'active' AND labels->>'hosted_location' = $1`, slug); err != nil {
		return nil, 0, err
	}
	var using int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM check_def WHERE agent_selector_json->>'hosted_location' = $1`, slug).Scan(&using); err != nil {
		return nil, 0, err
	}
	return map[string]any{"slug": slug, "enabled": false, "checks_using": using}, http.StatusOK, checks.Reconcile(ctx, tx)
}

// ---- operator side: the location's agents, authenticated by that location's own token ----

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (s *Server) hostedLocation(w http.ResponseWriter, r *http.Request) (hosted.Location, bool) {
	loc, ok := s.Hosted.ByToken(bearer(r))
	if !ok {
		httpErr(w, http.StatusUnauthorized, "invalid token")
	}
	return loc, ok
}

func (s *Server) handleHostedTenants(w http.ResponseWriter, r *http.Request) {
	loc, ok := s.hostedLocation(w, r)
	if !ok {
		return
	}
	orgs, err := s.Store.HostedTenants(r.Context(), loc.Slug)
	if err != nil {
		s.log().Error("hosted tenants", "err", err)
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"location": loc.Slug, "tenants": orgs})
}

func (s *Server) handleHostedEnrolment(w http.ResponseWriter, r *http.Request) {
	loc, ok := s.hostedLocation(w, r)
	if !ok {
		return
	}
	org := r.PathValue("org")
	if !uuidRE.MatchString(org) {
		httpErr(w, http.StatusBadRequest, "bad organization id")
		return
	}
	tok := agentsrv.NewEnrolmentToken()
	issued, err := s.Store.HostedIssueEnrolment(r.Context(), loc.Slug, org, agentsrv.HashEnrolmentToken(tok))
	if err != nil {
		s.log().Error("hosted enrolment", "err", err)
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !issued {
		httpErr(w, http.StatusNotFound, hosted.ErrNotEnabled.Error())
		return
	}
	// The earlier agent was revoked: drop its assignments now.
	if err := s.Store.InTenant(r.Context(), org, "", func(tx tenancy.TenantTx) error { return checks.Reconcile(r.Context(), tx) }); err != nil {
		s.log().Error("hosted reconcile", "err", err)
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"enrolment_token": tok, "name": "hosted-" + loc.Slug})
}

// ---- checks that run from hosted locations ----

const (
	maxHostedChecks      = 25 // checks per organization that run from hosted locations
	minHostedIntervalSec = 60 // shared agents probe other people's sites: not more often than this
)

func selectsHosted(sel map[string]string) bool {
	_, a := sel["hosted"]
	_, b := sel["hosted_location"]
	return a || b
}

// hostedCheckProblem says why a check may not run from hosted locations, or "" when it may. enabled is the
// set of locations this organization turned on. The agent enforces the address rules at connection time;
// this is the early, readable version of them, plus the limits that belong to a shared service.
func hostedCheckProblem(kind, target string, cfg map[string]any, interval int, sel map[string]string, enabled map[string]bool) string {
	for k, v := range sel {
		switch k {
		case "hosted":
			if v != "true" {
				return `agent_selector "hosted" must be "true"`
			}
		case "hosted_location":
			if !enabled[v] {
				return "turn the hosted location " + v + " on for this organization first"
			}
		default:
			return "a check that runs from hosted locations cannot also select agents by other labels"
		}
	}
	if sel["hosted"] == "true" && len(enabled) == 0 {
		return "turn on at least one hosted location first"
	}
	switch kind {
	case "host", "libp2p":
		return kind + " checks cannot run from hosted locations"
	}
	if r, ok := cfg["resolvers"].([]any); ok && len(r) > 0 {
		return "custom DNS resolvers cannot be used from hosted locations"
	}
	if interval < minHostedIntervalSec {
		return "checks that run from hosted locations must run at most every 60 seconds"
	}
	host := target
	switch kind {
	case "http":
		u, err := url.Parse(target)
		if err != nil {
			return "bad URL"
		}
		host = u.Hostname()
	case "tcp", "tls", "smtp", "grpc", "postgres", "redis":
		h, _, err := net.SplitHostPort(target)
		if err != nil {
			return "target must be host:port"
		}
		host = h
	}
	if why := publicnet.LiteralProblem(host); why != "" {
		return "hosted locations only check public addresses: " + why + ". Use your own agent for private targets"
	}
	return ""
}
