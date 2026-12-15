package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/notify"
	"github.com/openduty/openduty/internal/redact"
	"github.com/openduty/openduty/internal/tenancy"
)

// Contact methods and notification rules belong to the person, not the org.
// These endpoints act on the calling user's own rows only (row-level security
// enforces it); addresses are never returned in full.

func (s *Server) contactRoutes(mux *routeMux) {
	mux.HandleFunc("POST /api/v1/me/contact-methods/{id}/test", s.with(tenancy.ActionRead, s.testContact))
	mux.HandleFunc("GET /api/v1/me/contact-methods/{id}/test/{delivery}", s.with(tenancy.ActionRead, s.testResult))
	mux.HandleFunc("GET /api/v1/me/notification-channels", s.with(tenancy.ActionRead, s.notificationChannels))
	mux.HandleFunc("GET /api/v1/me/contact-methods", s.with(tenancy.ActionRead, s.listContacts))
	mux.HandleFunc("POST /api/v1/me/contact-methods", s.with(tenancy.ActionRead, s.createContact))
	mux.HandleFunc("DELETE /api/v1/me/contact-methods/{id}", s.with(tenancy.ActionRead, s.deleteContact))
	mux.HandleFunc("GET /api/v1/me/notification-rules", s.with(tenancy.ActionRead, s.listRules))
	mux.HandleFunc("POST /api/v1/me/notification-rules", s.with(tenancy.ActionRead, s.createRule))
	mux.HandleFunc("DELETE /api/v1/me/notification-rules/{id}", s.with(tenancy.ActionRead, s.deleteRule))
}

var (
	reE164    = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)
	reChatID  = regexp.MustCompile(`^-?[0-9]{1,20}$`)
	rePushKey = regexp.MustCompile(`^[A-Za-z0-9]{20,40}$`)
	reHandle  = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
	contactOK = map[string]bool{"push": true, "sms": true, "voice": true, "email": true, "telegram": true, "slack_dm": true, "pushover": true, "ntfy": true,
		"webhook": true, "discord": true, "teams": true, "gchat": true, "matrix": true, "mattermost": true}
	errAddress = bad("address is not valid for that kind")
)

func validateAddress(kind, addr string) error {
	if !contactOK[kind] {
		return bad("kind must be one of push, sms, voice, email, telegram, slack_dm, pushover, ntfy, webhook, discord, teams, gchat, matrix, mattermost")
	}
	if len(addr) == 0 || len(addr) > 512 || strings.ContainsAny(addr, "\r\n\x00") {
		return errAddress
	}
	ok := false
	switch kind {
	case "email":
		ok = strings.Count(addr, "@") == 1 && !strings.ContainsAny(addr, " ,;<>") && len(addr) <= 254
	case "sms", "voice":
		ok = reE164.MatchString(addr)
	case "telegram":
		ok = reChatID.MatchString(addr)
	case "pushover":
		ok = rePushKey.MatchString(addr)
	case "push":
		ok = reHandle.MatchString(addr)
	case "discord":
		ok = notify.ValidDiscordAddress(addr)
	case "gchat":
		ok = notify.ValidGoogleChatAddress(addr)
	case "mattermost":
		ok = notify.ValidMattermostAddress(addr)
	case "matrix":
		ok = notify.ValidMatrixRoom(addr)
	case "webhook", "teams":
		u, err := url.Parse(addr)
		ok = err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
	case "ntfy", "slack_dm":
		u, err := url.Parse(addr)
		ok = err == nil && u.Scheme == "https" && u.Host != "" && (kind != "ntfy" || strings.Trim(u.Path, "/") != "")
	}
	if !ok {
		return errAddress
	}
	return nil
}

func mask(addr string) string {
	if len(addr) <= 4 {
		return "****"
	}
	return "…" + addr[len(addr)-4:]
}

func (s *Server) listContacts(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, kind, address FROM contact_method ORDER BY kind, id`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, kind, addr string
		if err := rows.Scan(&id, &kind, &addr); err != nil {
			return nil, 0, err
		}
		out = append(out, map[string]any{"id": id, "kind": kind, "address": maskFor(kind, addr)})
	}
	return map[string]any{"contact_methods": out}, http.StatusOK, rows.Err()
}

func (s *Server) createContact(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in struct{ Kind, Address string }
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("kind and address are required")
	}
	if in.Kind == "webpush" {
		return nil, 0, bad("add a browser with POST /api/v1/me/webpush")
	}
	if err := validateAddress(in.Kind, in.Address); err != nil {
		return nil, 0, err
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address) VALUES ($1::uuid,$2,$3) RETURNING id::text`,
		userID, in.Kind, in.Address).Scan(&id); err != nil {
		return nil, 0, err
	}
	return map[string]any{"id": id, "kind": in.Kind, "address": mask(in.Address)}, http.StatusCreated, nil
}

