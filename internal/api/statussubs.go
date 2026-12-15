package api

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
)

var stageLabel = map[string]string{"investigating": "Investigating", "identified": "Identified", "monitoring": "Monitoring", "resolved": "Resolved"}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// notifySubscribers queues one message to each matching confirmed subscriber of a published page about a
// post, in the post's current stage. The delivery worker adds each person's own unsubscribe link when
// it sends. The batch changes only on a stage transition.
func notifySubscribers(ctx context.Context, tx tenancy.TenantTx, pageID, postID string) error {
	var pageTitle, title, body, state string
	var published bool
	var audience string
	err := tx.QueryRow(ctx, `SELECT sp.title, sp.published, sp.audience, p.title, p.body, p.state FROM status_post p
	                          JOIN status_page sp ON sp.id = p.page_id AND sp.org_id = p.org_id
	                         WHERE p.id = $2::uuid AND p.page_id = $1::uuid`, pageID, postID).Scan(&pageTitle, &published, &audience, &title, &body, &state)
	if err != nil || !published || audience != "public" {
		return err
	}
	label := stageLabel[state]
	subject := cut(pageTitle+": "+title+" ("+label+")", 250)
	email := cut(pageTitle+"\n"+label+": "+title+"\n\n"+body, 1500)
	sms := cut(pageTitle+": "+title+" ("+label+")", 180)
	_, err = tx.Exec(ctx, `INSERT INTO notification (org_id, subscriber_id, kind, urgency, idempotency_key, send_after, purpose, subject, message, status_batch)
            SELECT s.org_id, s.id, s.channel, 'low', 'statuspost:' || p.delivery_batch || ':' || s.id,
                   now(), 'status_update', $3, CASE s.channel WHEN 'sms' THEN $4 ELSE $5 END, p.delivery_batch
              FROM status_subscriber s JOIN status_post p ON p.page_id = s.page_id AND p.org_id = s.org_id
             WHERE s.page_id = $1::uuid AND p.id = $2::uuid AND s.confirmed_at IS NOT NULL
               AND (cardinality(p.components) = 0 OR cardinality(s.components) = 0 OR p.components && s.components)
            ON CONFLICT (org_id, idempotency_key) DO NOTHING`, pageID, postID, subject, sms, email)
	return err
}

// setSubscriptions turns the public subscription forms of a page on or off. SMS is separate from
// email because every message costs money.
func (s *Server) setSubscriptions(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct{ Email, SMS, Webhook, Slack *bool }
	if err := decodeBody(r, &in); err != nil || (in.Email == nil && in.SMS == nil && in.Webhook == nil && in.Slack == nil) {
		return nil, 0, bad("provide email, sms, webhook or slack (true|false)")
	}
	var audience string
	if err := tx.QueryRow(ctx, `SELECT audience FROM status_page WHERE id = $1::uuid`, r.PathValue("id")).Scan(&audience); err != nil {
		return nil, 0, notFound("page not found")
	}
	if audience != "public" && ((in.Email != nil && *in.Email) || (in.SMS != nil && *in.SMS) || (in.Webhook != nil && *in.Webhook) || (in.Slack != nil && *in.Slack)) {
		return nil, 0, conflict("a members-only page has no subscribers: make the page public to offer subscriptions")
	}
	var email, sms, webhook, slack bool
	err := tx.QueryRow(ctx, `UPDATE status_page SET subscribe_email = coalesce($2, subscribe_email), subscribe_sms = coalesce($3, subscribe_sms), subscribe_webhook=coalesce($4,subscribe_webhook),subscribe_slack=coalesce($5,subscribe_slack)
	                          WHERE id = $1::uuid RETURNING subscribe_email,subscribe_sms,subscribe_webhook,subscribe_slack`, r.PathValue("id"), in.Email, in.SMS, in.Webhook, in.Slack).Scan(&email, &sms, &webhook, &slack)
	if err != nil {
		return nil, 0, notFound("page not found")
	}
	return map[string]bool{"email": email, "sms": sms, "webhook": webhook, "slack": slack}, http.StatusOK, nil
}

func (s *Server) listSubscribers(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	limit, offset := 100, 0
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 500 {
		limit = v
	}
	if v, err := strconv.Atoi(r.URL.Query().Get("offset")); err == nil && v > 0 {
		offset = v
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM status_page WHERE id = $1::uuid)`, r.PathValue("id")).Scan(&exists); err != nil || !exists {
		return nil, 0, notFound("page not found")
	}
	rows, err := tx.Query(ctx, `SELECT id::text,channel,CASE WHEN endpoint IS NULL THEN address ELSE 'Endpoint '||left(address,10) END,confirmed_at,created_at,components FROM status_subscriber WHERE page_id = $1::uuid
	                             ORDER BY created_at DESC, id LIMIT $2 OFFSET $3`, r.PathValue("id"), limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	type sub struct {
		Components  []string   `json:"components"`
		ID          string     `json:"id"`
		Channel     string     `json:"channel"`
		Address     string     `json:"address"`
		ConfirmedAt *time.Time `json:"confirmed_at"`
		CreatedAt   time.Time  `json:"created_at"`
	}
	out := []sub{}
	for rows.Next() {
		var x sub
		if err := rows.Scan(&x.ID, &x.Channel, &x.Address, &x.ConfirmedAt, &x.CreatedAt, &x.Components); err != nil {
			return nil, 0, err
		}
		out = append(out, x)
	}
	return map[string]any{"subscribers": out}, http.StatusOK, rows.Err()
}

func (s *Server) removeSubscriber(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM status_subscriber WHERE id = $2::uuid AND page_id = $1::uuid`, r.PathValue("id"), r.PathValue("sid"))
	if err != nil || tag.RowsAffected() == 0 {
		return nil, 0, notFound("subscriber not found")
	}
	return map[string]string{"status": "removed"}, http.StatusOK, nil
}

// retryStatusPost preserves delivery IDs so receivers can deduplicate an uncertain send.
func (s *Server) retryStatusPost(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var batch string
	if err := tx.QueryRow(ctx, `SELECT p.delivery_batch::text FROM status_post p JOIN status_page sp ON sp.id=p.page_id AND sp.org_id=p.org_id
 WHERE p.id=$2::uuid AND p.page_id=$1::uuid AND sp.published AND sp.audience='public' FOR UPDATE OF p`, r.PathValue("id"), r.PathValue("post")).Scan(&batch); err != nil {
		return nil, 0, notFound("published update not found")
	}
	tag, err := tx.Exec(ctx, `UPDATE notification SET state='pending',attempts=0,send_after=now(),claimed_until=NULL,
 claimed_by=NULL,lease_token=NULL,last_error=NULL
 WHERE status_batch=$1::uuid AND state='failed' AND purpose='status_update'`, batch)
	if err != nil {
		return nil, 0, err
	}
	result := map[string]any{"retried": tag.RowsAffected()}
	if tag.RowsAffected() > 0 {
		if err := tx.Audit(ctx, "user:"+userID, "status_post.retry", r.PathValue("post"), result); err != nil {
			return nil, 0, err
		}
	}
	return result, http.StatusOK, nil
}
