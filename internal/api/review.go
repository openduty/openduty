package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/postmortem"
	"github.com/openduty/openduty/internal/tenancy"
)

// validateRunbookURL accepts an empty string (no runbook) or a plain http(s) link.
// The link is rendered as a clickable anchor for every responder, so it must not be a
// javascript: or data: URL, and it must not carry credentials, which every viewer would see.
func validateRunbookURL(raw string) error {
	if raw == "" {
		return nil
	}
	if len(raw) > 2048 {
		return errors.New("runbook_url is longer than 2048 characters")
	}
	for _, r := range raw {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return errors.New("runbook_url must not contain spaces or control characters")
		}
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return errors.New("runbook_url must be an http or https link")
	}
	if u.User != nil {
		return errors.New("runbook_url must not contain a username or password")
	}
	return nil
}

func (s *Server) updateService(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in struct {
		Name               *string `json:"name"`
		AutoResolve        *bool   `json:"auto_resolve"`
		RunbookURL         *string `json:"runbook_url"`          // "" clears it
		EscalationPolicyID *string `json:"escalation_policy_id"` // who gets paged from now on
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("invalid body")
	}
	if in.Name != nil && strings.TrimSpace(*in.Name) == "" {
		return nil, 0, bad("name must not be empty")
	}
	if in.RunbookURL != nil {
		if err := validateRunbookURL(*in.RunbookURL); err != nil {
			return nil, 0, bad(err.Error())
		}
	}
	// Moving a service to another escalation policy changes who is paged for new incidents. An incident keeps the
	// policy it was opened with (it records it), so one that is already open is not rerouted half way through.
	var oldPolicy, newPolicy, newPolicyName string
	if in.EscalationPolicyID != nil {
		var err error
		newPolicy, newPolicyName, err = policyForService(ctx, tx, *in.EscalationPolicyID)
		if err != nil {
			return nil, 0, err
		}
		if err := tx.QueryRow(ctx, `SELECT escalation_policy_id::text FROM service WHERE id = $1::uuid FOR UPDATE`, r.PathValue("id")).Scan(&oldPolicy); err != nil {
			return nil, 0, notFound("service not found")
		}
	}
	// runbook_url: an absent field keeps the value, an empty string clears it.
	set := in.RunbookURL != nil
	var val any
	if set {
		val = nilIfEmpty(*in.RunbookURL)
	}
	tag, err := tx.Exec(ctx, `UPDATE service SET name = coalesce($2, name), auto_resolve = coalesce($3, auto_resolve),
	      runbook_url = CASE WHEN $4 THEN $5 ELSE runbook_url END,
	      escalation_policy_id = coalesce($6::uuid, escalation_policy_id) WHERE id = $1::uuid`,
		r.PathValue("id"), in.Name, in.AutoResolve, set, val, nilIfEmpty(newPolicy))
	if err != nil {
		return nil, 0, bad("service id is not valid")
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("service not found")
	}
	out := map[string]any{"status": "updated"}
	if newPolicy != "" && newPolicy != oldPolicy {
		out["note"] = "new incidents use the new escalation policy; incidents already open keep the one they were paged with"
		if err := tx.Audit(ctx, "user:"+userID, "service.escalation_policy_change", r.PathValue("id"),
			map[string]any{"from": oldPolicy, "to": newPolicy, "to_name": newPolicyName}); err != nil {
			return nil, 0, err
		}
	}
	return out, http.StatusOK, nil
}

// policyForService checks that a policy can be given to a service: it is a well-formed id, belongs to this
// organization (another organization's policy is invisible, so it is "not found"), and has a step, because a
// service on an empty policy would open incidents that page nobody.
func policyForService(ctx context.Context, tx tenancy.TenantTx, id string) (policyID, name string, err error) {
	if !uuidRE.MatchString(strings.ToLower(id)) {
		return "", "", bad("escalation_policy_id is not a valid id")
	}
	var steps int
	if err := tx.QueryRow(ctx, `SELECT p.id::text, p.name, (SELECT count(*) FROM escalation_step st WHERE st.policy_id = p.id)
	                              FROM escalation_policy p WHERE p.id = $1::uuid`, id).Scan(&policyID, &name, &steps); err != nil {
		return "", "", notFound("escalation policy not found")
	}
	if steps == 0 {
		return "", "", bad("that escalation policy has no steps, so it would page nobody")
	}
	return policyID, name, nil
}