func (s *Server) deleteContact(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	// Removing a way of being reached must not leave a push channel as the only one: its rules would
	// stay, and a phone or browser that is off or out of reach would be the whole plan.
	var leaves bool
	if err := tx.QueryRow(ctx, `
	  SELECT EXISTS (
	    SELECT 1
	      FROM notification_rule r
	      JOIN contact_method c ON c.id = r.contact_method_id AND c.user_id = r.user_id
	     WHERE c.id::text = lower($1) AND c.kind NOT IN ('push','webpush')
	       AND EXISTS (SELECT 1 FROM notification_rule p JOIN contact_method pc ON pc.id = p.contact_method_id AND pc.user_id = p.user_id
	                    WHERE p.user_id = r.user_id AND p.org_id IS NOT DISTINCT FROM r.org_id AND pc.kind IN ('push','webpush'))
	       AND NOT EXISTS (SELECT 1 FROM notification_rule o JOIN contact_method oc ON oc.id = o.contact_method_id AND oc.user_id = o.user_id
	                        WHERE o.user_id = r.user_id AND o.org_id IS NOT DISTINCT FROM r.org_id AND oc.kind NOT IN ('push','webpush') AND oc.id <> c.id))`,
		r.PathValue("id")).Scan(&leaves); err != nil {
		return nil, 0, bad("invalid id")
	}
	if leaves {
		return nil, 0, bad("this is the last non-push contact method in use; remove the push rules first")
	}
	tag, err := tx.Exec(ctx, `DELETE FROM contact_method WHERE id = $1::uuid`, r.PathValue("id"))
	if err != nil {
		return nil, 0, bad("invalid id")
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("contact method not found")
	}
	return map[string]string{"status": "deleted"}, http.StatusOK, nil
}

// scopeOrg returns the org id a rule scope applies to (nil = user default).
func scopeOrg(tx tenancy.TenantTx, scope string) (any, error) {
	switch scope {
	case "", "default":
		return nil, nil
	case "org":
		return tx.OrgID(), nil
	}
	return nil, bad(`scope must be "default" or "org"`)
}

func (s *Server) listRules(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT r.id::text, r.contact_method_id::text, c.kind, r.delay_seconds, r.urgency, r.org_id IS NOT NULL
	                              FROM notification_rule r JOIN contact_method c ON c.id = r.contact_method_id AND c.user_id = r.user_id
	                             WHERE r.org_id IS NULL OR r.org_id = $1::uuid ORDER BY r.org_id NULLS FIRST, r.delay_seconds, r.id`, tx.OrgID())
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, cm, kind, urg string
		var delay int
		var orgScoped bool
		if err := rows.Scan(&id, &cm, &kind, &delay, &urg, &orgScoped); err != nil {
			return nil, 0, err
		}
		scope := "default"
		if orgScoped {
			scope = "org"
		}
		out = append(out, map[string]any{"id": id, "contact_method_id": cm, "kind": kind, "delay_seconds": delay, "urgency": urg, "scope": scope})
	}
	return map[string]any{"notification_rules": out}, http.StatusOK, rows.Err()
}

// nonPushRules counts the user's rules in a scope that are not push.
func nonPushRules(ctx context.Context, tx tenancy.TenantTx, org any, exclude string) (nonPush, push int, err error) {
	err = tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE c.kind NOT IN ('push','webpush')), count(*) FILTER (WHERE c.kind IN ('push','webpush'))
	                          FROM notification_rule r JOIN contact_method c ON c.id = r.contact_method_id AND c.user_id = r.user_id
	                         WHERE r.org_id IS NOT DISTINCT FROM $1::uuid AND ($2 = '' OR r.id <> $2::uuid)`, org, exclude).Scan(&nonPush, &push)
	return
}

