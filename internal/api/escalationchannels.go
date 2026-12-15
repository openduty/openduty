package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/subtoken"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) createChannel(ctx context.Context, tx tenancy.TenantTx, user string, r *http.Request) (any, int, error) {
	var in struct{ Name, URL string }
	if decodeBody(r, &in) != nil || strings.TrimSpace(in.Name) == "" || len(in.Name) > 100 || !subtoken.ValidEndpoint("slack", in.URL) {
		return nil, 0, bad("provide a channel name up to 100 bytes and a Slack incoming webhook URL")
	}
	var id string
	if err := tx.QueryRow(ctx, "SELECT gen_random_uuid()::text").Scan(&id); err != nil {
		return nil, 0, err
	}
	dest, err := s.Store.SealOutbound("channel/"+tx.OrgID()+"/"+id, []byte(in.URL), 0)
	if err != nil {
		return nil, 0, bad("set OPENDUTY_SIGNING_SECRET on core and notify")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO escalation_channel(id,org_id,name,destination) VALUES($1,$2,$3,$4)`, id, tx.OrgID(), strings.TrimSpace(in.Name), dest); err != nil {
		return nil, 0, bad("could not create channel (duplicate name?)")
	}
	return map[string]string{"id": id}, 201, tx.Audit(ctx, "user:"+user, "escalation_channel.create", id, nil)
}

func (s *Server) listChannels(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	var channels json.RawMessage
	err := tx.QueryRow(ctx, `SELECT coalesce(json_agg(t),'[]') FROM (SELECT id,name FROM escalation_channel ORDER BY name) t`).Scan(&channels)
	return map[string]any{"channels": channels}, 200, err
}

func (s *Server) deleteChannel(ctx context.Context, tx tenancy.TenantTx, user string, r *http.Request) (any, int, error) {
	id, err := validID(r, "channel")
	if err != nil {
		return nil, 0, err
	}
	err = tx.QueryRow(ctx, `SELECT id::text FROM escalation_channel WHERE id=$1 FOR UPDATE`, id).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, notFound("channel not found")
	}
	if err != nil {
		return nil, 0, err
	}
	var used bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM escalation_step WHERE (target_kind='channel' AND target_id=$1::uuid)
 OR additional_targets @> jsonb_build_array(jsonb_build_object('target_kind','channel','target_id',$1::uuid)))`, id).Scan(&used); err != nil {
		return nil, 0, err
	}
	if used {
		return nil, 0, conflict("remove this channel from escalation policies first")
	}
	if _, err := tx.Exec(ctx, "DELETE FROM escalation_channel WHERE id=$1", id); err != nil {
		return nil, 0, err
	}
	return nil, 204, tx.Audit(ctx, "user:"+user, "escalation_channel.delete", id, nil)
}