// actorName turns "user:<id>" into the person's name and leaves system actors ("alert:api") alone.
func actorNames(ctx context.Context, tx tenancy.TenantTx) (map[string]string, error) {
	rows, err := tx.Query(ctx, `SELECT u.id::text, u.name FROM membership m JOIN app_user u ON u.id = m.user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out["user:"+id] = name
	}
	return out, rows.Err()
}

type reviewView struct {
	Saved     bool       `json:"saved"`
	Body      string     `json:"body"`
	Status    string     `json:"status"`
	UpdatedAt *time.Time `json:"updated_at"`
	UpdatedBy string     `json:"updated_by"`
}

// getReview returns the saved review, or the draft if nobody has saved one yet. The draft is always
// returned as well, so an editor can start over from a fresh one.
func (s *Server) getReview(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	inc, err := scanIncident(tx.QueryRow(ctx, `SELECT `+incidentCols+` FROM incident WHERE id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, notFound("incident not found")
	}
	if err != nil {
		return nil, 0, bad("invalid incident id")
	}
	var svcName string
	if err := tx.QueryRow(ctx, `SELECT name FROM service WHERE id = $1::uuid`, inc.ServiceID).Scan(&svcName); err != nil {
		return nil, 0, err
	}
	names, err := actorNames(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := tx.Query(ctx, `SELECT ts, kind, actor, detail_json FROM incident_event WHERE incident_id = $1::uuid ORDER BY ts, id`, id)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var events []postmortem.Event
	for rows.Next() {
		var e postmortem.Event
		if err := rows.Scan(&e.TS, &e.Kind, &e.Actor, &e.Detail); err != nil {
			return nil, 0, err
		}
		if n, ok := names[e.Actor]; ok {
			e.Actor = n
		} else if e.Actor == "system" {
			e.Actor = ""
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	draft := postmortem.Draft(postmortem.Incident{Title: inc.Title, Service: svcName, Severity: inc.Severity, Urgency: inc.Urgency, Source: inc.Source,
		Note: derefStr(inc.Note), TriggeredAt: inc.TriggeredAt, AckedAt: inc.AckedAt, ResolvedAt: inc.ResolvedAt}, events)

	v := reviewView{Body: draft, Status: "draft"}
	var by *string
	err = tx.QueryRow(ctx, `SELECT body, status, updated_at, updated_by::text FROM incident_review WHERE incident_id = $1::uuid`, id).Scan(&v.Body, &v.Status, &v.UpdatedAt, &by)
	switch {
	case err == nil:
		v.Saved = true
		if by != nil {
			v.UpdatedBy = names["user:"+*by]
		}
	case errors.Is(err, pgx.ErrNoRows):
	default:
		return nil, 0, err
	}
	return map[string]any{"review": v, "draft": draft, "resolved": inc.State == "resolved"}, http.StatusOK, nil
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (s *Server) putReview(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	var in struct {
		Body   string `json:"body"`
		Status string `json:"status"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("invalid body")
	}
	if in.Status == "" {
		in.Status = "draft"
	}
	if in.Status != "draft" && in.Status != "final" {
		return nil, 0, bad("status must be draft or final")
	}
	if strings.TrimSpace(in.Body) == "" {
		return nil, 0, bad("the review is empty")
	}
	if len([]rune(in.Body)) > postmortem.MaxBody {
		return nil, 0, bad("the review is longer than 50000 characters")
	}
	var state string
	if err := tx.QueryRow(ctx, `SELECT state FROM incident WHERE id = $1::uuid`, id).Scan(&state); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, 0, notFound("incident not found")
		}
		return nil, 0, bad("invalid incident id")
	}
	if in.Status == "final" && state != "resolved" {
		return nil, 0, bad("resolve the incident before marking its review final")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO incident_review (org_id, incident_id, body, status, created_by, updated_by)
	      VALUES ($1::uuid, $2::uuid, $3, $4, $5::uuid, $5::uuid)
	      ON CONFLICT (incident_id) DO UPDATE SET body = EXCLUDED.body, status = EXCLUDED.status, updated_by = EXCLUDED.updated_by, updated_at = now()`,
		tx.OrgID(), id, in.Body, in.Status, nilIfEmpty(userID)); err != nil {
		return nil, 0, err
	}
	return map[string]any{"status": in.Status}, http.StatusOK, nil
}
