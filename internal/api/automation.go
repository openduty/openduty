package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
)

// Automation agents are named machine principals with their own tokens, for software that reads OpenDuty or acts on
// incidents. They are deliberately narrow:
//
//   - a token works only on the routes listed in agentRoutes, each of which names the scope it needs; every other
//     route, including everything that manages the organization, answers 403 whatever the scopes say;
//   - the role is viewer or responder, never admin or owner, and cannot be changed by the agent;
//   - the token belongs to one organization, expires, can be revoked on its own, and is rate limited;
//   - every call is written to the audit log as agent:<name>, and incident actions carry that actor on the timeline.
const (
	agentTokenPrefix = "odagt_"
	maxAgents        = 50
	maxReason        = 500
	maxNote          = 2000
)

// AgentScopes are the scopes a token can be granted.
var agentScopes = []string{"read", "ack", "snooze", "note", "resolve"}

// agentRoutes is the whole surface open to automation tokens: route pattern to the scope it requires.
var agentRoutes = map[string]string{
	"GET /api/v1/incidents":                "read",
	"GET /api/v1/incidents/{id}":           "read",
	"GET /api/v1/incidents/{id}/context":   "read",
	"GET /api/v1/proposals":                "read",
	"GET /api/v1/incidents/{id}/similar":   "read",
	"GET /api/v1/incidents/search":         "read",
	"GET /api/v1/incidents/{id}/related":   "read",
	"GET /api/v1/events":                   "read",
	"GET /api/v1/services":                 "read",
	"GET /api/v1/oncall":                   "read",
	"GET /api/v1/schedules":                "read",
	"GET /api/v1/changes":                  "read",
	"GET /api/v1/checks":                   "read",
	"GET /api/v1/checks/{id}/history":      "read",
	"GET /api/v1/slos":                     "read",
	"POST /api/v1/incidents/{id}/ack":      "ack",
	"POST /api/v1/incidents/{id}/snooze":   "snooze",
	"POST /api/v1/incidents/{id}/resolve":  "resolve",
	"POST /api/v1/incidents/{id}/notes":    "note",
	"POST /api/v1/incidents/{id}/evidence": "note",
}

type ctxKey int

const agentCtxKey ctxKey = 1

func agentFrom(ctx context.Context) *tenancy.AgentPrincipal {
	p, _ := ctx.Value(agentCtxKey).(*tenancy.AgentPrincipal)
	return p
}

// actorFor names who is acting: the agent when the call came with an automation token, otherwise the member.
func actorFor(r *http.Request, uid string) string {
	if p := agentFrom(r.Context()); p != nil {
		return "agent:" + p.Name
	}
	return "user:" + uid
}

// agentLimiter allows each agent a number of calls per minute. It is per process: with several replicas the
// effective limit is the number of replicas times the configured one.
type agentLimiter struct {
	mu sync.Mutex
	w  map[string]*agentWindow
}

type agentWindow struct {
	start time.Time
	n     int
}

// allow reports whether the agent may make a call now and, if not, how long until it may.
func (l *agentLimiter) allow(id string, perMinute int, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w == nil {
		l.w = map[string]*agentWindow{}
	}
	w := l.w[id]
	if w == nil || now.Sub(w.start) >= time.Minute {
		w = &agentWindow{start: now}
		l.w[id] = w
		if len(l.w) > 10000 { // forget agents that have been quiet
			for k, v := range l.w {
				if now.Sub(v.start) >= time.Minute {
					delete(l.w, k)
				}
			}
		}
	}
	if w.n >= perMinute {
		return false, time.Minute - now.Sub(w.start)
	}
	w.n++
	return true, 0
}

// agentGate resolves an automation token and applies organization, scope, role and rate limit. On refusal it has
// already written the answer and ok is false.
func (s *Server) agentGate(w http.ResponseWriter, r *http.Request, need tenancy.Action, token string) (p *tenancy.AgentPrincipal, ok bool) {
	ctx := r.Context()
	p, err := s.Store.ResolveAutomationToken(ctx, token)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return nil, false
	}
	if p == nil {
		httpErr(w, http.StatusUnauthorized, "invalid, expired or revoked token")
		return nil, false
	}
	if h := r.Header.Get("X-OpenDuty-Org"); h != "" && h != p.OrgID {
		httpErr(w, http.StatusForbidden, "this token belongs to another organization")
		return nil, false
	}
	scope := agentRoutes[r.Pattern]
	switch {
	case scope == "":
		httpErr(w, http.StatusForbidden, "this endpoint is not available to automation tokens")
		return nil, false
	case !p.HasScope(scope):
		httpErr(w, http.StatusForbidden, "this token does not have the "+scope+" scope")
		return nil, false
	case !tenancy.Can(tenancy.Role(p.Role), need):
		httpErr(w, http.StatusForbidden, "forbidden")
		return nil, false
	}
	if ok, wait := s.agentRL.allow(p.ID, p.RatePerMinute, time.Now()); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		httpErr(w, http.StatusTooManyRequests, "rate limit reached for this token")
		return nil, false
	}
	return p, true
}

