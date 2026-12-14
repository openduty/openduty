package investigator

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Server receives OpenDuty's signed investigation requests (the investigator hook) and runs them in the
// background. It answers 202 at once; the findings are posted to the incident when they are ready.
type Server struct {
	Secret    string            // shared with OpenDuty (OPENDUTY_INVESTIGATOR_SECRET)
	Base      string            // OpenDuty's address, used when the request carries none that is trusted
	OrgTokens map[string]string // organization id -> automation token with read and note scopes; the opt-in
	Runner    *Runner
	Max       int // investigations at once; 4 when zero
	Now       func() time.Time
	Ctx       context.Context // ends running investigations at shutdown
	Client    *http.Client

	mu      sync.Mutex
	running int
	recent  map[string]time.Time
	wg      sync.WaitGroup
}

const maxRequest = 64 << 10

type request struct {
	Incident struct {
		ID string `json:"id"`
	} `json:"incident"`
	OrgID         string `json:"org_id"`
	BudgetSeconds int    `json:"budget_seconds"`
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /investigate", s.investigate)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	return mux
}

// Wait blocks until running investigations finish (for tests and shutdown).
func (s *Server) Wait() { s.wg.Wait() }

func (s *Server) verify(r *http.Request, body []byte) bool {
	ts, sig := r.Header.Get("X-OpenDuty-Timestamp"), strings.TrimPrefix(r.Header.Get("X-OpenDuty-Signature"), "sha256=")
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || s.Secret == "" {
		return false
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	if d := now().Unix() - n; d > 300 || d < -300 {
		return false
	}
	m := hmac.New(sha256.New, []byte(s.Secret))
	m.Write([]byte(ts + "." + string(body)))
	want := hex.EncodeToString(m.Sum(nil))
	return hmac.Equal([]byte(want), []byte(sig))
}

func (s *Server) investigate(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequest+1))
	if err != nil || len(body) > maxRequest {
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	if !s.verify(r, body) {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	var req request
	if json.Unmarshal(body, &req) != nil || !uuidRE.MatchString(req.Incident.ID) {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	tok := s.OrgTokens[req.OrgID]
	if tok == "" {
		// This organization has not opted in: it has not given this investigator a token.
		w.WriteHeader(http.StatusNoContent)
		return
	}
	max := s.Max
	if max <= 0 {
		max = 4
	}
	s.mu.Lock()
	now := time.Now()
	if s.recent == nil {
		s.recent = map[string]time.Time{}
	}
	for k, t := range s.recent {
		if now.Sub(t) > 15*time.Minute {
			delete(s.recent, k)
		}
	}
	if _, dup := s.recent[req.Incident.ID]; dup {
		s.mu.Unlock()
		w.WriteHeader(http.StatusAccepted) // one investigation per incident
		return
	}
	if s.running >= max {
		s.mu.Unlock()
		w.Header().Set("Retry-After", "30")
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	s.running++
	s.recent[req.Incident.ID] = now
	s.wg.Add(1)
	s.mu.Unlock()

	w.WriteHeader(http.StatusAccepted)
	ctx := s.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			s.running--
			s.mu.Unlock()
		}()
		d := Duty{Base: s.Base, Token: tok, Client: s.Client}
		if err := s.Runner.Investigate(ctx, d, req.Incident.ID, time.Duration(req.BudgetSeconds)*time.Second); err != nil && s.Runner.Log != nil {
			s.Runner.Log("investigation of %s failed: %v", req.Incident.ID, err)
		}
	}()
}
