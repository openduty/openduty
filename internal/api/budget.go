package api

import (
	"net/http"
	"strconv"
)

func budgetResponse(w http.ResponseWriter, wait int, err error) bool {
	if err != nil {
		w.Header().Set("Retry-After", "1")
		httpErr(w, http.StatusServiceUnavailable, "temporarily unavailable")
		return false
	}
	if wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		httpErrCode(w, http.StatusTooManyRequests, "rate_limited", "too many requests, try again later")
		return false
	}
	return true
}

func (s *Server) allowIngest(w http.ResponseWriter, r *http.Request, org, svc string, cost int, recovery bool) bool {
	wait, err := s.Store.IngestBudget(r.Context(), org, svc, cost, recovery)
	return budgetResponse(w, wait, err)
}
