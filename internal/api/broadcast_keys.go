package api

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	secp "github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/broadcast"
	"github.com/openduty/openduty/internal/sealed"
	"github.com/openduty/openduty/internal/tenancy"
)

type broadcastKey struct {
	ID        string     `json:"key_id"`
	Issuer    string     `json:"issuer"`
	Scheme    string     `json:"scheme"`
	Prefix    string     `json:"cosmos_prefix,omitempty"`
	PublicKey string     `json:"public_key"`
	Created   time.Time  `json:"created_at"`
	Retired   *time.Time `json:"retired_at,omitempty"`
	Revoked   *time.Time `json:"revoked_at,omitempty"`
}

func (k broadcastKey) purpose() string {
	return strings.Join([]string{"broadcast/v1", k.ID, k.Issuer, k.Scheme, k.Prefix, k.PublicKey}, "\x00")
}

func (s *Server) broadcastIssuer(org string) string {
	id, err := uuid.Parse(org)
	if err != nil {
		return ""
	}
	return strings.TrimRight(s.BaseURL, "/") + "/" + id.String()
}

func (s *Server) broadcastIssuerOrg(issuer string) (string, error) {
	id, err := uuid.Parse(issuer[strings.LastIndexByte(issuer, '/')+1:])
	if err != nil || !broadcast.ValidIssuer(issuer) || issuer != s.broadcastIssuer(id.String()) {
		return "", notFound("unknown issuer")
	}
	return id.String(), nil
}

func (s *Server) discoverBroadcastKeys(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	issuer := r.URL.Query().Get("issuer")
	org, err := s.broadcastIssuerOrg(issuer)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	var keys []broadcastKey
	err = s.Store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id::text,issuer,scheme,cosmos_prefix,encode(public_key,'hex'),created_at,retired_at,revoked_at
        FROM broadcast_key WHERE issuer=$1 ORDER BY created_at,id`, issuer)
		if err != nil {
			return err
		}
		keys, err = pgx.CollectRows(rows, pgx.RowToStructByPos[broadcastKey])
		if err == nil && len(keys) == 0 {
			return notFound("unknown issuer")
		}
		return err
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"issuer": issuer, "keys": keys})
}

func (s *Server) createBroadcastKey(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	k := broadcastKey{ID: uuid.NewString(), Issuer: s.broadcastIssuer(tx.OrgID())}
	if len(s.BroadcastSecret) == 0 || !broadcast.ValidIssuer(k.Issuer) {
		return nil, 0, apiError{503, "configure a stable signing secret and HTTPS base URL"}
	}
	if old := r.PathValue("id"); old != "" {
		err := tx.QueryRow(ctx, `UPDATE broadcast_key SET sealed_key=NULL, retired_at=clock_timestamp()
        WHERE id::text=$1 AND issuer=$2 AND sealed_key IS NOT NULL RETURNING scheme,cosmos_prefix`, old, k.Issuer).Scan(&k.Scheme, &k.Prefix)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, 0, notFound("active key not found")
		}
		if err != nil {
			return nil, 0, err
		}
	} else {
		var in struct {
			Scheme string `json:"scheme"`
			Prefix string `json:"cosmos_prefix"`
		}
		if decodeBody(r, &in) != nil || (in.Scheme != "adr36" && (in.Scheme != "eip712" || in.Prefix != "")) {
			return nil, 0, bad("invalid signing scheme or prefix")
		}
		k.Scheme, k.Prefix = in.Scheme, in.Prefix
	}
	key, err := secp.GeneratePrivateKey()
	if err != nil {
		return nil, 0, err
	}
	defer key.Zero()
	pub := key.PubKey().SerializeCompressed()
	if k.Scheme == "adr36" {
		if _, err := broadcast.CosmosAddress(pub, k.Prefix); err != nil {
			return nil, 0, bad("invalid Cosmos prefix")
		}
	}
	k.PublicKey = hex.EncodeToString(pub)
	raw := key.Serialize()
	defer clear(raw)
	ciphertext, err := sealed.Seal(sealed.Key(s.BroadcastSecret), k.purpose(), raw, 0, s.now())
	if err != nil {
		return nil, 0, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO broadcast_key(id,org_id,issuer,scheme,cosmos_prefix,public_key,sealed_key)
        VALUES ($1,app_org_id(),$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING RETURNING created_at`, k.ID, k.Issuer, k.Scheme, k.Prefix, pub, ciphertext).Scan(&k.Created)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, apiError{409, "rotate the existing signing key"}
	}
	if err != nil {
		return nil, 0, err
	}
	return k, 201, nil
}

func (s *Server) revokeBroadcastKey(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	tag, err := tx.Exec(ctx, `UPDATE broadcast_key SET sealed_key=NULL,revoked_at=clock_timestamp()
        WHERE id::text=$1 AND revoked_at IS NULL`, r.PathValue("id"))
	if err != nil {
		return nil, 0, err
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("key not found")
	}
	return map[string]string{"status": "revoked"}, 200, nil
}

func (s *Server) signBroadcast(ctx context.Context, tx tenancy.TenantTx, a broadcast.Announcement, keyID string) ([]byte, error) {
	k := broadcastKey{ID: keyID, Issuer: a.Issuer}
	if a.Issuer != s.broadcastIssuer(tx.OrgID()) {
		return nil, errors.New("wrong signing issuer")
	}
	var ciphertext []byte
	err := tx.QueryRow(ctx, `SELECT scheme,cosmos_prefix,encode(public_key,'hex'),sealed_key FROM broadcast_key
        WHERE id::text=$1 AND issuer=$2 AND sealed_key IS NOT NULL FOR SHARE`, keyID, a.Issuer).Scan(&k.Scheme, &k.Prefix, &k.PublicKey, &ciphertext)
	if err != nil {
		return nil, err
	}
	raw, err := sealed.Open(sealed.Key(s.BroadcastSecret), k.purpose(), ciphertext, s.now())
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	var sig []byte
	if k.Scheme == "adr36" {
		sig, err = broadcast.SignADR36(a, raw, k.Prefix)
	} else {
		sig, err = broadcast.SignEIP712(a, raw)
	}
	if err != nil {
		return nil, err
	}
	if err = tx.Audit(ctx, "system", "broadcast.sign", keyID, map[string]string{"event_id": a.EventID}); err != nil {
		return nil, err
	}
	return sig, nil
}

func (s *Server) verifyBroadcast(ctx context.Context, tx tenancy.TenantTx, a broadcast.Announcement, keyID string, signature []byte) error {
	var scheme, prefix string
	var pub []byte
	err := tx.QueryRow(ctx, `SELECT scheme,cosmos_prefix,public_key FROM broadcast_key
        WHERE id::text=$1 AND issuer=$2 AND revoked_at IS NULL FOR SHARE`, keyID, a.Issuer).Scan(&scheme, &prefix, &pub)
	if err != nil {
		return err
	}
	return verifyBroadcastSignature(a, scheme, prefix, pub, signature)
}

func verifyBroadcastSignature(a broadcast.Announcement, scheme, prefix string, pub, signature []byte) error {
	if scheme == "adr36" {
		addr, err := broadcast.CosmosAddress(pub, prefix)
		if err != nil {
			return err
		}
		return broadcast.VerifyADR36(a, addr, pub, signature)
	}
	addr, err := broadcast.EthereumAddress(pub)
	if err != nil {
		return err
	}
	return broadcast.VerifyEIP712(a, addr, signature)
}
