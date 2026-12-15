package api

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/redact"
	"github.com/openduty/openduty/internal/tenancy"
)

const minBridgeSecretBytes = 32

var emailDomain = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
var emailAlias = regexp.MustCompile(`(?i)odmail-[a-f0-9]{48}`)

func (s *Server) validEmailDomain() bool {
	return len(s.EmailDomain) <= 198 && emailDomain.MatchString(s.EmailDomain)
}

func (s *Server) serviceEmailAddress(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var hash []byte
	var address string
	if r.Method == http.MethodPost {
		if len(s.EmailBridgeSecret) < minBridgeSecretBytes || !s.validEmailDomain() {
			return nil, 0, apiError{503, "inbound email disabled"}
		}
		address = newToken("odmail-") + "@" + s.EmailDomain
		hash = hashToken(address)
	}
	tag, err := tx.Exec(ctx, `UPDATE service SET email_address_hash=$2 WHERE id=$1::uuid`, r.PathValue("id"), hash)
	if err != nil {
		return nil, 0, tokenQueryError(err)
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("service not found")
	}
	if address == "" {
		return map[string]string{"status": "revoked"}, 200, nil
	}
	return map[string]string{"address": address}, 201, nil
}

func (s *Server) handleInboundEmail(w http.ResponseWriter, r *http.Request) {
	if len(s.EmailBridgeSecret) < minBridgeSecretBytes || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.EmailBridgeSecret)) != 1 {
		httpErr(w, 401, "invalid bridge credentials")
		return
	}
	if !s.validEmailDomain() {
		httpErr(w, 503, "inbound email disabled")
		return
	}
	var msg struct {
		Recipient string `json:"recipient"`
		ID        string `json:"delivery_id"`
		Subject   string `json:"subject"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, min(s.maxBody(), 16<<10)))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		httpErr(w, 413, "message too large")
		return
	}
	if err != nil || json.Unmarshal(body, &msg) != nil || len(msg.ID) > 256 || strings.TrimSpace(msg.ID) == "" ||
		len(msg.Subject) > 1024 || strings.TrimSpace(msg.Subject) == "" || strings.ContainsAny(msg.Subject+msg.ID, "\x00\r\n") {
		httpErr(w, 400, "invalid email")
		return
	}
	local, domain, _ := strings.Cut(msg.Recipient, "@")
	if len(domain) != len(s.EmailDomain) || !strings.EqualFold(domain, s.EmailDomain) || local == "" || emailAlias.FindString(local) != local {
		httpErr(w, 400, "invalid recipient")
		return
	}
	ctx := r.Context()
	hash := hashToken(strings.ToLower(local) + "@" + s.EmailDomain)
	org, svc, err := s.Store.ResolveEmailAddress(ctx, hash)
	if errors.Is(err, pgx.ErrNoRows) {
		httpErr(w, 400, "invalid recipient")
		return
	}
	if err != nil {
		httpErr(w, 500, "internal error")
		return
	}
	if !s.allowIngest(w, r, org, svc, 1, false) {
		return
	}
	key := hex.EncodeToString(hashToken(svc + ":" + msg.ID))
	subject := strings.ReplaceAll(msg.Subject, s.EmailBridgeSecret, redact.Mask)
	summary := redact.String(emailAlias.ReplaceAllString(subject, redact.Mask))
	err = s.Store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		// Serialize retries with each other and with address rotation.
		tag, err := tx.Exec(ctx, `SELECT 1 FROM service WHERE id=$1 AND email_address_hash=$2 FOR NO KEY UPDATE`, svc, hash)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return bad("invalid recipient")
		}
		var seen bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM alert WHERE org_id=$1 AND source='email' AND dedup_key=$2)`, org, key).Scan(&seen); err != nil || seen {
			return err
		}
		res, err := s.Engine.Ingest(ctx, tx, svc, incident.AlertIn{Action: "trigger", Source: "email", DedupKey: key, Summary: summary, Severity: "critical", Urgency: "high"})
		if err == nil && res.Status == incident.StatusArchived {
			return apiError{409, archivedAlertMsg}
		}
		return err
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, 202, map[string]string{"status": "accepted"})
}
