package api

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/broadcast"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/tenancy"
)

type broadcastSubscription struct {
	ID        string     `json:"id"`
	Issuer    string     `json:"issuer"`
	Network   string     `json:"network"`
	ServiceID string     `json:"service_id"`
	KeyID     string     `json:"key_id"`
	Scheme    string     `json:"scheme"`
	Prefix    string     `json:"cosmos_prefix,omitempty"`
	PublicKey string     `json:"public_key"`
	Revoked   *time.Time `json:"revoked_at,omitempty"`
}

func (s *Server) subscribeBroadcast(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		broadcastSubscription
		Retired *time.Time `json:"retired_at,omitempty"`
	}
	if decodeBody(r, &in) != nil || in.Retired != nil || in.Revoked != nil {
		return nil, 0, bad("invalid subscription or inactive key")
	}
	p := in.broadcastSubscription
	if !broadcast.ValidIssuer(p.Issuer) || p.Issuer == s.broadcastIssuer(tx.OrgID()) || !broadcast.ValidNetwork(p.Network) || !uuidRe.MatchString(p.ServiceID) || !uuidRe.MatchString(p.KeyID) {
		return nil, 0, bad("invalid subscription or inactive key")
	}
	pub, err := hex.DecodeString(p.PublicKey)
	if err != nil || len(pub) != 33 {
		return nil, 0, bad("invalid public key")
	}
	switch {
	case p.Scheme == "adr36":
		_, err = broadcast.CosmosAddress(pub, p.Prefix)
	case p.Scheme == "eip712" && p.Prefix == "":
		_, err = broadcast.EthereumAddress(pub)
	default:
		return nil, 0, bad("invalid signing scheme or prefix")
	}
	if err != nil {
		return nil, 0, bad("invalid public key or prefix")
	}
	p.ServiceID = strings.ToLower(p.ServiceID)
	p.KeyID = strings.ToLower(p.KeyID)
	err = tx.QueryRow(ctx, `INSERT INTO broadcast_subscription(org_id,issuer,network,service_id,key_id,scheme,cosmos_prefix,public_key)
 SELECT org_id,$2,$3,id,$5,$6,$7,$8 FROM service WHERE org_id=$1 AND id=$4 AND archived_at IS NULL
 ON CONFLICT DO NOTHING RETURNING id::text`, tx.OrgID(), p.Issuer, p.Network, p.ServiceID, p.KeyID, p.Scheme, p.Prefix, pub).Scan(&p.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, conflict("unavailable service or existing subscription pin")
	}
	r.SetPathValue("id", p.ID)
	return p, 201, err
}

