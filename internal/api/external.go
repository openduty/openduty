package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/tenancy"
)

// External (passive) checks. A script, cron job or function posts a result to the check; OpenDuty never runs
// anything. The token is per check and can only post results to that check.

func (s *Server) externalRoutes(mux *routeMux) {
	mux.HandleFunc("POST /api/v1/checks/{id}/result", s.handleExternalResult)
	mux.HandleFunc("GET /api/v1/checks/{id}/artifacts/{aid}", s.getCheckArtifact)
	mux.HandleFunc("POST /api/v1/checks/{id}/rotate-token", s.with(tenancy.ActionManage, s.rotateResultToken))
}

const maxExternalDetails = 4096

type externalIn struct {
	Status    string          `json:"status"`
	Message   string          `json:"message"`
	LatencyMS int             `json:"latency_ms"`
	Details   json.RawMessage `json:"details"`
	// Screenshot is a base64 PNG of at most 512 KiB, for a failing result (a browser journey's failed step).
	Screenshot string `json:"screenshot"`
}

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

func newResultToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return "odchk_" + hex.EncodeToString(b)
}

func (s *Server) handleExternalResult(w http.ResponseWriter, r *http.Request) {
	tok := bearer(r)
	if tok == "" {
		httpErr(w, http.StatusUnauthorized, "invalid token")
		return
	}
	org, checkID, ok, err := s.Store.ResolveResultToken(r.Context(), hashToken(tok))
	if err != nil {
		s.log().Error("resolve result token", "err", err)
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	// A token only ever speaks for its own check; a mismatch is indistinguishable from a bad token.
	if !ok || !strings.EqualFold(checkID, r.PathValue("id")) {
		httpErr(w, http.StatusUnauthorized, "invalid token")
		return
	}
	var in externalIn
	if !s.decode(w, r, &in) {
		return
	}
	status := strings.ToLower(strings.TrimSpace(in.Status))
	switch status {
	case checks.ExtOK, checks.ExtWarning, checks.ExtCritical:
	default:
		httpErr(w, http.StatusBadRequest, `status must be "ok", "warning" or "critical"`)
		return
	}
	if utf8.RuneCountInString(in.Message) > 500 {
		httpErr(w, http.StatusBadRequest, "message is at most 500 characters")
		return
	}
	if in.LatencyMS < 0 || in.LatencyMS > 10*60*1000 {
		httpErr(w, http.StatusBadRequest, "latency_ms must be between 0 and 600000")
		return
	}
	details := ""
	if len(in.Details) > 0 && string(in.Details) != "null" {
		var obj map[string]any
		if len(in.Details) > maxExternalDetails || json.Unmarshal(in.Details, &obj) != nil || obj == nil {
			httpErr(w, http.StatusBadRequest, "details must be a JSON object of at most 4096 bytes")
			return
		}
		details = string(in.Details)
	}
	var shot []byte
	if in.Screenshot != "" {
		var derr error
		if shot, derr = base64.StdEncoding.DecodeString(in.Screenshot); derr != nil || len(shot) > checks.MaxArtifactBytes || !bytes.HasPrefix(shot, pngMagic) {
			httpErr(w, http.StatusBadRequest, "screenshot must be a base64 PNG of at most 512 KiB")
			return
		}
	}
	var state string
	err = s.Store.InTenant(r.Context(), org, "", func(tx tenancy.TenantTx) error {
		var e error
		state, e = checks.RecordExternal(r.Context(), tx, s.Engine.Raiser(), checkID, checks.ExternalResult{Status: status, Message: in.Message, LatencyMS: in.LatencyMS, Details: details, Screenshot: shot})
		return e
	})
	switch {
	case errors.Is(err, checks.ErrTooFast):
		w.Header().Set("Retry-After", "1")
		httpErr(w, http.StatusTooManyRequests, err.Error())
	case err != nil:
		s.log().Error("record external result", "err", err)
		httpErr(w, http.StatusInternalServerError, "internal error")
	default:
		writeJSON(w, http.StatusOK, map[string]any{"state": state})
	}
}

// createExternalCheck handles kind "external": no target to probe, no agents, and a token that is shown once.
func (s *Server) createExternalCheck(ctx context.Context, tx tenancy.TenantTx, in checkIn) (any, int, error) {
	if len(in.AgentSelector) > 0 || len(in.Config) > 0 || (in.Secrets != nil && !in.Secrets.Empty()) {
		return nil, 0, bad("an external check is not run by agents: it takes no agent_selector, config or secrets")
	}
	if len(in.Target) > 200 || strings.ContainsAny(in.Target, "\r\n") {
		return nil, 0, bad("target is a short note on where results come from, at most 200 characters")
	}
	if in.Target == "" {
		in.Target = "external"
	}
	if in.IntervalSeconds == 0 {
		in.IntervalSeconds = 300
	}
	if in.IntervalSeconds < 30 || in.IntervalSeconds > 86400 {
		return nil, 0, bad("interval_seconds is how often you expect a result: between 30 and 86400")
	}
	tok := newResultToken()
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO check_def (org_id, service_id, name, kind, target, interval_seconds, timeout_seconds, result_token_hash)
	    VALUES ($1::uuid,$2::uuid,$3,'external',$4,$5,10,$6) RETURNING id::text`,
		tx.OrgID(), in.ServiceID, in.Name, in.Target, in.IntervalSeconds, hashToken(tok)).Scan(&id); err != nil {
		if q, ok := tenancy.AsQuotaError(err); ok {
			return nil, 0, q
		}
		return nil, 0, bad("could not create check (duplicate name or unknown service)")
	}
	if err := checks.EnsureExternalJob(ctx, tx); err != nil {
		return nil, 0, err
	}
	return map[string]any{"id": id, "result_token": tok, "result_url": s.BaseURL + "/api/v1/checks/" + id + "/result",
		"stale_after_seconds": 2 * in.IntervalSeconds}, http.StatusCreated, nil
}

func (s *Server) rotateResultToken(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	tok := newResultToken()
	tag, err := tx.Exec(ctx, `UPDATE check_def SET result_token_hash = $2, version = version + 1 WHERE id = $1::uuid AND kind = 'external'`, id, hashToken(tok))
	if err != nil {
		return nil, 0, bad("not a valid check id")
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("no such external check")
	}
	return map[string]any{"result_token": tok}, http.StatusOK, nil
}
