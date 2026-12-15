package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/redact"
	"github.com/openduty/openduty/internal/status"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) statusRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/status-pages", s.with(tenancy.ActionRead, s.listStatusPages))
	mux.HandleFunc("PATCH /api/v1/status-pages/{id}", s.with(tenancy.ActionManage, s.updateStatusPage))
	mux.HandleFunc("GET /api/v1/status-pages/{id}/view", s.with(tenancy.ActionRead, s.viewStatusPage))
	mux.HandleFunc("DELETE /api/v1/status-pages/{id}", s.with(tenancy.ActionManage, s.deleteStatusPage))
	mux.HandleFunc("DELETE /api/v1/status-pages/{id}/components/{service}", s.with(tenancy.ActionManage, s.removeStatusComponent))
	mux.HandleFunc("DELETE /api/v1/status-pages/{id}/domains/{host}", s.with(tenancy.ActionManage, s.removeStatusDomain))
	mux.HandleFunc("PATCH /api/v1/status-pages/{id}/posts/{post}", s.with(tenancy.ActionRespond, s.updateStatusPost))
	mux.HandleFunc("DELETE /api/v1/status-pages/{id}/posts/{post}", s.with(tenancy.ActionRespond, s.deleteStatusPost))
	mux.HandleFunc("POST /api/v1/status-pages", s.with(tenancy.ActionManage, s.createStatusPage))
	mux.HandleFunc("POST /api/v1/status-pages/{id}/publish", s.with(tenancy.ActionManage, s.publishStatusPage))
	mux.HandleFunc("POST /api/v1/status-pages/{id}/components", s.with(tenancy.ActionManage, s.addStatusComponent))
	mux.HandleFunc("POST /api/v1/status-pages/{id}/posts/{post}/retry", s.with(tenancy.ActionManage, s.retryStatusPost))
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
		Audience    string
	}
	if err := decodeBody(r, &in); err != nil || in.Slug == "" || in.Title == "" {
		return nil, 0, bad("slug and title are required")
	}
	if in.Audience == "" {
		in.Audience = "public"
	}
	if in.Audience != "public" && in.Audience != "members" {
		return nil, 0, bad("audience must be public or members")
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO status_page (org_id, slug, title, published, audience) VALUES ($1::uuid,$2,$3,$4,$5) RETURNING id::text`,
		tx.OrgID(), in.Slug, in.Title, in.Published, in.Audience).Scan(&id); err != nil {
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
	var in struct {
		Title, Body, State string
		Components         []string
	}
	if err := decodeBody(r, &in); err != nil || strings.TrimSpace(in.Title) == "" {
		return nil, 0, bad("title is required")
	}
	if in.State == "" {
		in.State = "investigating"
	}
	var id string
	if in.Components == nil {
		in.Components = []string{}
	}
	if err := tx.QueryRow(ctx, `INSERT INTO status_post (org_id, page_id, title, body, state, resolved_at, components)
            SELECT $1::uuid, $2::uuid, $3, $4, $5, CASE WHEN $5 = 'resolved' THEN now() END, $6::text[]
             WHERE NOT EXISTS (SELECT 1 FROM unnest($6::text[]) k WHERE NOT EXISTS (
               SELECT 1 FROM status_page_component c WHERE c.page_id = $2::uuid AND c.subscription_key = k))
         RETURNING id::text`,
		tx.OrgID(), r.PathValue("id"), redact.String(in.Title), redact.String(in.Body), in.State, in.Components).Scan(&id); err != nil {
		return nil, 0, bad("could not create post (unknown page, component or state)")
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
		Key         string `json:"key"`
		ServiceID   string `json:"service_id"`
		DisplayName string `json:"display_name"`
		Position    int    `json:"position"`
	}
	type dom struct {
		Hostname  string `json:"hostname"`
		CertState string `json:"cert_state"`
	}
	type post struct {
		Components []string   `json:"components"`
		Failed     int        `json:"failed"`
		ID         string     `json:"id"`
		Title      string     `json:"title"`
		Body       string     `json:"body"`
		State      string     `json:"state"`
		StartedAt  time.Time  `json:"started_at"`
		ResolvedAt *time.Time `json:"resolved_at"`
	}
	type page struct {
		ID        string `json:"id"`
		Slug      string `json:"slug"`
		Title     string `json:"title"`
		Published bool   `json:"published"`
		// Audience is public, or members: only signed-in members of the organization. AudienceCount is
		// how many people that is today (the preview of who would be able to read a members-only page).
		Audience      string `json:"audience"`
		AudienceCount int    `json:"audience_count"`
		Components    []comp `json:"components"`
		Domains       []dom  `json:"domains"`
		Posts         []post `json:"posts"`
		// Subscriptions: which forms the public page offers, and how many people are subscribed.
		Subscriptions struct {
			Webhook   bool `json:"webhook"`
			Slack     bool `json:"slack"`
			Email     bool `json:"email"`
			SMS       bool `json:"sms"`
			Confirmed int  `json:"confirmed"`
			Pending   int  `json:"pending"`
		} `json:"subscriptions"`
	}
	pages := []*page{}
	byID := map[string]*page{}
	rows, err := tx.Query(ctx, `SELECT id::text, slug, title, published, subscribe_email, subscribe_sms, subscribe_webhook, subscribe_slack, audience,
	       CASE WHEN audience = 'members' THEN (SELECT count(*) FROM membership)::int ELSE 0 END FROM status_page ORDER BY created_at`)
	if err != nil {
		return nil, 0, err
	}
	for rows.Next() {
		p := &page{Components: []comp{}, Domains: []dom{}, Posts: []post{}}
		if err := rows.Scan(&p.ID, &p.Slug, &p.Title, &p.Published, &p.Subscriptions.Email, &p.Subscriptions.SMS, &p.Subscriptions.Webhook, &p.Subscriptions.Slack, &p.Audience, &p.AudienceCount); err != nil {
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
	if err := each(`SELECT page_id::text, service_id::text, display_name, sort_order, subscription_key FROM status_page_component ORDER BY sort_order, display_name`, func(_ string, r pgx.Rows) error {
		var pid string
		var c comp
		if err := r.Scan(&pid, &c.ServiceID, &c.DisplayName, &c.Position, &c.Key); err != nil {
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
	if err := each(`SELECT page_id::text, id::text, title, body, state, started_at, resolved_at, components,
        (SELECT count(*) FROM notification n WHERE n.status_batch = status_post.delivery_batch AND n.state = 'failed')
        FROM status_post ORDER BY started_at DESC LIMIT 500`, func(_ string, r pgx.Rows) error {
		var pid string
		var x post
		if err := r.Scan(&pid, &x.ID, &x.Title, &x.Body, &x.State, &x.StartedAt, &x.ResolvedAt, &x.Components, &x.Failed); err != nil {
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

// updateStatusPage renames a page and/or changes who may read it. Making a page members-only removes
// its subscribers (they are people outside the organization, and the page no longer reaches them):
// when there are any the request must say so with confirm_remove_subscribers, so nobody loses a list
// by accident. Their queued messages go with them.
func (s *Server) updateStatusPage(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in struct {
		Title                    *string
		Audience                 *string
		ConfirmRemoveSubscribers bool `json:"confirm_remove_subscribers"`
	}
	if err := decodeBody(r, &in); err != nil || (in.Title == nil && in.Audience == nil) {
		return nil, 0, bad("title and/or audience is required")
	}
	if in.Title != nil && (strings.TrimSpace(*in.Title) == "" || len(*in.Title) > 200) {
		return nil, 0, bad("title is required (at most 200 characters)")
	}
	if in.Audience != nil && *in.Audience != "public" && *in.Audience != "members" {
		return nil, 0, bad("audience must be public or members")
	}
	id := r.PathValue("id")
	var oldAudience string
	if err := tx.QueryRow(ctx, `SELECT audience FROM status_page WHERE id = $1::uuid FOR UPDATE`, id).Scan(&oldAudience); err != nil {
		return nil, 0, notFound("page not found")
	}
	removed := 0
	if in.Audience != nil && *in.Audience == "members" && oldAudience != "members" {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM status_subscriber WHERE page_id = $1::uuid`, id).Scan(&n); err != nil {
			return nil, 0, err
		}
		if n > 0 && !in.ConfirmRemoveSubscribers {
			return nil, 0, conflict("this page has subscribers; a members-only page has none, so they would be removed: send confirm_remove_subscribers=true to go ahead")
		}
		tag, err := tx.Exec(ctx, `DELETE FROM status_subscriber WHERE page_id = $1::uuid`, id)
		if err != nil {
			return nil, 0, err
		}
		removed = int(tag.RowsAffected())
		if _, err := tx.Exec(ctx, `UPDATE status_page SET subscribe_email = false, subscribe_sms = false, subscribe_webhook = false, subscribe_slack = false WHERE id = $1::uuid`, id); err != nil {
			return nil, 0, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE status_page SET title = coalesce($2, title), audience = coalesce($3, audience) WHERE id = $1::uuid`, id, in.Title, in.Audience); err != nil {
		return nil, 0, err
	}
	if in.Audience != nil && *in.Audience != oldAudience {
		if err := tx.Audit(ctx, "user:"+userID, "status_page.audience", id, map[string]any{"from": oldAudience, "to": *in.Audience, "subscribers_removed": removed}); err != nil {
			return nil, 0, err
		}
	}
	return map[string]any{"status": "updated", "subscribers_removed": removed}, http.StatusOK, nil
}

// viewStatusPage is what a signed-in member reads: the page exactly as visitors would see it, plus
// who may. A members-only page that is published is open to every member; anything else (a draft, or
// a public page, which has its own address) is for administrators, as a preview.
func (s *Server) viewStatusPage(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var published bool
	var audience, slug string
	if err := tx.QueryRow(ctx, `SELECT published, audience, slug FROM status_page WHERE id = $1::uuid`, r.PathValue("id")).Scan(&published, &audience, &slug); err != nil {
		return nil, 0, notFound("page not found")
	}
	role, err := tx.RoleOf(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	if !(published && audience == "members") && !tenancy.Can(role, tenancy.ActionManage) {
		return nil, 0, notFound("page not found")
	}
	page, ok, err := status.LoadPage(ctx, tx, r.PathValue("id"))
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, notFound("page not found")
	}
	return map[string]any{"page": page, "audience": audience, "published": published, "slug": slug, "preview": !(published && audience == "members")}, http.StatusOK, nil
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
              delivery_batch = CASE WHEN $5 IS NOT NULL AND $5 <> state THEN gen_random_uuid() ELSE delivery_batch END,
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