// withAgent runs a handler for an automation token, in the agent's organization, and audits the call.
func (s *Server) withAgent(w http.ResponseWriter, r *http.Request, need tenancy.Action, fn handler, token string) {
	ctx := r.Context()
	p, ok := s.agentGate(w, r, need, token)
	if !ok {
		return
	}
	r = r.WithContext(context.WithValue(ctx, agentCtxKey, p))
	var out any
	status := http.StatusOK
	var err error
	err = s.Store.InTenant(ctx, p.OrgID, "", func(tx tenancy.TenantTx) error {
		out, status, err = fn(r.Context(), tx, "", r)
		if err != nil {
			return err
		}
		// Reads are audited as well: who looked at what is part of the record for a machine principal.
		return tx.Audit(ctx, "agent:"+p.Name, r.Pattern, r.PathValue("id"), map[string]any{"status": status, "agent_id": p.ID})
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, status, out)
}

// ---- administration (members who can manage the organization) ----

func (s *Server) automationRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/automation-agents", s.with(tenancy.ActionManage, s.listAutomation))
	mux.HandleFunc("POST /api/v1/automation-agents", s.with(tenancy.ActionManage, s.createAgent))
	mux.HandleFunc("POST /api/v1/automation-agents/{id}/rotate", s.with(tenancy.ActionManage, s.rotateAgent))
	mux.HandleFunc("DELETE /api/v1/automation-agents/{id}", s.with(tenancy.ActionManage, s.revokeAutomation))
	mux.HandleFunc("POST /api/v1/incidents/{id}/notes", s.with(tenancy.ActionRespond, s.addIncidentNote))
}

var agentNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

func newAgentToken() (token, hint string) {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	token = agentTokenPrefix + hex.EncodeToString(b)
	return token, token[:len(agentTokenPrefix)+4] + "…" + token[len(token)-4:]
}

type agentOut struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Role          string     `json:"role"`
	Scopes        []string   `json:"scopes"`
	TokenHint     string     `json:"token_hint"`
	ExpiresAt     *time.Time `json:"expires_at"`
	RevokedAt     *time.Time `json:"revoked_at"`
	RatePerMinute int        `json:"rate_per_minute"`
	CreatedAt     time.Time  `json:"created_at"`
	LastUsedAt    *time.Time `json:"last_used_at"`
}

