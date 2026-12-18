package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/openduty/openduty/internal/agentsrv"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/hosted"
	"github.com/openduty/openduty/internal/publicnet"
	"github.com/openduty/openduty/internal/tenancy"
)

// Hosted locations. An operator runs agents that serve every customer; a customer turns a location on
// for their organization, and the operator's agent then serves them through an ordinary agent of their own
// (see migration 0036). The operator side of this file is how that agent learns who to serve.

// catalog is the locations on offer now.
func (s *Server) catalog() hosted.Catalog {
	if s.HostedSource != nil {
		return s.HostedSource.Catalog()
	}
	return s.Hosted
}

func (s *Server) limits() hosted.Limits { return s.HostedLimits.With() }

func (s *Server) hostedRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/hosted/locations", s.with(tenancy.ActionRead, s.listHostedLocations))
	mux.HandleFunc("PUT /api/v1/hosted/locations/{slug}", s.with(tenancy.ActionManage, s.setHostedLocation))
	mux.HandleFunc("GET /api/v1/hosted/domains", s.with(tenancy.ActionRead, s.listHostedDomains))
	mux.HandleFunc("POST /api/v1/hosted/domains", s.with(tenancy.ActionManage, s.addHostedDomain))
	mux.HandleFunc("POST /api/v1/hosted/domains/{domain}/verify", s.with(tenancy.ActionManage, s.verifyHostedDomain))
	mux.HandleFunc("DELETE /api/v1/hosted/domains/{domain}", s.with(tenancy.ActionManage, s.deleteHostedDomain))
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
	for _, l := range s.catalog() {
		e := map[string]any{"slug": l.Slug, "name": l.Name, "enabled": on[l.Slug], "connected": false, "last_seen": nil}
		if t := seen[l.Slug]; on[l.Slug] && t != nil {
			e["last_seen"] = t
			e["connected"] = time.Since(*t) < 2*time.Minute
		}
		out = append(out, e)
	}
	return map[string]any{"locations": out, "max_enabled": s.limits().Locations}, http.StatusOK, nil
}

