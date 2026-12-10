package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/redact"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) statusRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/status-pages", s.with(tenancy.ActionRead, s.listStatusPages))
	mux.HandleFunc("PATCH /api/v1/status-pages/{id}", s.with(tenancy.ActionManage, s.updateStatusPage))
	mux.HandleFunc("DELETE /api/v1/status-pages/{id}", s.with(tenancy.ActionManage, s.deleteStatusPage))
	mux.HandleFunc("DELETE /api/v1/status-pages/{id}/components/{service}", s.with(tenancy.ActionManage, s.removeStatusComponent))
	mux.HandleFunc("DELETE /api/v1/status-pages/{id}/domains/{host}", s.with(tenancy.ActionManage, s.removeStatusDomain))
	mux.HandleFunc("PATCH /api/v1/status-pages/{id}/posts/{post}", s.with(tenancy.ActionRespond, s.updateStatusPost))
	mux.HandleFunc("DELETE /api/v1/status-pages/{id}/posts/{post}", s.with(tenancy.ActionRespond, s.deleteStatusPost))
	mux.HandleFunc("POST /api/v1/status-pages", s.with(tenancy.ActionManage, s.createStatusPage))
	mux.HandleFunc("POST /api/v1/status-pages/{id}/publish", s.with(tenancy.ActionManage, s.publishStatusPage))
	mux.HandleFunc("POST /api/v1/status-pages/{id}/components", s.with(tenancy.ActionManage, s.addStatusComponent))
	mux.HandleFunc("POST /api/v1/status-pages/{id}/posts", s.with(tenancy.ActionRespond, s.createStatusPost))
	mux.HandleFunc("POST /api/v1/status-pages/{id}/domains", s.with(tenancy.ActionManage, s.addStatusDomain))
	mux.HandleFunc("PUT /api/v1/status-pages/{id}/subscriptions", s.with(tenancy.ActionManage, s.setSubscriptions))
	mux.HandleFunc("GET /api/v1/status-pages/{id}/subscribers", s.with(tenancy.ActionManage, s.listSubscribers))
	mux.HandleFunc("DELETE /api/v1/status-pages/{id}/subscribers/{sid}", s.with(tenancy.ActionManage, s.removeSubscriber))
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
	if err := notifySubscribers(ctx, tx, r.PathValue("id"), id); err != nil {
		return nil, 0, err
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

func (s *Server) listStatusPages(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	type comp struct {
		ServiceID   string `json:"service_id"`
		DisplayName string `json:"display_name"`
		Position    int    `json:"position"`
	}
	type dom struct {
		Hostname  string `json:"hostname"`
		CertState string `json:"cert_state"`
	}
	type post struct {
		ID         string     `json:"id"`
		Title      string     `json:"title"`
		Body       string     `json:"body"`
		State      string     `json:"state"`
		StartedAt  time.Time  `json:"started_at"`
		ResolvedAt *time.Time `json:"resolved_at"`
	}
	type page struct {
		ID         string `json:"id"`
		Slug       string `json:"slug"`
		Title      string `json:"title"`
		Published  bool   `json:"published"`
		Components []comp `json:"components"`
		Domains    []dom  `json:"domains"`
		Posts      []post `json:"posts"`
		// Subscriptions: which forms the public page offers, and how many people are subscribed.
		Subscriptions struct {
			Email     bool `json:"email"`
			SMS       bool `json:"sms"`
			Confirmed int  `json:"confirmed"`
			Pending   int  `json:"pending"`
		} `json:"subscriptions"`
	}
	pages := []*page{}
	byID := map[string]*page{}
	rows, err := tx.Query(ctx, `SELECT id::text, slug, title, published, subscribe_email, subscribe_sms FROM status_page ORDER BY created_at`)
	if err != nil {
		return nil, 0, err
	}
	for rows.Next() {
		p := &page{Components: []comp{}, Domains: []dom{}, Posts: []post{}}
		if err := rows.Scan(&p.ID, &p.Slug, &p.Title, &p.Published, &p.Subscriptions.Email, &p.Subscriptions.SMS); err != nil {
			rows.Close()
			return nil, 0, err
		}
		pages, byID[p.ID] = append(pages, p), p
	}
	rows.Close()
	each := func(q string, scan func(id string, rows pgx.Rows) error) error {
		r, err := tx.Query(ctx, q)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			if err := scan("", r); err != nil {
				return err
			}
		}
		return r.Err()
	}
	if err := each(`SELECT page_id::text, service_id::text, display_name, sort_order FROM status_page_component ORDER BY sort_order, display_name`, func(_ string, r pgx.Rows) error {
		var pid string
		var c comp
		if err := r.Scan(&pid, &c.ServiceID, &c.DisplayName, &c.Position); err != nil {
			return err
		}
		if p := byID[pid]; p != nil {
			p.Components = append(p.Components, c)
		}
		return nil
	}); err != nil {
		return nil, 0, err
	}
	if err := each(`SELECT page_id::text, hostname, cert_state FROM custom_domain ORDER BY hostname`, func(_ string, r pgx.Rows) error {
		var pid string
		var d dom
		if err := r.Scan(&pid, &d.Hostname, &d.CertState); err != nil {
			return err
		}
		if p := byID[pid]; p != nil {
			p.Domains = append(p.Domains, d)
		}
		return nil
	}); err != nil {
		return nil, 0, err
	}
	if err := each(`SELECT page_id::text, id::text, title, body, state, started_at, resolved_at FROM status_post ORDER BY started_at DESC LIMIT 500`, func(_ string, r pgx.Rows) error {
		var pid string
		var x post
		if err := r.Scan(&pid, &x.ID, &x.Title, &x.Body, &x.State, &x.StartedAt, &x.ResolvedAt); err != nil {
			return err
		}
		if p := byID[pid]; p != nil && len(p.Posts) < 20 {
			p.Posts = append(p.Posts, x)
		}
		return nil
	}); err != nil {
		return nil, 0, err
	}
	subs, err := tx.Query(ctx, `SELECT page_id::text, count(*) FILTER (WHERE confirmed_at IS NOT NULL), count(*) FILTER (WHERE confirmed_at IS NULL)
	                             FROM status_subscriber GROUP BY page_id`)
	if err != nil {
		return nil, 0, err
	}
	defer subs.Close()
	for subs.Next() {
		var pid string
		var conf, pend int
		if err := subs.Scan(&pid, &conf, &pend); err != nil {
			return nil, 0, err
		}
		if p := byID[pid]; p != nil {
			p.Subscriptions.Confirmed, p.Subscriptions.Pending = conf, pend
		}
	}
	if err := subs.Err(); err != nil {
		return nil, 0, err
	}
	return map[string]any{"status_pages": pages, "single_org_urls": s.StatusSingleOrg, "subscribers_available": s.StatusSubscribers}, http.StatusOK, nil
}

