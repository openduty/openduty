package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/tenancy"
)

// Approvals for automation agents. An action that silences a pager can be held as a proposal: the agent says what it
// wants and why, a responder sees the agent, the reason and the exact action, and approves or rejects it. Which
// actions are held is a per-organization policy. Agents cannot decide proposals (the routes are not on their
// allow-list), and a proposal that nobody decides lapses after a day.
const (
	proposalTTL        = 24 * time.Hour
	maxPendingPerAgent = 20
)

var defaultApproval = []string{"snooze", "resolve"}

func (s *Server) proposalRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/proposals", s.with(tenancy.ActionRead, s.listProposals))
	mux.HandleFunc("POST /api/v1/proposals/{id}/approve", s.with(tenancy.ActionRespond, s.decideProposal(true)))
	mux.HandleFunc("POST /api/v1/proposals/{id}/reject", s.with(tenancy.ActionRespond, s.decideProposal(false)))
	mux.HandleFunc("GET /api/v1/automation-policy", s.with(tenancy.ActionManage, s.getAutomationPolicy))
	mux.HandleFunc("PUT /api/v1/automation-policy", s.with(tenancy.ActionManage, s.putAutomationPolicy))
}

// needsApproval reports whether the organization holds this action by an agent for a responder's decision.
func needsApproval(ctx context.Context, tx tenancy.TenantTx, action string) (bool, error) {
	req := defaultApproval
	err := tx.QueryRow(ctx, `SELECT require_approval FROM automation_policy`).Scan(&req)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	for _, a := range req {
		if a == action {
			return true, nil
		}
	}
	return false, nil
}

// holdForApproval records an agent's request instead of acting on it. It returns the answer to give the agent.
func (s *Server) holdForApproval(ctx context.Context, tx tenancy.TenantTx, r *http.Request, action, incidentID, reason string, params map[string]any) (any, error) {
	p := agentFrom(r.Context())
	var state string
	if err := tx.QueryRow(ctx, `SELECT state FROM incident WHERE id = $1::uuid`, incidentID).Scan(&state); err != nil {
		return nil, notFound("incident not found")
	}
	if state != "triggered" && state != "acknowledged" {
		return nil, conflict("the incident is " + state)
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_proposal WHERE agent_id = $1::uuid AND state = 'pending' AND expires_at > now()`, p.ID).Scan(&n); err != nil {
		return nil, err
	}
	if n >= maxPendingPerAgent {
		return nil, conflict("this agent already has 20 proposals waiting for a decision")
	}
	var dup bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_proposal WHERE incident_id = $1::uuid AND action = $2 AND state = 'pending' AND expires_at > now())`,
		incidentID, action).Scan(&dup); err != nil {
		return nil, err
	}
	if dup {
		return nil, conflict("a proposal to " + action + " this incident is already waiting for a decision")
	}
	pj, _ := json.Marshal(params)
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO agent_proposal (org_id, agent_id, agent_name, incident_id, action, params_json, reason, expires_at)
	    VALUES ($1::uuid, $2::uuid, $3, $4::uuid, $5, $6::jsonb, $7, now() + make_interval(secs => $8::float8)) RETURNING id::text`,
		tx.OrgID(), p.ID, p.Name, incidentID, action, pj, reason, proposalTTL.Seconds()).Scan(&id); err != nil {
		return nil, err
	}
	detail, _ := json.Marshal(map[string]any{"proposal_id": id, "action": action, "reason": reason, "params": params})
	if _, err := tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, detail_json) VALUES ($1::uuid, $2::uuid, 'agent_proposal', $3, $4::jsonb)`,
		tx.OrgID(), incidentID, "agent:"+p.Name, detail); err != nil {
		return nil, err
	}
	return map[string]any{"status": "pending_approval", "proposal_id": id,
		"message": "A responder must approve this before it takes effect. Nothing has changed yet. Read GET /api/v1/proposals to see the decision."}, nil
}

