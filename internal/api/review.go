package api

import (
	"context"
	"errors"
	"fmt"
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
		Name               *string   `json:"name"`
		AutoResolve        *bool     `json:"auto_resolve"`
		RunbookURL         *string   `json:"runbook_url"`           // "" clears it
		EscalationPolicyID *string   `json:"escalation_policy_id"`  // who gets paged from now on
		DependsOn          *[]string `json:"depends_on"`            // upstream services; replaces the whole list, [] clears it
		HoldMaxSeconds     *int      `json:"hold_max_seconds"`      // longest a failure is held back while an upstream is down
		Archived           *bool     `json:"archived"`              // true archives the service, false brings it back
		IncidentRoom       *bool     `json:"incident_room"`         // open a Slack channel for qualifying incidents
		RoomUrgency        *string   `json:"incident_room_urgency"` // "high" (default) or "any": the lowest urgency that qualifies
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
	if in.HoldMaxSeconds != nil && (*in.HoldMaxSeconds < 60 || *in.HoldMaxSeconds > 86400) {
		return nil, 0, bad("hold_max_seconds must be between 60 (one minute) and 86400 (one day)")
	}
	var depsFrom, depsTo []string
	depsChanged := false
	if in.DependsOn != nil {
		var err error
		if depsTo, err = checkDependencies(ctx, tx, r.PathValue("id"), *in.DependsOn); err != nil {
			return nil, 0, err
		}
		if depsFrom, err = currentDependencies(ctx, tx, r.PathValue("id")); err != nil {
			return nil, 0, err
		}
		depsChanged = !sameSet(depsFrom, depsTo)
	}
	if in.RoomUrgency != nil && *in.RoomUrgency != "high" && *in.RoomUrgency != "any" {
		return nil, 0, bad("incident_room_urgency must be high or any")
	}
	if in.IncidentRoom != nil && *in.IncidentRoom && !s.SlackRooms {
		return nil, 0, conflict("incident channels need a Slack bot token: set OPENDUTY_SLACK_BOT_TOKEN on the server (single-organization installs only), see guides/slack-incident-channels.md")
	}
	var archiveNote string
	if in.Archived != nil {
		var err error
		if archiveNote, err = s.setServiceArchived(ctx, tx, userID, r.PathValue("id"), *in.Archived); err != nil {
			return nil, 0, err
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
	      escalation_policy_id = coalesce($6::uuid, escalation_policy_id),
	      hold_max_seconds = coalesce($7, hold_max_seconds),
	      incident_room = coalesce($8, incident_room), incident_room_urgency = coalesce($9, incident_room_urgency) WHERE id = $1::uuid`,
		r.PathValue("id"), in.Name, in.AutoResolve, set, val, nilIfEmpty(newPolicy), in.HoldMaxSeconds, in.IncidentRoom, in.RoomUrgency)
	if err != nil {
		return nil, 0, bad("service id is not valid")
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("service not found")
	}
	out := map[string]any{"status": "updated"}
	if archiveNote != "" {
		out["note"] = archiveNote
	}
	if depsChanged {
		if _, err := tx.Exec(ctx, `DELETE FROM service_dependency WHERE service_id = $1::uuid`, r.PathValue("id")); err != nil {
			return nil, 0, err
		}
		for _, up := range depsTo {
			if _, err := tx.Exec(ctx, `INSERT INTO service_dependency (org_id, service_id, upstream_id) VALUES ($1::uuid,$2::uuid,$3::uuid)`,
				tx.OrgID(), r.PathValue("id"), up); err != nil {
				return nil, 0, err
			}
		}
		out["note"] = "while a service this one depends on has an incident, new failures of this service are recorded but not paged, for up to the hold time; incidents already open are not changed"
		if err := tx.Audit(ctx, "user:"+userID, "service.dependencies_change", r.PathValue("id"),
			map[string]any{"from": depsFrom, "to": depsTo}); err != nil {
			return nil, 0, err
		}
	}
	if in.IncidentRoom != nil || in.RoomUrgency != nil {
		if err := tx.Audit(ctx, "user:"+userID, "service.incident_room", r.PathValue("id"),
			map[string]any{"enabled": in.IncidentRoom, "urgency": in.RoomUrgency}); err != nil {
			return nil, 0, err
		}
		out["note"] = "a channel is made for incidents that start after this change; incidents already open are not given one"
	}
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

const maxUpstreams = 20

// checkDependencies validates the upstream services for a service and returns them de-duplicated. Each must be a
// well-formed id of a service in this organization (another organization's service is invisible, so it is "not
// found": a reference across organizations cannot be made), not the service itself, and must not lead back to it.
func checkDependencies(ctx context.Context, tx tenancy.TenantTx, serviceID string, ids []string) ([]string, error) {
	if len(ids) > maxUpstreams {
		return nil, bad("a service can depend on at most 20 others")
	}
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range ids {
		id := strings.ToLower(strings.TrimSpace(raw))
		if !uuidRE.MatchString(id) {
			return nil, bad("depends_on holds an id that is not valid")
		}
		if id == strings.ToLower(serviceID) {
			return nil, bad("a service cannot depend on itself")
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM service WHERE id = $1::uuid)`, id).Scan(&ok); err != nil || !ok {
			return nil, notFound("an upstream service was not found")
		}
		// A cycle: the candidate already depends (through any chain) on this service.
		var cyc bool
		if err := tx.QueryRow(ctx, `WITH RECURSIVE up(id) AS (
		     SELECT upstream_id FROM service_dependency WHERE service_id = $1::uuid
		     UNION SELECT d.upstream_id FROM service_dependency d JOIN up ON d.service_id = up.id)
		   SELECT EXISTS (SELECT 1 FROM up WHERE id = $2::uuid)`, id, serviceID).Scan(&cyc); err != nil {
			return nil, err
		}
		if cyc {
			return nil, conflict("that would make a cycle: an upstream service already depends on this one")
		}
		out = append(out, id)
	}
	return out, nil
}

