package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/investigate"
	"github.com/openduty/openduty/internal/tenancy"
)

// Root-cause drafts: an optional, on-request, AI-written starting point for a person. See internal/investigate/rca.go.
// Off unless the operator configures a model and turns it on; nothing is sent anywhere until someone presses the button.

const (
	maxRCADrafts    = 5                // per incident
	rcaCooldown     = 30 * time.Second // between two drafts of one incident
	rcaConcurrent   = 4                // drafts being written at once, instance-wide
	rcaDraftTimeout = 50 * time.Second
)

var rcaSlots = make(chan struct{}, rcaConcurrent)

func (s *Server) rcaRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/incidents/{id}/rca-draft", s.with(tenancy.ActionRead, s.getRCADraft))
	mux.HandleFunc("POST /api/v1/incidents/{id}/rca-draft", s.createRCADraft)
}

type rcaView struct {
	ID               string    `json:"id"`
	CreatedAt        time.Time `json:"created_at"`
	Text             string    `json:"text"`
	Model            string    `json:"model"`
	EndpointHost     string    `json:"endpoint_host"`
	Prompt           any       `json:"prompt"`
	UnknownCitations []string  `json:"unknown_citations"`
	Generated        bool      `json:"generated"`
	Note             string    `json:"note"`
}

const rcaNote = "Written by a language model from the data in the prompt. It is a starting point to check, not a finding. Nothing it says was executed or changed the incident."

// getRCADraft returns the newest stored draft (if any) and whether new ones can be made.
func (s *Server) getRCADraft(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id, err := validID(r, "incident")
	if err != nil {
		return nil, 0, err
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM incident WHERE id = $1::uuid)`, id).Scan(&exists); err != nil || !exists {
		return nil, 0, notFound("incident not found")
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM evidence WHERE incident_id = $1::uuid AND investigator = 'llm_rca'`, id).Scan(&n); err != nil {
		return nil, 0, err
	}
	out := map[string]any{"enabled": s.RCA != nil, "count": n, "max": maxRCADrafts, "draft": nil}
	if s.RCA != nil {
		out["model"], out["endpoint_host"] = s.RCA.Model, endpointHost(s.RCA.Endpoint)
	}
	var v rcaView
	var body []byte
	err = tx.QueryRow(ctx, `SELECT id::text, collected_at, body_json FROM evidence WHERE incident_id = $1::uuid AND investigator = 'llm_rca'
	                          ORDER BY collected_at DESC LIMIT 1`, id).Scan(&v.ID, &v.CreatedAt, &body)
	if err == nil {
		var b struct {
			Response         string   `json:"response"`
			Model            string   `json:"model"`
			EndpointHost     string   `json:"endpoint_host"`
			Prompt           any      `json:"prompt"`
			UnknownCitations []string `json:"unknown_citations"`
			Note             string   `json:"note"`
		}
		if json.Unmarshal(body, &b) == nil {
			v.Text, v.Model, v.EndpointHost, v.Prompt, v.UnknownCitations, v.Note, v.Generated = b.Response, b.Model, b.EndpointHost, b.Prompt, b.UnknownCitations, b.Note, true
			if v.UnknownCitations == nil {
				v.UnknownCitations = []string{}
			}
			out["draft"] = v
		}
	}
	return out, http.StatusOK, nil
}

