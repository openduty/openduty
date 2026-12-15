package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) customKindRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/custom-kinds", s.with(tenancy.ActionRead, s.listCustomKinds))
	mux.HandleFunc("PUT /api/v1/custom-kinds/settings", s.with(tenancy.ActionManage, s.setCustomKinds))
}

// listCustomKinds is what the check form is drawn from: the kinds the organization's agents declared, each with its
// option schema, and whether the organization allows custom kinds at all.
func (s *Server) listCustomKinds(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	var on bool
	if err := tx.QueryRow(ctx, `SELECT custom_kinds_enabled FROM org WHERE id = $1::uuid`, tx.OrgID()).Scan(&on); err != nil {
		return nil, 0, err
	}
	kinds, err := checks.ListKinds(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	return map[string]any{"enabled": on, "kinds": kinds}, http.StatusOK, nil
}

// setCustomKinds turns custom kinds on or off for the organization. Off: declarations are ignored, no custom check
// is handed to an agent, and new ones are refused. Existing checks are kept and run again when it is turned back on.
func (s *Server) setCustomKinds(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeBody(r, &in); err != nil || in.Enabled == nil {
		return nil, 0, bad(`send {"enabled": true} or {"enabled": false}`)
	}
	if _, err := tx.Exec(ctx, `UPDATE org SET custom_kinds_enabled = $2 WHERE id = $1::uuid`, tx.OrgID(), *in.Enabled); err != nil {
		return nil, 0, err
	}
	if err := checks.Reconcile(ctx, tx); err != nil {
		return nil, 0, err
	}
	return map[string]any{"enabled": *in.Enabled}, http.StatusOK, nil
}

// validateCustomCheck checks a custom check against what the agents that could run it declared: some agent matching
// the selector must offer the kind, the options must satisfy every such declaration, and credentials may only use the
// secret names declared.
func (s *Server) validateCustomCheck(ctx context.Context, tx tenancy.TenantTx, kind, target string, cfg map[string]any, sec *checks.Secrets, selector map[string]string) error {
	if target == "" || len(target) > 512 || strings.ContainsAny(target, "\r\n\x00") {
		return bad("target is required, at most 512 characters, on one line")
	}
	if selectsHosted(selector) {
		return bad("custom kinds run only on your own agents, not from hosted locations")
	}
	decls, err := checks.DeclarationsFor(ctx, tx, kind, selector)
	if err != nil {
		return err
	}
	if len(decls) == 0 {
		return bad(fmt.Sprintf("no active agent that matches these labels offers %s, or custom kinds are turned off for this organization", kind))
	}
	for _, d := range decls {
		if err := d.ValidateAgainst(cfg); err != nil {
			return bad(err.Error())
		}
	}
	if sec == nil || sec.Empty() {
		return nil
	}
	if sec.BasicAuth != nil || sec.BearerToken != "" || len(sec.Headers) > 0 {
		return bad("a custom check keeps its credentials in secrets.vars, under names its kind declares")
	}
	if s.Secrets == nil {
		return bad("credentials are not enabled on this server: set OPENDUTY_SECRETS_KEY (or OPENDUTY_SIGNING_SECRET)")
	}
	if err := sec.Validate(); err != nil {
		return bad(err.Error())
	}
	for name := range sec.Vars {
		for _, d := range decls {
			declared := false
			for _, n := range d.Secrets {
				declared = declared || n == name
			}
			if !declared {
				return bad(fmt.Sprintf("secrets.vars.%s is not a secret %s declares", name, kind))
			}
		}
	}
	return nil
}
