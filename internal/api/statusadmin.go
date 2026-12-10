package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/openduty/openduty/internal/redact"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) statusRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/status-pages", s.with(tenancy.ActionManage, s.createStatusPage))
	mux.HandleFunc("POST /api/v1/status-pages/{id}/publish", s.with(tenancy.ActionManage, s.publishStatusPage))
	mux.HandleFunc("POST /api/v1/status-pages/{id}/components", s.with(tenancy.ActionManage, s.addStatusComponent))
	mux.HandleFunc("POST /api/v1/status-pages/{id}/posts", s.with(tenancy.ActionRespond, s.createStatusPost))
	mux.HandleFunc("POST /api/v1/status-pages/{id}/domains", s.with(tenancy.ActionManage, s.addStatusDomain))
}

func (s *Server) createStatusPage(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		Slug, Title string
		Published   bool
	}
	if err := decodeBody(r, &in); err != nil || in.Slug == "" || in.Title == "" {
		return nil, 0, bad("slug and title are required")
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO status_page (org_id, slug, title, published) VALUES ($1::uuid,$2,$3,$4) RETURNING id::text`,
		tx.OrgID(), in.Slug, in.Title, in.Published).Scan(&id); err != nil {
		return nil, 0, bad("could not create page (slug must be lowercase letters, digits and dashes, and unused)")
	}
	return map[string]any{"id": id}, http.StatusCreated, nil
}

func (s *Server) addStatusComponent(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		ServiceID   string `json:"service_id"`
		DisplayName string `json:"display_name"`
		Position    int
	}
	if err := decodeBody(r, &in); err != nil || in.ServiceID == "" || in.DisplayName == "" {
		return nil, 0, bad("service_id and display_name are required")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO status_page_component (org_id, page_id, service_id, display_name, sort_order) VALUES ($1::uuid,$2::uuid,$3::uuid,$4,$5)`,
		tx.OrgID(), r.PathValue("id"), in.ServiceID, in.DisplayName, in.Position); err != nil {
		return nil, 0, bad("could not add component (unknown page or service, or already added)")
	}
	return map[string]string{"status": "ok"}, http.StatusCreated, nil
}

// createStatusPost publishes human-written text. It is redacted before storage
// as a backstop; whatever an operator types here is public once the page is.
func (s *Server) createStatusPost(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct{ Title, Body, State string }
	if err := decodeBody(r, &in); err != nil || strings.TrimSpace(in.Title) == "" {
		return nil, 0, bad("title is required")
	}
	if in.State == "" {
		in.State = "investigating"
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO status_post (org_id, page_id, title, body, state, resolved_at)
	    VALUES ($1::uuid,$2::uuid,$3,$4,$5, CASE WHEN $5 = 'resolved' THEN now() END) RETURNING id::text`,
		tx.OrgID(), r.PathValue("id"), redact.String(in.Title), redact.String(in.Body), in.State).Scan(&id); err != nil {
		return nil, 0, bad("could not create post (unknown page or invalid state)")
	}
	return map[string]any{"id": id}, http.StatusCreated, nil
}

func (s *Server) addStatusDomain(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct{ Hostname string }
	if err := decodeBody(r, &in); err != nil || in.Hostname == "" {
		return nil, 0, bad("hostname is required")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO custom_domain (org_id, hostname, page_id) VALUES ($1::uuid,lower($2),$3::uuid)`, tx.OrgID(), in.Hostname, r.PathValue("id")); err != nil {
		return nil, 0, apiError{http.StatusConflict, "hostname is invalid or already in use"}
	}
	// Certificates are issued by whatever terminates TLS in front of OpenDuty;
	// cert_state records what the operator or that component reports.
	return map[string]string{"cert_state": "pending"}, http.StatusCreated, nil
}

func (s *Server) publishStatusPage(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct{ Published bool }
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("published (true|false) is required")
	}
	tag, err := tx.Exec(ctx, `UPDATE status_page SET published = $2 WHERE id = $1::uuid`, r.PathValue("id"), in.Published)
	if err != nil || tag.RowsAffected() == 0 {
		return nil, 0, notFound("page not found")
	}
	return map[string]bool{"published": in.Published}, http.StatusOK, nil
}