func (s *Server) listBroadcastSubscriptions(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT id::text,issuer,network,service_id::text,key_id::text,scheme,cosmos_prefix,encode(public_key,'hex'),revoked_at FROM broadcast_subscription WHERE org_id=$1 ORDER BY issuer,network,id`, tx.OrgID())
	if err != nil {
		return nil, 0, err
	}
	pins, err := pgx.CollectRows(rows, pgx.RowToStructByPos[broadcastSubscription])
	return pins, 200, err
}

func (s *Server) revokeBroadcastSubscription(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	tag, err := tx.Exec(ctx, `UPDATE broadcast_subscription SET revoked_at=coalesce(revoked_at,clock_timestamp()) WHERE org_id=$1 AND id::text=$2`, tx.OrgID(), r.PathValue("id"))
	if err == nil && tag.RowsAffected() == 0 {
		return nil, 0, notFound("subscription not found")
	}
	return nil, 204, err
}

func (s *Server) receiveBroadcast(w http.ResponseWriter, r *http.Request) {
	org, id := r.PathValue("org"), r.PathValue("id")
	var in struct {
		signedBroadcast
		History []signedBroadcast `json:"history"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 512<<10)
	if !uuidRe.MatchString(org) || !uuidRe.MatchString(id) || decodeBody(r, &in) != nil || len(in.History) > 50 {
		s.writeError(w, r, bad("invalid delivery"))
		return
	}
	live, err := broadcast.Parse(in.Payload)
	if err != nil {
		s.writeError(w, r, bad("invalid announcement"))
		return
	}
	ctx := r.Context()
	err = s.Store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		var service, key, scheme, prefix string
		var pub []byte
		err := tx.QueryRow(ctx, `SELECT service_id::text,key_id::text,scheme,cosmos_prefix,public_key FROM broadcast_subscription
 WHERE org_id=$1 AND id=$2 AND issuer=$3 AND network=$4 AND revoked_at IS NULL FOR UPDATE`, org, id, live.Issuer, live.Network).Scan(&service, &key, &scheme, &prefix, &pub)
		if errors.Is(err, pgx.ErrNoRows) {
			return notFound("subscription not found")
		}
		if err != nil {
			return err
		}
		now := s.now().Unix()
		for i, envelope := range append(in.History, in.signedBroadcast) {
			a, err := broadcast.Parse(envelope.Payload)
			if err != nil || a.Issuer != live.Issuer || a.Network != live.Network || a.IncidentID != live.IncidentID || a.Sequence != live.Sequence-int64(len(in.History)-i) {
				return bad("invalid delivery history")
			}
			if envelope.KeyID != key || verifyBroadcastSignature(a, scheme, prefix, pub, envelope.Signature) != nil {
				return apiError{403, "untrusted signature"}
			}
			// Only the final event may page. Its signed hash chain authenticates expired predecessors.
			historical := i < len(in.History)
			at := now
			if historical {
				at = a.IssuedAt
			}
			added, err := recordBroadcast(ctx, tx, service, a, envelope, at)
			if err != nil {
				return err
			}
			if historical || !added {
				continue
			}
			action := "trigger"
			if a.Event == "resolved" {
				action = "resolve"
			}
			result, err := s.Engine.Ingest(ctx, tx, service, incident.AlertIn{
				Action: action, Source: "broadcast", DedupKey: a.Issuer + "/" + a.IncidentID,
				Title:    a.Service + " (" + a.Network + "): " + a.Summary,
				Severity: a.Severity, Summary: a.Summary, Payload: envelope.Payload,
			})
			if err != nil {
				return err
			}
			if result.Status == incident.StatusArchived {
				return apiError{409, archivedAlertMsg}
			}
		}
		return nil
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func recordBroadcast(ctx context.Context, tx tenancy.TenantTx, service string, a broadcast.Announcement, envelope signedBroadcast, at int64) (bool, error) {
	raw := []byte(envelope.Payload)
	var prior []byte
	err := tx.QueryRow(ctx, `SELECT payload FROM broadcast_receipt WHERE org_id=$1 AND issuer=$2 AND event_id=$3`, tx.OrgID(), a.Issuer, a.EventID).Scan(&prior)
	if err == nil {
		if !bytes.Equal(raw, prior) {
			return false, conflict("event_id already used")
		}
		return false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	var previous *broadcast.Announcement
	var target string
	err = tx.QueryRow(ctx, `SELECT payload,service_id::text FROM broadcast_receipt WHERE org_id=$1 AND issuer=$2 AND incident_id=$3 ORDER BY sequence DESC LIMIT 1`, tx.OrgID(), a.Issuer, a.IncidentID).Scan(&prior, &target)
	if err == nil {
		if target != service {
			return false, conflict("incident belongs to another service")
		}
		p, err := broadcast.Parse(prior)
		if err != nil {
			return false, err
		}
		previous = &p
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	// The webhook worker retries 5xx responses while missing deliveries catch up.
	if (previous == nil && a.Sequence > 1) || (previous != nil && previous.Event != "resolved" && a.Sequence > previous.Sequence+1) {
		return false, apiError{503, "missing predecessor"}
	}
	if err = a.CheckNext(previous, at); err != nil {
		return false, conflict(err.Error())
	}
	tag, err := tx.Exec(ctx, `INSERT INTO broadcast_receipt(org_id,issuer,event_id,incident_id,sequence,service_id,payload,key_id) VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`, tx.OrgID(), a.Issuer, a.EventID, a.IncidentID, a.Sequence, service, raw, envelope.KeyID)
	if err == nil && tag.RowsAffected() == 0 {
		return false, conflict("conflicting announcement")
	}
	return true, err
}