func (s *Server) listAutomation(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, name, role, scopes, token_hint, expires_at, revoked_at, rate_per_minute, created_at, last_used_at
	    FROM automation_agent ORDER BY revoked_at IS NOT NULL, name`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []agentOut{}
	for rows.Next() {
		var a agentOut
		if err := rows.Scan(&a.ID, &a.Name, &a.Role, &a.Scopes, &a.TokenHint, &a.ExpiresAt, &a.RevokedAt, &a.RatePerMinute, &a.CreatedAt, &a.LastUsedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, a)
	}
	return map[string]any{"agents": out, "scopes": agentScopes}, http.StatusOK, rows.Err()
}

func (s *Server) createAgent(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in struct {
		Name          string   `json:"name"`
		Role          string   `json:"role"`
		Scopes        []string `json:"scopes"`
		ExpiresInDays *int     `json:"expires_in_days"`
		RatePerMinute *int     `json:"rate_per_minute"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("invalid body")
	}
	if !agentNameRe.MatchString(in.Name) {
		return nil, 0, bad("name must be 1 to 40 lowercase letters, digits or hyphens, starting with a letter or digit")
	}
	if in.Role != "viewer" && in.Role != "responder" {
		return nil, 0, bad("role must be viewer or responder: an automation agent is never an administrator or owner")
	}
	if len(in.Scopes) == 0 {
		return nil, 0, bad("scopes is required: choose from " + strings.Join(agentScopes, ", "))
	}
	seen := map[string]bool{}
	for _, sc := range in.Scopes {
		ok := false
		for _, a := range agentScopes {
			ok = ok || a == sc
		}
		if !ok {
			return nil, 0, bad("unknown scope " + strconv.Quote(sc) + "; choose from " + strings.Join(agentScopes, ", "))
		}
		if seen[sc] {
			return nil, 0, bad("scope " + sc + " is listed twice")
		}
		seen[sc] = true
		if sc != "read" && in.Role != "responder" {
			return nil, 0, bad("the " + sc + " scope needs the responder role")
		}
	}
	days := 90
	if in.ExpiresInDays != nil {
		days = *in.ExpiresInDays
		if days < 0 || days > 365 {
			return nil, 0, bad("expires_in_days must be 1 to 365, or 0 for a token that never expires")
		}
	}
	rate := 60
	if in.RatePerMinute != nil {
		rate = *in.RatePerMinute
		if rate < 1 || rate > 600 {
			return nil, 0, bad("rate_per_minute must be 1 to 600")
		}
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM automation_agent WHERE revoked_at IS NULL`).Scan(&n); err != nil {
		return nil, 0, err
	}
	if n >= maxAgents {
		return nil, 0, bad("an organization can have at most 50 active automation agents")
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM automation_agent WHERE name = $1)`, in.Name).Scan(&exists); err != nil {
		return nil, 0, err
	}
	if exists {
		return nil, 0, conflict("an automation agent with that name already exists")
	}
	token, hint := newAgentToken()
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO automation_agent (org_id, name, role, scopes, token_hash, token_hint, expires_at, rate_per_minute, created_by)
	    VALUES ($1::uuid, $2, $3, $4, $5, $6, CASE WHEN $7::int = 0 THEN NULL ELSE now() + make_interval(days => $7::int) END, $8, nullif($9,'')::uuid)
	    RETURNING id::text`, tx.OrgID(), in.Name, in.Role, in.Scopes, tenancy.HashAutomationToken(token), hint, days, rate, userID).Scan(&id); err != nil {
		return nil, 0, err
	}
	if err := tx.Audit(ctx, "user:"+userID, "automation_agent.create", id, map[string]any{"name": in.Name, "role": in.Role, "scopes": in.Scopes, "expires_in_days": days}); err != nil {
		return nil, 0, err
	}
	// The token is shown once and is not stored: only its hash is.
	return map[string]any{"id": id, "name": in.Name, "token": token}, http.StatusCreated, nil
}

func (s *Server) rotateAgent(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	token, hint := newAgentToken()
	var name string
	err := tx.QueryRow(ctx, `UPDATE automation_agent SET token_hash = $2, token_hint = $3 WHERE id = $1::uuid AND revoked_at IS NULL RETURNING name`,
		r.PathValue("id"), tenancy.HashAutomationToken(token), hint).Scan(&name)
	if err != nil {
		return nil, 0, notFound("automation agent not found")
	}
	if err := tx.Audit(ctx, "user:"+userID, "automation_agent.rotate", r.PathValue("id"), map[string]any{"name": name}); err != nil {
		return nil, 0, err
	}
	return map[string]any{"id": r.PathValue("id"), "name": name, "token": token}, http.StatusOK, nil
}

func (s *Server) revokeAutomation(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var name string
	err := tx.QueryRow(ctx, `UPDATE automation_agent SET revoked_at = now() WHERE id = $1::uuid AND revoked_at IS NULL RETURNING name`, r.PathValue("id")).Scan(&name)
	if err != nil {
		return nil, 0, notFound("automation agent not found")
	}
	if err := tx.Audit(ctx, "user:"+userID, "automation_agent.revoke", r.PathValue("id"), map[string]any{"name": name}); err != nil {
		return nil, 0, err
	}
	return map[string]any{"status": "revoked"}, http.StatusOK, nil
}

// addIncidentNote adds a note to an incident's timeline, as the member or the agent that wrote it.
func (s *Server) addIncidentNote(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	var in struct {
		Text string `json:"text"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("text is required")
	}
	text := strings.TrimSpace(in.Text)
	if text == "" || len([]rune(text)) > maxNote {
		return nil, 0, bad("text is required, up to 2000 characters")
	}
	var one int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM incident WHERE id = $1::uuid`, r.PathValue("id")).Scan(&one); err != nil {
		return nil, 0, notFound("incident not found")
	}
	if agentFrom(r.Context()) != nil {
		if held, err := needsApproval(ctx, tx, "note"); err != nil {
			return nil, 0, err
		} else if held {
			out, err := s.holdForApproval(ctx, tx, r, "note", r.PathValue("id"), "add a note", map[string]any{"text": text})
			return out, http.StatusAccepted, err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, detail_json) VALUES ($1::uuid, $2::uuid, 'note', $3, $4::jsonb)`,
		tx.OrgID(), r.PathValue("id"), actorFor(r, uid), noteJSON(text)); err != nil {
		return nil, 0, err
	}
	return map[string]string{"status": "added"}, http.StatusCreated, nil
}
