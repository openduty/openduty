package api

import (
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/openduty/openduty/internal/github"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) handleGitHub(w http.ResponseWriter, r *http.Request) {
	if s.GitHub == nil {
		httpErr(w, http.StatusNotFound, "github integration is not configured")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 5<<20))
	if err != nil {
		httpErr(w, http.StatusRequestEntityTooLarge, "payload too large")
		return
	}
	if !github.VerifySignature(s.GitHub.Secret, body, r.Header.Get("X-Hub-Signature-256")) {
		httpErr(w, http.StatusUnauthorized, "invalid signature")
		return
	}
	res, err := s.GitHub.Handle(r.Context(), r.Header.Get("X-GitHub-Event"), body)
	if err != nil {
		s.log().Error("github webhook", "err", err)
		httpErr(w, http.StatusInternalServerError, "internal error") // GitHub redelivers
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"result": res.Action})
}

func (s *Server) githubRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/github/routes", s.with(tenancy.ActionRead, s.listGitHubRoutes))
	mux.HandleFunc("POST /api/v1/github/routes", s.with(tenancy.ActionManage, s.createGitHubRoute))
}

func (s *Server) listGitHubRoutes(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, installation_id, repo_pattern, service_id::text FROM github_route ORDER BY repo_pattern`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, pat, svc string
		var inst int64
		if err := rows.Scan(&id, &inst, &pat, &svc); err != nil {
			return nil, 0, err
		}
		out = append(out, map[string]any{"id": id, "installation_id": inst, "repo_pattern": pat, "service_id": svc})
	}
	return map[string]any{"routes": out}, http.StatusOK, rows.Err()
}

func (s *Server) createGitHubRoute(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		InstallationID int64  `json:"installation_id"`
		RepoPattern    string `json:"repo_pattern"`
		ServiceID      string `json:"service_id"`
	}
	if err := decodeBody(r, &in); err != nil || in.InstallationID <= 0 || in.RepoPattern == "" || in.ServiceID == "" {
		return nil, 0, bad("installation_id, repo_pattern ('owner/repo', 'owner/*' or '*') and service_id are required")
	}
	// An installation belongs to one org: refuse to share another org's.
	owner, err := s.Store.GitHubInstallationOrg(ctx, in.InstallationID)
	if err != nil {
		return nil, 0, err
	}
	if owner != "" && owner != tx.OrgID() {
		return nil, 0, apiError{http.StatusConflict, "installation is already connected to another organization"}
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO github_route (org_id, installation_id, repo_pattern, service_id) VALUES ($1::uuid,$2,$3,$4::uuid) RETURNING id::text`,
		tx.OrgID(), in.InstallationID, strings.TrimSpace(in.RepoPattern), in.ServiceID).Scan(&id); err != nil {
		return nil, 0, bad("could not create route (invalid pattern, unknown service, or duplicate)")
	}
	return map[string]any{"id": id}, http.StatusCreated, nil
}
