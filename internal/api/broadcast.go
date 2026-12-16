package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/broadcast"
	"github.com/openduty/openduty/internal/tenancy"
)

type signedBroadcast struct {
	Payload   json.RawMessage `json:"payload"`
	KeyID     string          `json:"key_id"`
	Signature []byte          `json:"signature"`
}

func (s *Server) broadcastRoutes(mux *routeMux) {
	mux.HandleFunc("POST /api/v1/broadcasts", s.with(tenancy.ActionManage, s.publishBroadcast))
	mux.HandleFunc("POST /api/v1/broadcast-subscriptions", s.with(tenancy.ActionManageOwners, s.subscribeBroadcast))
	mux.HandleFunc("GET /api/v1/broadcast-subscriptions", s.with(tenancy.ActionManageOwners, s.listBroadcastSubscriptions))
	mux.HandleFunc("POST /api/v1/broadcast-subscriptions/{id}/revoke", s.with(tenancy.ActionManageOwners, s.revokeBroadcastSubscription))
	mux.HandleFunc("POST /api/v1/public/{org}/broadcast-subscriptions/{id}", s.receiveBroadcast)
	const feed = "GET /api/v1/public/{org}/broadcasts"
	mux.HandleFunc(feed, s.readBroadcast)
	mux.HandleFunc(feed+"/{id}", s.readBroadcast)
	mux.HandleFunc(feed+"/{id}/verify", s.readBroadcast)
}

func (s *Server) publishBroadcast(ctx context.Context, tx tenancy.TenantTx, user string, r *http.Request) (any, int, error) {
	if user == "" {
		return nil, 0, apiError{403, "publisher required"}
	}
	var in struct {
		Payload  json.RawMessage `json:"payload"`
		KeyID    string          `json:"key_id"`
		Reviewed bool            `json:"reviewed"`
	}
	if decodeBody(r, &in) != nil || !in.Reviewed || !uuidRe.MatchString(in.KeyID) {
		return nil, 0, bad("reviewed payload and key_id required")
	}
	in.KeyID = strings.ToLower(in.KeyID)
	a, err := broadcast.Parse(in.Payload)
	org := strings.ToLower(tx.OrgID())
	if err != nil || !uuidRe.MatchString(org) || a.Issuer != s.broadcastIssuer(org) {
		return nil, 0, bad("invalid public payload or issuer")
	}
	// Serialize the tenant feed through commit so a poll cannot skip a late commit.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('broadcast:'||$1::text,0))`, org); err != nil {
		return nil, 0, err
	}
	existing, err := loadBroadcast(ctx, tx, a.EventID)
	if err == nil {
		if existing.KeyID != in.KeyID || !bytes.Equal(existing.Payload, in.Payload) {
			return nil, 0, conflict("event_id already published")
		}
		return existing, 200, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, err
	}
	if _, err = a.PublicationBytes(); err != nil {
		return nil, 0, bad(err.Error())
	}
	var previous *broadcast.Announcement
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT payload FROM incident_broadcast WHERE org_id=$1 AND incident_id=$2 ORDER BY sequence DESC LIMIT 1`, org, a.IncidentID).Scan(&raw)
	if err == nil {
		p, err := broadcast.Parse(raw)
		if err != nil {
			return nil, 0, err
		}
		previous = &p
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, err
	}
	if err = a.CheckNext(previous, s.now().Unix()); err != nil {
		return nil, 0, conflict(err.Error())
	}
	sig, err := s.signBroadcast(ctx, tx, a, in.KeyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, notFound("active signing key not found")
	}
	if err != nil {
		return nil, 0, err
	}
	out := signedBroadcast{in.Payload, in.KeyID, sig}
	return out, 201, storeBroadcast(ctx, tx, a, out)
}

func storeBroadcast(ctx context.Context, tx tenancy.TenantTx, a broadcast.Announcement, out signedBroadcast) error {
	org := tx.OrgID()
	body, err := json.Marshal(out)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO incident_broadcast(org_id,position,event_id,incident_id,sequence,payload,key_id,signature)
 VALUES($1,(SELECT coalesce(max(position),0)+1 FROM incident_broadcast WHERE org_id=$1),$2,$3,$4,$5,$6,$7)`, org, a.EventID, a.IncidentID, a.Sequence, []byte(out.Payload), out.KeyID, out.Signature)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO notification(org_id,purpose,kind,urgency,idempotency_key,send_after,subject,message)
 SELECT org_id,'lifecycle','webhook','low','broadcast:'||id||':'||$2::text,now(),id::text,$3
 FROM lifecycle_hook WHERE org_id=$1 AND broadcast_only`, org, a.EventID, string(body))
	return err
}

func loadBroadcast(ctx context.Context, tx tenancy.TenantTx, id string) (signedBroadcast, error) {
	var b signedBroadcast
	err := tx.QueryRow(ctx, `SELECT payload,key_id::text,signature FROM incident_broadcast WHERE org_id=$1 AND event_id=$2`, tx.OrgID(), id).Scan(&b.Payload, &b.KeyID, &b.Signature)
	return b, err
}

func (s *Server) readBroadcast(w http.ResponseWriter, r *http.Request) {
	org, id := r.PathValue("org"), r.PathValue("id")
	if !uuidRe.MatchString(org) || org != strings.ToLower(org) || id != "" && !uuidRe.MatchString(id) {
		httpErr(w, 404, "broadcast not found")
		return
	}
	ctx := r.Context()
	var out any
	err := s.Store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		if id == "" {
			var err error
			out, err = broadcastPage(ctx, tx, r)
			return err
		}
		b, err := loadBroadcast(ctx, tx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("broadcast not found")
		}
		if err != nil {
			return err
		}
		out = b
		if strings.HasSuffix(r.Pattern, "/verify") {
			a, err := broadcast.Parse(b.Payload)
			if err != nil {
				return err
			}
			valid := a.Issuer == s.broadcastIssuer(org) && s.verifyBroadcast(ctx, tx, a, b.KeyID, b.Signature) == nil
			now := s.now().Unix()
			out = map[string]bool{"valid": valid, "fresh": a.IssuedAt <= now && now < a.ExpiresAt}
		}
		return nil
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, 200, out)
}

func broadcastPage(ctx context.Context, tx tenancy.TenantTx, r *http.Request) (any, error) {
	q := r.URL.Query()
	var after int64
	limit := 50
	var err error
	if q.Has("after") {
		after, err = strconv.ParseInt(q.Get("after"), 10, 64)
		if err != nil || after < 0 {
			return nil, bad("invalid after")
		}
	}
	if q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return nil, bad("invalid limit")
		}
	}
	rows, err := tx.Query(ctx, `SELECT position,payload,key_id::text,signature FROM incident_broadcast WHERE org_id=$1 AND position>$2 ORDER BY position LIMIT $3`, tx.OrgID(), after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []signedBroadcast{}
	for rows.Next() {
		var b signedBroadcast
		if err := rows.Scan(&after, &b.Payload, &b.KeyID, &b.Signature); err != nil {
			return nil, err
		}
		events = append(events, b)
	}
	return map[string]any{"events": events, "next_after": after}, rows.Err()
}