type proposalOut struct {
	ID           string          `json:"id"`
	Agent        string          `json:"agent"`
	IncidentID   string          `json:"incident_id"`
	IncidentName string          `json:"incident_title"`
	Action       string          `json:"action"`
	Params       json.RawMessage `json:"params"`
	Reason       string          `json:"reason"`
	State        string          `json:"state"`
	CreatedAt    time.Time       `json:"created_at"`
	ExpiresAt    time.Time       `json:"expires_at"`
	DecidedAt    *time.Time      `json:"decided_at"`
	DecisionNote *string         `json:"decision_note"`
}

// The state a reader sees: a proposal nobody decided in time reads as expired.
const proposalCols = `p.id::text, p.agent_name, p.incident_id::text, i.title, p.action, p.params_json, p.reason,
	CASE WHEN p.state = 'pending' AND p.expires_at <= now() THEN 'expired' ELSE p.state END, p.created_at, p.expires_at, p.decided_at, p.decision_note`

func scanProposal(row pgx.Row) (o proposalOut, err error) {
	err = row.Scan(&o.ID, &o.Agent, &o.IncidentID, &o.IncidentName, &o.Action, &o.Params, &o.Reason, &o.State, &o.CreatedAt, &o.ExpiresAt, &o.DecidedAt, &o.DecisionNote)
	return
}

func (s *Server) listProposals(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	q := r.URL.Query()
	state, incident := q.Get("state"), q.Get("incident_id")
	switch state {
	case "", "pending", "approved", "rejected", "expired", "obsolete":
	default:
		return nil, 0, bad("state must be pending, approved, rejected, expired or obsolete")
	}
	if incident != "" && !uuidRe.MatchString(incident) {
		return nil, 0, bad("incident_id is not valid")
	}
	own := ""
	if p := agentFrom(r.Context()); p != nil { // an agent sees only its own proposals
		own = p.ID
	}
	rows, err := tx.Query(ctx, `SELECT `+proposalCols+` FROM agent_proposal p JOIN incident i ON i.org_id = p.org_id AND i.id = p.incident_id
	    WHERE ($1 = '' OR (CASE WHEN p.state = 'pending' AND p.expires_at <= now() THEN 'expired' ELSE p.state END) = $1)
	      AND ($2 = '' OR p.incident_id = $2::uuid) AND ($3 = '' OR p.agent_id = $3::uuid)
	    ORDER BY p.created_at DESC LIMIT 100`, state, incident, own)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []proposalOut{}
	for rows.Next() {
		o, err := scanProposal(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, o)
	}
	return map[string]any{"proposals": out}, http.StatusOK, rows.Err()
}