func (s *Server) setHostedLocation(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	slug := r.PathValue("slug")
	if _, ok := s.catalog().Get(slug); !ok {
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
		if n >= s.limits().Locations {
			return nil, 0, conflict(fmt.Sprintf("an organization can use at most %d hosted locations", s.limits().Locations))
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
	loc, ok := s.catalog().ByToken(bearer(r))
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
func hostedCheckProblem(kind, target string, cfg map[string]any, interval int, sel map[string]string, enabled map[string]bool, verified map[string]bool, needVerified bool) string {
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
	case "langfuse", "helicone", "llm", "host", "libp2p", "docker", "udp", "mqtt":
		return kind + " checks cannot run from hosted locations"
	}
	if r, ok := cfg["resolvers"].([]any); ok && len(r) > 0 {
		return "custom DNS resolvers cannot be used from hosted locations"
	}
	if interval < minHostedIntervalSec {
		return "checks that run from hosted locations must run at most every 60 seconds"
	}
	if kind == "cosmos_validator" || kind == "celestia_validator" { // Only operator-selected RPCs receive this public consensus address.
		return ""
	}
	host, err := targetHost(kind, target)
	if err != nil {
		return err.Error()
	}
	if why := publicnet.LiteralProblem(host); why != "" {
		return "hosted locations only check public addresses: " + why + ". Use your own agent for private targets"
	}
	if needVerified && !coveredBy(host, verified) {
		if net.ParseIP(host) != nil {
			return "hosted locations check domain names you have verified, not IP addresses: verify the domain under Agents, or use your own agent"
		}
		return "verify that you control " + host + " first: add it under Agents → Domains and publish the TXT record"
	}
	return ""
}

// targetHost extracts the host a check connects to from its target.
func targetHost(kind, target string) (string, error) {
	switch kind {
	case "status_feed", "http", "journey", "celestia_node":
		u, err := url.Parse(target)
		if err != nil {
			return "", errors.New("bad URL")
		}
		return u.Hostname(), nil
	case "tcp", "tls", "smtp", "grpc", "postgres", "redis":
		h, _, err := net.SplitHostPort(target)
		if err != nil {
			return "", errors.New("target must be host:port")
		}
		return h, nil
	}
	return target, nil
}

func normHost(h string) string {
	return strings.ToLower(strings.TrimSuffix(strings.Trim(h, "[]"), "."))
}

// coveredBy reports whether host is one of the verified domains or a name under one.
func coveredBy(host string, verified map[string]bool) bool {
	h := normHost(host)
	for {
		if verified[h] {
			return true
		}
		i := strings.IndexByte(h, '.')
		if i < 0 {
			return false
		}
		h = h[i+1:]
	}
}

// ---- domain ownership ----

const (
	verifyPrefix = "_openduty-verify."
)

var domainLabelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// cleanDomain normalises and validates a domain a customer wants to verify.
func cleanDomain(in string) (string, error) {
	d := normHost(strings.TrimSpace(in))
	labels := strings.Split(d, ".")
	if len(d) > 253 || len(labels) < 2 {
		return "", errors.New("give a domain name such as example.com")
	}
	for _, l := range labels {
		if !domainLabelRE.MatchString(l) {
			return "", errors.New("that is not a valid domain name")
		}
	}
	if last := labels[len(labels)-1]; strings.Trim(last, "0123456789") == "" {
		return "", errors.New("give a domain name, not an IP address")
	}
	if why := publicnet.LiteralProblem(d); why != "" {
		return "", errors.New("hosted locations only check public domains: " + why)
	}
	return d, nil
}

func domainRecord(domain, token string) map[string]any {
	return map[string]any{"record_type": "TXT", "record_name": verifyPrefix + domain, "record_value": "openduty-verify=" + token}
}

func (s *Server) listHostedDomains(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT domain, token, verified_at FROM hosted_domain ORDER BY domain`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var d, tok string
		var at *time.Time
		if err := rows.Scan(&d, &tok, &at); err != nil {
			return nil, 0, err
		}
		e := domainRecord(d, tok)
		e["domain"], e["verified"], e["verified_at"] = d, at != nil, at
		out = append(out, e)
	}
	return map[string]any{"domains": out, "required": s.HostedVerify, "max": s.limits().Domains}, http.StatusOK, rows.Err()
}

func (s *Server) addHostedDomain(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		Domain string `json:"domain"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad(`send {"domain": "example.com"}`)
	}
	d, err := cleanDomain(in.Domain)
	if err != nil {
		return nil, 0, bad(err.Error())
	}
	var tok string
	var at *time.Time
	switch err := tx.QueryRow(ctx, `SELECT token, verified_at FROM hosted_domain WHERE domain = $1`, d).Scan(&tok, &at); {
	case err == nil: // already added: the same answer again
		e := domainRecord(d, tok)
		e["domain"], e["verified"] = d, at != nil
		return e, http.StatusOK, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, 0, err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM hosted_domain`).Scan(&n); err != nil {
		return nil, 0, err
	}
	if n >= s.limits().Domains {
		return nil, 0, conflict(fmt.Sprintf("an organization can have at most %d domains", s.limits().Domains))
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	tok = hex.EncodeToString(b)
	if _, err := tx.Exec(ctx, `INSERT INTO hosted_domain (org_id, domain, token) VALUES ($1::uuid, $2, $3)`, tx.OrgID(), d, tok); err != nil {
		return nil, 0, err
	}
	e := domainRecord(d, tok)
	e["domain"], e["verified"] = d, false
	return e, http.StatusCreated, nil
}

func (s *Server) lookupTXT(ctx context.Context, name string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if s.LookupTXT != nil {
		return s.LookupTXT(ctx, name)
	}
	return net.DefaultResolver.LookupTXT(ctx, name)
}

func (s *Server) verifyHostedDomain(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	d, err := cleanDomain(r.PathValue("domain"))
	if err != nil {
		return nil, 0, bad(err.Error())
	}
	var tok string
	if err := tx.QueryRow(ctx, `SELECT token FROM hosted_domain WHERE domain = $1`, d).Scan(&tok); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, 0, notFound("add the domain first")
		}
		return nil, 0, err
	}
	want := "openduty-verify=" + tok
	txt, lerr := s.lookupTXT(ctx, verifyPrefix+d)
	found := false
	for _, v := range txt {
		if strings.TrimSpace(v) == want {
			found = true
		}
	}
	if !found {
		msg := "the TXT record was not found yet; DNS changes can take a while to reach us"
		if lerr == nil && len(txt) > 0 {
			msg = "the TXT record exists but does not contain the expected value"
		}
		return map[string]any{"domain": d, "verified": false, "message": msg}, http.StatusOK, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE hosted_domain SET verified_at = COALESCE(verified_at, now()) WHERE domain = $1`, d); err != nil {
		return nil, 0, err
	}
	return map[string]any{"domain": d, "verified": true}, http.StatusOK, nil
}

func (s *Server) deleteHostedDomain(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	d, err := cleanDomain(r.PathValue("domain"))
	if err != nil {
		return nil, 0, bad(err.Error())
	}
	rows, err := tx.Query(ctx, `SELECT kind, target FROM check_def WHERE agent_selector_json ? 'hosted' OR agent_selector_json ? 'hosted_location'`)
	if err != nil {
		return nil, 0, err
	}
	using := 0
	for rows.Next() {
		var kind, target string
		if err := rows.Scan(&kind, &target); err != nil {
			rows.Close()
			return nil, 0, err
		}
		if h, err := targetHost(kind, target); err == nil && coveredBy(h, map[string]bool{d: true}) {
			using++
		}
	}
	rows.Close()
	if using > 0 {
		return nil, 0, conflict(fmt.Sprintf("%d hosted check(s) target this domain; delete or move them first", using))
	}
	tag, err := tx.Exec(ctx, `DELETE FROM hosted_domain WHERE domain = $1`, d)
	if err != nil {
		return nil, 0, err
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("no such domain")
	}
	return map[string]any{"deleted": true}, http.StatusOK, nil
}