// createRCADraft reads the incident, releases the transaction, waits for the model, then stores the draft. The wait
// can take most of a minute, and no database transaction is held across it.
func (s *Server) createRCADraft(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, orgID, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.RCA == nil {
		httpErr(w, http.StatusNotFound, "root-cause drafts are not enabled on this instance")
		return
	}
	id, err := validID(r, "incident")
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	var in investigate.RCAInput
	err = s.Store.InTenant(ctx, orgID, userID, func(tx tenancy.TenantTx) error {
		role, err := tx.RoleOf(ctx, userID)
		if err != nil {
			return err
		}
		if !tenancy.Can(role, tenancy.ActionRespond) {
			return apiError{http.StatusForbidden, "forbidden"}
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM incident WHERE id = $1::uuid)`, id).Scan(&exists); err != nil || !exists {
			return notFound("incident not found")
		}
		if err := rcaAllowed(ctx, tx, id); err != nil {
			return err
		}
		in, err = investigate.LoadRCAInput(ctx, tx, id, incident.ChangeWindow)
		return err
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	select {
	case rcaSlots <- struct{}{}:
		defer func() { <-rcaSlots }()
	default:
		s.writeError(w, r, apiError{http.StatusTooManyRequests, "several drafts are being written; try again in a minute"})
		return
	}
	cctx, cancel := context.WithTimeout(ctx, rcaDraftTimeout)
	defer cancel()
	draft, err := s.RCA.DraftRCA(cctx, in)
	if err != nil {
		s.log().Warn("rca draft failed", "err", err)
		s.writeError(w, r, apiError{http.StatusBadGateway, "the language model did not give an answer (" + err.Error() + ")"})
		return
	}

	var view rcaView
	err = s.Store.InTenant(ctx, orgID, userID, func(tx tenancy.TenantTx) error {
		// Lock the incident so two drafts requested together cannot both pass the limit.
		var locked string
		if err := tx.QueryRow(ctx, `SELECT id::text FROM incident WHERE id = $1::uuid FOR UPDATE`, id).Scan(&locked); err != nil {
			return notFound("incident not found")
		}
		if err := rcaAllowed(ctx, tx, id); err != nil {
			return err
		}
		model, host := s.RCA.Model, endpointHost(s.RCA.Endpoint)
		body := map[string]any{
			"generated": true, "note": rcaNote, "model": model, "endpoint_host": host,
			"prompt": draft.Prompt, "response": draft.Text, "unknown_citations": nonNil(draft.UnknownCitations), "requested_by": "user:" + userID,
		}
		eid, err := investigate.Capture(ctx, tx, id, "llm_rca", body)
		if err != nil {
			return err
		}
		detail, _ := json.Marshal(map[string]any{"evidence_id": eid, "model": model})
		if _, err := tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, detail_json) VALUES ($1::uuid, $2::uuid, 'rca_draft', $3, $4::jsonb)`,
			tx.OrgID(), id, "user:"+userID, detail); err != nil {
			return err
		}
		if err := tx.Audit(ctx, "user:"+userID, "incident.rca_draft", id, map[string]any{"evidence_id": eid, "model": model}); err != nil {
			return err
		}
		view = rcaView{ID: eid, CreatedAt: time.Now().UTC(), Text: draft.Text, Model: model, EndpointHost: host, Prompt: draft.Prompt,
			UnknownCitations: nonNil(draft.UnknownCitations), Generated: true, Note: rcaNote}
		return nil
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"enabled": true, "draft": view})
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// rcaAllowed enforces the per-incident limit and the pause between drafts.
func rcaAllowed(ctx context.Context, tx tenancy.TenantTx, id string) error {
	var n int
	var age *float64
	if err := tx.QueryRow(ctx, `SELECT count(*), extract(epoch FROM now() - max(collected_at))::float8 FROM evidence WHERE incident_id = $1::uuid AND investigator = 'llm_rca'`, id).Scan(&n, &age); err != nil {
		return err
	}
	if n >= maxRCADrafts {
		return conflict(fmt.Sprintf("this incident already has %d drafts, which is the most allowed; use or edit one of them", maxRCADrafts))
	}
	if age != nil && *age < rcaCooldown.Seconds() {
		return apiError{http.StatusTooManyRequests, fmt.Sprintf("a draft was written a moment ago; wait %d seconds before asking for another", int(rcaCooldown.Seconds()-*age)+1)}
	}
	return nil
}

// endpointHost is the host (and port) of the model endpoint, shown so people know where their data goes.
func endpointHost(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil {
		return u.Host
	}
	return ""
}
