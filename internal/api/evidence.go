package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/investigate"
	"github.com/openduty/openduty/internal/redact"
	"github.com/openduty/openduty/internal/tenancy"
)

// Evidence posted by an investigator that runs outside the core (see guides/investigator.md). It is stored like any
// other evidence, redacted, and always labelled as machine-gathered with the query behind each finding, so a person
// can check it. It cannot change an incident: it adds evidence and one timeline line.
const (
	maxEvidenceItems   = 20
	maxEvidencePerAgnt = 10 // posts per incident, per agent
	maxItemText        = 4000
	maxItemQuery       = 1000
)

type evidenceItem struct {
	Title  string     `json:"title"`
	Text   string     `json:"text"`
	Source string     `json:"source"` // prometheus, kubernetes, logs, github, ...
	Query  string     `json:"query,omitempty"`
	Link   string     `json:"link,omitempty"`
	At     *time.Time `json:"at,omitempty"`
}

func (s *Server) evidenceRoutes(mux *routeMux) {
	mux.HandleFunc("POST /api/v1/incidents/{id}/evidence", s.with(tenancy.ActionRespond, s.addEvidence))
}

func (s *Server) addEvidence(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	var in struct {
		Summary string         `json:"summary"`
		Model   string         `json:"model"`
		Items   []evidenceItem `json:"items"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("summary and items are required")
	}
	in.Summary = strings.TrimSpace(in.Summary)
	if in.Summary == "" || len([]rune(in.Summary)) > 500 || len(in.Items) == 0 || len(in.Items) > maxEvidenceItems || len(in.Model) > 80 {
		return nil, 0, bad(fmt.Sprintf("summary (up to 500 characters) and 1 to %d items are required", maxEvidenceItems))
	}
	for i, it := range in.Items {
		if strings.TrimSpace(it.Title) == "" || len([]rune(it.Title)) > 120 || len([]rune(it.Text)) > maxItemText || len([]rune(it.Query)) > maxItemQuery ||
			it.Source == "" || len(it.Source) > 40 {
			return nil, 0, bad(fmt.Sprintf("item %d: title (up to 120), source (up to 40), text (up to %d) and query (up to %d) are required or too long", i, maxItemText, maxItemQuery))
		}
		if it.Link != "" {
			u, err := url.Parse(it.Link)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(it.Link) > 500 {
				return nil, 0, bad(fmt.Sprintf("item %d: link must be an http(s) address", i))
			}
		}
	}
	id := r.PathValue("id")
	var one int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM incident WHERE id = $1::uuid`, id).Scan(&one); err != nil {
		return nil, 0, notFound("incident not found")
	}
	actor := actorFor(r, uid)
	var have int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM evidence WHERE incident_id = $1::uuid AND investigator = $2`, id, actor).Scan(&have); err != nil {
		return nil, 0, err
	}
	if have >= maxEvidencePerAgnt {
		return nil, 0, conflict(fmt.Sprintf("%s has already added %d pieces of evidence to this incident", actor, have))
	}
	body := map[string]any{"machine_gathered": true, "summary": in.Summary, "items": in.Items}
	if in.Model != "" {
		body["model"] = in.Model
	}
	evID, err := investigate.Capture(ctx, tx, id, actor, body) // redacts before it is stored
	if err != nil {
		return nil, 0, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, detail_json) VALUES ($1::uuid, $2::uuid, 'evidence_added', $3, $4::jsonb)`,
		tx.OrgID(), id, actor, mustJSONB(map[string]any{"summary": redact.String(in.Summary), "items": len(in.Items), "machine_gathered": true})); err != nil {
		return nil, 0, err
	}
	return map[string]string{"id": evID}, http.StatusCreated, nil
}

func mustJSONB(v any) []byte { b, _ := json.Marshal(v); return b }