func currentDependencies(ctx context.Context, tx tenancy.TenantTx, serviceID string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT upstream_id::text FROM service_dependency WHERE service_id = $1::uuid ORDER BY upstream_id`, serviceID)
	if err != nil {
		return nil, bad("service id is not valid")
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	m := map[string]bool{}
	for _, x := range a {
		m[x] = true
	}
	for _, x := range b {
		if !m[x] {
			return false
		}
	}
	return true
}

// setServiceArchived archives or unarchives a service. Archiving keeps all history. It is refused for the
// organization's fallback service (alerts with nowhere else to go land there) and while the service has an open
// incident: someone is being paged for it, and archiving would leave that page with no home. It pauses the
// service's checks and heartbeats (remembering which it paused); unarchiving resumes exactly those.
func (s *Server) setServiceArchived(ctx context.Context, tx tenancy.TenantTx, userID, id string, archive bool) (string, error) {
	var name string
	var was, fallback bool
	if err := tx.QueryRow(ctx, `SELECT name, archived_at IS NOT NULL, EXISTS (SELECT 1 FROM org WHERE fallback_service_id = $1::uuid)
	                              FROM service WHERE id = $1::uuid FOR UPDATE`, id).Scan(&name, &was, &fallback); err != nil {
		return "", notFound("service not found")
	}
	if was == archive {
		return "", nil
	}
	ids := func(q string) ([]string, error) {
		rows, err := tx.Query(ctx, q, id)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var c string
			if err := rows.Scan(&c); err != nil {
				return nil, err
			}
			out = append(out, c)
		}
		return out, rows.Err()
	}
	if archive {
		if fallback {
			return "", conflict("this is the organization's fallback service, which receives alerts that have nowhere else to go, so it cannot be archived")
		}
		var open int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM incident WHERE service_id = $1::uuid AND state IN ('triggered','acknowledged','maintenance')`, id).Scan(&open); err != nil {
			return "", err
		}
		if open > 0 {
			return "", conflict(fmt.Sprintf("this service has %d open incident(s): resolve them first, then archive it", open))
		}
		if _, err := tx.Exec(ctx, `UPDATE service SET archived_at = now() WHERE id = $1::uuid`, id); err != nil {
			return "", err
		}
		checkIDs, err := ids(`SELECT id::text FROM check_def WHERE service_id = $1::uuid AND enabled`)
		if err != nil {
			return "", err
		}
		for _, c := range checkIDs {
			if err := s.setCheckEnabled(ctx, tx, c, false); err != nil {
				return "", err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE check_def SET paused_by_archive = true WHERE id = ANY($1::uuid[])`, checkIDs); err != nil {
			return "", err
		}
		if _, err := tx.Exec(ctx, `UPDATE heartbeat SET paused_by_archive = true WHERE service_id = $1::uuid`, id); err != nil {
			return "", err
		}
		if err := tx.Audit(ctx, "user:"+userID, "service.archive", id, map[string]any{"name": name, "checks_paused": len(checkIDs)}); err != nil {
			return "", err
		}
		return "archived: it is hidden from lists, takes no alerts, and its checks and heartbeats are paused; history is kept", nil
	}
	if _, err := tx.Exec(ctx, `UPDATE service SET archived_at = NULL WHERE id = $1::uuid`, id); err != nil {
		return "", err
	}
	checkIDs, err := ids(`SELECT id::text FROM check_def WHERE service_id = $1::uuid AND paused_by_archive`)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE check_def SET paused_by_archive = false WHERE id = ANY($1::uuid[])`, checkIDs); err != nil {
		return "", err
	}
	for _, c := range checkIDs {
		if err := s.setCheckEnabled(ctx, tx, c, true); err != nil {
			return "", err
		}
	}
	// A heartbeat starts a fresh period now, so it does not alert for the time the service was archived.
	if _, err := tx.Exec(ctx, `UPDATE heartbeat SET paused_by_archive = false, state = 'new',
	      expected_by = now() + make_interval(secs => interval_seconds + grace_seconds) WHERE service_id = $1::uuid AND paused_by_archive`, id); err != nil {
		return "", err
	}
	if err := tx.Audit(ctx, "user:"+userID, "service.unarchive", id, map[string]any{"name": name, "checks_resumed": len(checkIDs)}); err != nil {
		return "", err
	}
	return "unarchived: its checks and heartbeats are running again", nil
}

// requireActiveService refuses to attach new things (checks, heartbeats) to an archived service.
func requireActiveService(ctx context.Context, tx tenancy.TenantTx, serviceID string) error {
	var archived bool
	if err := tx.QueryRow(ctx, `SELECT archived_at IS NOT NULL FROM service WHERE id = $1::uuid`, serviceID).Scan(&archived); err != nil {
		return nil // an unknown or malformed id is reported by the caller's own validation
	}
	if archived {
		return conflict("this service is archived: unarchive it before adding checks or heartbeats to it")
	}
	return nil
}