func (s *Server) createRule(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in struct {
		ContactMethodID string `json:"contact_method_id"`
		DelaySeconds    int    `json:"delay_seconds"`
		Urgency         string
		Scope           string
	}
	if err := decodeBody(r, &in); err != nil || in.ContactMethodID == "" {
		return nil, 0, bad("contact_method_id is required")
	}
	if in.Urgency == "" {
		in.Urgency = "high"
	}
	if in.Urgency != "high" && in.Urgency != "low" || in.DelaySeconds < 0 || in.DelaySeconds > 86400 {
		return nil, 0, bad("urgency must be high or low and delay_seconds between 0 and 86400")
	}
	org, err := scopeOrg(tx, in.Scope)
	if err != nil {
		return nil, 0, err
	}
	var kind string
	if err := tx.QueryRow(ctx, `SELECT kind FROM contact_method WHERE id = $1::uuid`, in.ContactMethodID).Scan(&kind); err != nil {
		return nil, 0, notFound("contact method not found")
	}
	// Push is never the sole way to reach someone: it depends on a phone, a
	// vendor and a relay. Require a non-push method in the same plan first.
	if pushClass(kind) {
		if np, _, err := nonPushRules(ctx, tx, org, ""); err != nil {
			return nil, 0, err
		} else if np == 0 {
			return nil, 0, bad("push cannot be the only contact method: add an email, SMS, voice or chat rule first")
		}
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO notification_rule (user_id, org_id, delay_seconds, contact_method_id, urgency) VALUES ($1::uuid,$2::uuid,$3,$4::uuid,$5) RETURNING id::text`,
		userID, org, in.DelaySeconds, in.ContactMethodID, in.Urgency).Scan(&id); err != nil {
		return nil, 0, bad("could not create rule")
	}
	return map[string]any{"id": id}, http.StatusCreated, nil
}

func (s *Server) deleteRule(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	var kind string
	var org *string
	if err := tx.QueryRow(ctx, `SELECT c.kind, r.org_id::text FROM notification_rule r JOIN contact_method c ON c.id = r.contact_method_id AND c.user_id = r.user_id WHERE r.id = $1::uuid`, id).Scan(&kind, &org); err != nil {
		return nil, 0, notFound("rule not found")
	}
	if !pushClass(kind) {
		var o any
		if org != nil {
			o = *org
		}
		np, push, err := nonPushRules(ctx, tx, o, id)
		if err != nil {
			return nil, 0, err
		}
		if np == 0 && push > 0 {
			return nil, 0, bad("this is the last non-push rule; remove the push rules first")
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM notification_rule WHERE id = $1::uuid`, id); err != nil {
		return nil, 0, err
	}
	return map[string]string{"status": "deleted"}, http.StatusOK, nil
}

func (s *Server) testContact(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	var id string
	var wait int
	if err := tx.QueryRow(ctx, `SELECT signup_allow($1,10,3600)`, s.limitKey("contact-test", uid)).Scan(&wait); err != nil {
		return nil, 0, err
	}
	if wait > 0 {
		return nil, 0, apiError{429, "test limit reached, try later"}
	}
	err := tx.QueryRow(ctx, `INSERT INTO notification(org_id,user_id,contact_method_id,kind,idempotency_key,send_after,purpose,message,max_attempts)
 SELECT $1,user_id,id,kind,$2,now(),'contact_test','OpenDuty test notification. No action needed.',1 FROM contact_method WHERE id=$3 AND user_id=$4 RETURNING id::text`,
		tx.OrgID(), newToken("test:"), r.PathValue("id"), uid).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, apiError{404, "contact not found"}
	}
	return map[string]string{"id": id}, 202, err
}

func (s *Server) testResult(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	var state, msg string
	err := tx.QueryRow(ctx, `SELECT state,coalesce(last_error,'') FROM notification WHERE id=$1 AND contact_method_id=$2 AND user_id=$3 AND purpose='contact_test'`, r.PathValue("delivery"), r.PathValue("id"), uid).Scan(&state, &msg)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, apiError{404, "test not found"}
	}
	return map[string]string{"state": state, "error": redact.String(msg)}, 200, err
}

func (s *Server) notificationChannels(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	var workers int
	var channels map[string]int
	err := tx.QueryRow(ctx, `
		WITH live AS (
			SELECT kinds FROM notify_capability WHERE reported_at > now() - interval '90 seconds'
		), counts AS (
			SELECT kind, count(*) AS n FROM live, unnest(kinds) AS kind GROUP BY kind
		)
		SELECT (SELECT count(*) FROM live), coalesce(jsonb_object_agg(kind, n), '{}') FROM counts`).Scan(&workers, &channels)
	return map[string]any{"workers": workers, "channels": channels}, http.StatusOK, err
}
