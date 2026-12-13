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

// notifySubscribers queues one message to every confirmed subscriber of a published page about a
// post, in the post's current stage. The delivery worker adds each person's own unsubscribe link when
// it sends. Safe to repeat within the same second: a subscriber never gets the same stage twice then.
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
	_, err = tx.Exec(ctx, `INSERT INTO notification (org_id, subscriber_id, kind, urgency, idempotency_key, send_after, purpose, subject, message)
	    SELECT s.org_id, s.id, s.channel, 'low', 'statuspost:' || $2 || ':' || $3 || ':' || extract(epoch FROM now())::bigint || ':' || s.id,
	           now(), 'status_update', $4, CASE s.channel WHEN 'sms' THEN $5 ELSE $6 END
	      FROM status_subscriber s
	     WHERE s.page_id = $1::uuid AND s.confirmed_at IS NOT NULL
	    ON CONFLICT (org_id, idempotency_key) DO NOTHING`, pageID, postID, state, subject, sms, email)
	return err
}

// setSubscriptions turns the public subscription forms of a page on or off. SMS is separate from
// email because every message costs money.
func (s *Server) setSubscriptions(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct{ Email, SMS *bool }
	if err := decodeBody(r, &in); err != nil || (in.Email == nil && in.SMS == nil) {
		return nil, 0, bad("email and/or sms (true|false) is required")
	}
	var audience string
	if err := tx.QueryRow(ctx, `SELECT audience FROM status_page WHERE id = $1::uuid`, r.PathValue("id")).Scan(&audience); err != nil {
		return nil, 0, notFound("page not found")
	}
	if audience != "public" && ((in.Email != nil && *in.Email) || (in.SMS != nil && *in.SMS)) {
		return nil, 0, conflict("a members-only page has no subscribers: make the page public to offer subscriptions")
	}
	var email, sms bool
	err := tx.QueryRow(ctx, `UPDATE status_page SET subscribe_email = coalesce($2, subscribe_email), subscribe_sms = coalesce($3, subscribe_sms)
	                          WHERE id = $1::uuid RETURNING subscribe_email, subscribe_sms`, r.PathValue("id"), in.Email, in.SMS).Scan(&email, &sms)
	if err != nil {
		return nil, 0, notFound("page not found")
	}
	return map[string]bool{"email": email, "sms": sms}, http.StatusOK, nil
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
	rows, err := tx.Query(ctx, `SELECT id::text, channel, address, confirmed_at, created_at FROM status_subscriber WHERE page_id = $1::uuid
	                             ORDER BY created_at DESC, id LIMIT $2 OFFSET $3`, r.PathValue("id"), limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	type sub struct {
		ID          string     `json:"id"`
		Channel     string     `json:"channel"`
		Address     string     `json:"address"`
		ConfirmedAt *time.Time `json:"confirmed_at"`
		CreatedAt   time.Time  `json:"created_at"`
	}
	out := []sub{}
	for rows.Next() {
		var x sub
		if err := rows.Scan(&x.ID, &x.Channel, &x.Address, &x.ConfirmedAt, &x.CreatedAt); err != nil {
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