func (s *Server) updateStatusPage(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct{ Title string }
	if err := decodeBody(r, &in); err != nil || strings.TrimSpace(in.Title) == "" || len(in.Title) > 200 {
		return nil, 0, bad("title is required (at most 200 characters)")
	}
	tag, err := tx.Exec(ctx, `UPDATE status_page SET title = $2 WHERE id = $1::uuid`, r.PathValue("id"), in.Title)
	if err != nil || tag.RowsAffected() == 0 {
		return nil, 0, notFound("page not found")
	}
	return map[string]string{"status": "updated"}, http.StatusOK, nil
}

func (s *Server) deleteStatusPage(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM status_page WHERE id = $1::uuid`, r.PathValue("id"))
	if err != nil || tag.RowsAffected() == 0 {
		return nil, 0, notFound("page not found")
	}
	return map[string]string{"status": "deleted"}, http.StatusOK, nil
}

func (s *Server) removeStatusComponent(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM status_page_component WHERE page_id = $1::uuid AND service_id = $2::uuid`, r.PathValue("id"), r.PathValue("service"))
	if err != nil || tag.RowsAffected() == 0 {
		return nil, 0, notFound("component not found")
	}
	return map[string]string{"status": "removed"}, http.StatusOK, nil
}

func (s *Server) removeStatusDomain(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM custom_domain WHERE page_id = $1::uuid AND hostname = lower($2)`, r.PathValue("id"), r.PathValue("host"))
	if err != nil || tag.RowsAffected() == 0 {
		return nil, 0, notFound("domain not found")
	}
	return map[string]string{"status": "removed"}, http.StatusOK, nil
}

// updateStatusPost edits an update's text or moves it along investigating ->
// identified -> monitoring -> resolved. Resolving stamps resolved_at; moving a
// post back out of resolved clears it.
func (s *Server) updateStatusPost(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct{ Title, Body, State *string }
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("invalid body")
	}
	redacted := func(p *string) *string {
		if p == nil {
			return nil
		}
		v := redact.String(*p)
		return &v
	}
	if in.Title != nil && strings.TrimSpace(*in.Title) == "" {
		return nil, 0, bad("title cannot be empty")
	}
	var oldState string
	if err := tx.QueryRow(ctx, `SELECT state FROM status_post WHERE id = $2::uuid AND page_id = $1::uuid FOR UPDATE`, r.PathValue("id"), r.PathValue("post")).Scan(&oldState); err != nil {
		return nil, 0, notFound("post not found")
	}
	tag, err := tx.Exec(ctx, `UPDATE status_post SET title = coalesce($3, title), body = coalesce($4, body), state = coalesce($5, state),
	      resolved_at = CASE WHEN coalesce($5, state) = 'resolved' THEN coalesce(resolved_at, now()) ELSE NULL END
	    WHERE id = $2::uuid AND page_id = $1::uuid`, r.PathValue("id"), r.PathValue("post"), redacted(in.Title), redacted(in.Body), in.State)
	if err != nil {
		return nil, 0, bad("invalid state")
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("post not found")
	}
	// Subscribers hear when an update moves to a new stage, not about every edit of its text.
	if in.State != nil && *in.State != oldState {
		if err := notifySubscribers(ctx, tx, r.PathValue("id"), r.PathValue("post")); err != nil {
			return nil, 0, err
		}
	}
	return map[string]string{"status": "updated"}, http.StatusOK, nil
}

func (s *Server) deleteStatusPost(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM status_post WHERE id = $2::uuid AND page_id = $1::uuid`, r.PathValue("id"), r.PathValue("post"))
	if err != nil || tag.RowsAffected() == 0 {
		return nil, 0, notFound("post not found")
	}
	return map[string]string{"status": "deleted"}, http.StatusOK, nil
}