func (s *Server) decideProposal(approve bool) handler {
	return func(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
		id := r.PathValue("id")
		if !uuidRe.MatchString(id) {
			return nil, 0, bad("invalid proposal id")
		}
		var in struct {
			Note string `json:"note"`
		}
		_ = decodeBody(r, &in) // optional
		note := strings.TrimSpace(in.Note)
		if len([]rune(note)) > maxReason {
			return nil, 0, bad("note is up to 500 characters")
		}
		var agent, incidentID, action, reason, state string
		var params json.RawMessage
		var expired bool
		err := tx.QueryRow(ctx, `SELECT agent_name, incident_id::text, action, reason, state, params_json, expires_at <= now() FROM agent_proposal WHERE id = $1::uuid FOR UPDATE`, id).
			Scan(&agent, &incidentID, &action, &reason, &state, &params, &expired)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, 0, notFound("proposal not found")
		}
		if err != nil {
			return nil, 0, err
		}
		if state != "pending" {
			return nil, 0, conflict("this proposal was already " + state)
		}
		if expired {
			return nil, 0, conflict("this proposal expired; ask the agent to propose it again if it is still wanted")
		}
		var incState string
		if err := tx.QueryRow(ctx, `SELECT state FROM incident WHERE id = $1::uuid`, incidentID).Scan(&incState); err != nil {
			return nil, 0, err
		}
		kind, newState := "agent_proposal_rejected", "rejected"
		if approve {
			if incState != "triggered" && incState != "acknowledged" {
				// The incident moved on while the proposal waited: nothing left to do.
				if _, err := tx.Exec(ctx, `UPDATE agent_proposal SET state = 'obsolete', decided_by = $2::uuid, decided_at = now(), decision_note = $3 WHERE id = $1::uuid`, id, uid, "the incident is "+incState); err != nil {
					return nil, 0, err
				}
				return map[string]any{"status": "obsolete", "message": "the incident is already " + incState + ", so nothing was done"}, http.StatusOK, nil
			}
			var ap struct {
				Minutes int `json:"minutes"`
			}
			_ = json.Unmarshal(params, &ap)
			actor := "agent:" + agent
			switch action {
			case "resolve":
				err = s.Engine.Resolve(ctx, tx, incidentID, "", actor, reason)
			case "snooze":
				err = s.Engine.Snooze(ctx, tx, incidentID, "", actor, time.Duration(ap.Minutes)*time.Minute)
			case "ack":
				err = s.Engine.Ack(ctx, tx, incidentID, "", actor)
			case "note":
				var np struct {
					Text string `json:"text"`
				}
				_ = json.Unmarshal(params, &np)
				_, err = tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, detail_json) VALUES ($1::uuid, $2::uuid, 'note', $3, $4::jsonb)`,
					tx.OrgID(), incidentID, actor, noteJSON(np.Text))
			}
			if err != nil {
				return nil, 0, err
			}
			if action == "snooze" {
				if _, err := tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, detail_json) VALUES ($1::uuid, $2::uuid, 'note', $3, $4::jsonb)`,
					tx.OrgID(), incidentID, actor, noteJSON("Snoozed: "+reason)); err != nil {
					return nil, 0, err
				}
			}
			kind, newState = "agent_proposal_approved", "approved"
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_proposal SET state = $2, decided_by = $3::uuid, decided_at = now(), decision_note = nullif($4,'') WHERE id = $1::uuid`, id, newState, uid, note); err != nil {
			return nil, 0, err
		}
		detail, _ := json.Marshal(map[string]any{"proposal_id": id, "action": action, "agent": agent, "note": note})
		if _, err := tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, detail_json) VALUES ($1::uuid, $2::uuid, $3, $4, $5::jsonb)`,
			tx.OrgID(), incidentID, kind, "user:"+uid, detail); err != nil {
			return nil, 0, err
		}
		if err := tx.Audit(ctx, "user:"+uid, "proposal."+newState, id, map[string]any{"agent": agent, "action": action, "incident_id": incidentID}); err != nil {
			return nil, 0, err
		}
		return map[string]string{"status": newState}, http.StatusOK, nil
	}
}

func (s *Server) getAutomationPolicy(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	req := defaultApproval
	err := tx.QueryRow(ctx, `SELECT require_approval FROM automation_policy`).Scan(&req)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, err
	}
	return map[string]any{"require_approval": req, "actions": []string{"ack", "snooze", "note", "resolve"}, "default": errors.Is(err, pgx.ErrNoRows)}, http.StatusOK, nil
}

func (s *Server) putAutomationPolicy(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	var in struct {
		RequireApproval []string `json:"require_approval"`
	}
	if err := decodeBody(r, &in); err != nil || in.RequireApproval == nil {
		return nil, 0, bad("require_approval is required: a list of ack, snooze, note and resolve, possibly empty")
	}
	seen := map[string]bool{}
	for _, a := range in.RequireApproval {
		switch a {
		case "ack", "snooze", "note", "resolve":
		default:
			return nil, 0, bad("unknown action " + a + "; choose from ack, snooze, note, resolve")
		}
		if seen[a] {
			return nil, 0, bad("action " + a + " is listed twice")
		}
		seen[a] = true
	}
	if _, err := tx.Exec(ctx, `INSERT INTO automation_policy (org_id, require_approval, updated_by) VALUES ($1::uuid, $2, nullif($3,'')::uuid)
	    ON CONFLICT (org_id) DO UPDATE SET require_approval = EXCLUDED.require_approval, updated_by = EXCLUDED.updated_by, updated_at = now()`,
		tx.OrgID(), in.RequireApproval, uid); err != nil {
		return nil, 0, err
	}
	if err := tx.Audit(ctx, "user:"+uid, "automation_policy.update", "", map[string]any{"require_approval": in.RequireApproval}); err != nil {
		return nil, 0, err
	}
	return map[string]any{"require_approval": in.RequireApproval}, http.StatusOK, nil
}
