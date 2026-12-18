package api

import (
	"net/http"
	"net/url"
	"time"

	"github.com/openduty/openduty/internal/check"
	"github.com/openduty/openduty/internal/probe"
)

func (s *Server) validatorLookup(w http.ResponseWriter, r *http.Request) {
	q, parseErr := url.ParseQuery(r.URL.RawQuery)
	kind := map[string]string{"celestia": "celestia_validator", "cosmoshub-4": "cosmos_validator"}[q.Get("chain")]
	address := q.Get("address")
	if _, _, err := check.ValidatorAddress(kind, address); err != nil || parseErr != nil || len(q) != 2 || len(q["chain"]) != 1 || len(q["address"]) != 1 {
		httpErr(w, 400, "expected chain celestia or cosmoshub-4 and a consensus address")
		return
	}
	if ok, _ := s.agentRL.allow("public-validator", 60, time.Now()); !ok {
		httpErr(w, 429, "lookup limit reached")
		return
	}
	result := probe.Run(r.Context(), probe.Spec{Kind: kind, Target: address, Public: true, Timeout: 8 * time.Second})
	status := 200
	if result.Detail["observation_error"] == true {
		status = 503
	}
	writeJSON(w, status, map[string]any{"ok": result.OK, "error": result.Error, "detail": result.Detail})
}
