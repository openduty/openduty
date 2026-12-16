package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/openduty/openduty/internal/subtoken"
	"github.com/openduty/openduty/internal/tenancy"
)

const createBroadcastHook = "POST /api/v1/broadcast-webhooks"

func (s *Server) hookRoutes(mux *routeMux) {
	mux.HandleFunc(createBroadcastHook, s.with(tenancy.ActionManage, s.createHook))
	mux.HandleFunc("POST /api/v1/incident-webhooks", s.with(tenancy.ActionManage, s.createHook))
	mux.HandleFunc("GET /api/v1/incident-webhooks", s.with(tenancy.ActionManage, s.listHooks))
	mux.HandleFunc("DELETE /api/v1/incident-webhooks/{id}", s.with(tenancy.ActionManage, s.removeHook))
	mux.HandleFunc("GET /api/v1/incident-webhooks/{id}/deliveries", s.with(tenancy.ActionManage, s.hookDeliveries))
	mux.HandleFunc("POST /api/v1/incident-webhooks/{id}/deliveries/{delivery}/replay", s.with(tenancy.ActionManage, s.replayHook))
}
func (s *Server) createHook(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		URL     string
		Service string `json:"service_id"`
	}
	if decodeBody(r, &in) != nil || !subtoken.ValidEndpoint("webhook", in.URL) {
		return nil, 0, bad("provide a public HTTPS endpoint")
	}
	var id string
	if err := tx.QueryRow(ctx, "SELECT gen_random_uuid()::text").Scan(&id); err != nil {
		return nil, 0, err
	}
	key := newToken("whsec_")
	raw, err := json.Marshal(map[string]string{"url": in.URL, "key": key})
	if err != nil {
		return nil, 0, err
	}
	dest, err := s.Store.SealOutbound("hook/"+tx.OrgID()+"/"+id, raw, 0)
	if err != nil {
		return nil, 0, bad("set OPENDUTY_SIGNING_SECRET on core and notify")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO lifecycle_hook(id,org_id,service_id,destination,broadcast_only) VALUES($1,$2,nullif($3,'')::uuid,$4,$5)`, id, tx.OrgID(), in.Service, dest, r.Pattern == createBroadcastHook); err != nil {
		return nil, 0, bad("could not create webhook, check service_id")
	}
	return map[string]string{"id": id, "secret": key}, 201, nil
}

func (s *Server) listHooks(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var hooks json.RawMessage
	err := tx.QueryRow(ctx, `SELECT coalesce(json_agg(t),'[]') FROM (SELECT id,service_id,broadcast_only,created_at FROM lifecycle_hook ORDER BY created_at) t`).Scan(&hooks)
	return map[string]any{"hooks": hooks}, 200, err
}

func (s *Server) removeHook(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id, err := validID(r, "webhook")
	if err != nil {
		return nil, 0, err
	}
	tag, err := tx.Exec(ctx, "DELETE FROM lifecycle_hook WHERE id=$1", id)
	if err != nil {
		return nil, 0, err
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("webhook not found")
	}
	_, err = tx.Exec(ctx, `UPDATE notification SET state='cancelled' WHERE purpose='lifecycle' AND subject=$1::uuid::text AND state='pending'`, id)
	return map[string]bool{"deleted": true}, 200, err
}

func (s *Server) hookDeliveries(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id, err := validID(r, "webhook")
	if err != nil {
		return nil, 0, err
	}
	var rows json.RawMessage
	err = tx.QueryRow(ctx, `SELECT coalesce(json_agg(d),'[]') FROM (
 SELECT id,coalesce(message::jsonb->'payload',message::jsonb)->>'event_id' event_id,coalesce(message::jsonb->'payload',message::jsonb)->>'event' event,state,attempts,last_error,created_at,delivered_at
 FROM notification WHERE purpose='lifecycle' AND subject=$1::uuid::text ORDER BY created_at DESC,id LIMIT 100) d`, id).Scan(&rows)
	return map[string]any{"deliveries": rows}, 200, err
}
func (s *Server) replayHook(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id, err := validID(r, "webhook")
	if err != nil {
		return nil, 0, err
	}
	delivery := r.PathValue("delivery")
	if !uuidRe.MatchString(delivery) {
		return nil, 0, bad("invalid delivery")
	}
	tag, err := tx.Exec(ctx, `UPDATE notification SET state='pending',attempts=0,send_after=now(),claimed_until=NULL,lease_token=NULL,claimed_by=NULL,last_error=NULL,delivered_at=NULL
 WHERE purpose='lifecycle' AND subject=$1::uuid::text AND id=$2 AND (state IN ('sent','failed') OR (state='pending' AND attempts>=max_attempts AND claimed_until<=now()))
 AND EXISTS(SELECT 1 FROM lifecycle_hook WHERE id=$1)`, id, delivery)
	if err != nil {
		return nil, 0, err
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("no replayable delivery")
	}
	return map[string]bool{"queued": true}, 202, nil
}
