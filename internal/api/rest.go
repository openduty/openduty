package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/schedule"
	"github.com/openduty/openduty/internal/tenancy"
)

type apiError struct {
	Code int
	Msg  string
}

func (e apiError) Error() string { return e.Msg }

func bad(msg string) error      { return apiError{http.StatusBadRequest, msg} }
func notFound(msg string) error { return apiError{http.StatusNotFound, msg} }

// handler is a REST handler body running inside a tenant transaction.
type handler func(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error)

// with authenticates the session, selects the org (X-OpenDuty-Org, or the
// user's only org), enforces the role, runs fn in a tenant transaction and
// writes JSON.
func (s *Server) with(need tenancy.Action, fn handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if tok := bearer(r); strings.HasPrefix(tok, agentTokenPrefix) {
			s.withAgent(w, r, need, fn, tok)
			return
		}
		userID, orgID, ok := s.authenticate(w, r)
		if !ok {
			return
		}
		var out any
		status := http.StatusOK
		err := s.Store.InTenant(ctx, orgID, userID, func(tx tenancy.TenantTx) error {
			role, err := tx.RoleOf(ctx, userID)
			if err != nil {
				return err
			}
			if !tenancy.Can(role, need) {
				return apiError{http.StatusForbidden, "forbidden"}
			}
			out, status, err = fn(ctx, tx, userID, r)
			if err != nil {
				return err
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				// Same transaction: an action and its audit record stand or fall together.
				detail := map[string]any{"status": status}
				subject := r.PathValue("id")
				if key, ok := out.(broadcastKey); ok {
					if subject == "" {
						subject = key.ID
					}
					detail["key_id"] = key.ID
					detail["scheme"] = key.Scheme
				}
				if tokenID := r.PathValue("token_id"); tokenID != "" {
					detail["token_id"] = tokenID
				}
				return tx.Audit(ctx, "user:"+userID, r.Pattern, subject, detail)
			}
			return nil
		})
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		writeJSON(w, status, out)
	}
}

// authenticate resolves the session and the organization (X-OpenDuty-Org, or the user's only one). On failure it has
// already written the response and ok is false.
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (userID, orgID string, ok bool) {
	ctx := r.Context()
	userID, ok = s.authenticateUser(w, r)
	if !ok {
		return "", "", false
	}
	orgID = r.Header.Get("X-OpenDuty-Org")
	if orgID == "" {
		orgs, err := s.Store.ListUserOrgs(ctx, userID)
		if err != nil {
			httpErr(w, http.StatusInternalServerError, "internal error")
			return "", "", false
		}
		if len(orgs) != 1 && !(browserRequest(r) && len(orgs) > 0 && r.Method == "GET" && r.URL.Path == "/api/v1/me") {
			httpErr(w, http.StatusBadRequest, "X-OpenDuty-Org header is required")
			return "", "", false
		}
		orgID = orgs[0].ID
	}
	return userID, orgID, true
}

// authenticateUser resolves only the session, for routes about the installation or the person, which belong to no
// organization (and so must not demand one). On failure it has already written the response.
func (s *Server) authenticateUser(w http.ResponseWriter, r *http.Request) (userID string, ok bool) {
	tok := bearer(r)
	if tok == "" {
		httpErr(w, http.StatusUnauthorized, "missing session token")
		return "", false
	}
	userID, err := s.Store.ResolveSession(r.Context(), tok)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return "", false
	}
	if userID == "" {
		httpErr(w, http.StatusUnauthorized, "invalid or expired session")
		return "", false
	}
	return userID, true
}

// writeError turns an error from a tenant transaction into the response.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var ae apiError
	switch {
	case errors.As(err, &ae):
		httpErr(w, ae.Code, ae.Msg)
	case errors.Is(err, tenancy.ErrQuotaExceeded):
		httpErrCode(w, http.StatusForbidden, "quota_exceeded", err.Error()+"; ask the person who runs this installation to raise it")
	case errors.Is(err, incident.ErrNotFound):
		httpErr(w, http.StatusNotFound, "not found")
	case errors.Is(err, incident.ErrInvalidState):
		httpErr(w, http.StatusConflict, err.Error())
	default:
		s.log().Error("rest", "path", r.URL.Path, "err", err)
		httpErr(w, http.StatusInternalServerError, "internal error")
	}
}

func newToken(prefix string) string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func (s *Server) restRoutes(mux *routeMux) {
	mux.HandleFunc("GET /.well-known/openduty/keys", s.discoverBroadcastKeys)
	mux.HandleFunc("POST /api/v1/broadcast-keys", s.with(tenancy.ActionManageOwners, s.createBroadcastKey))
	mux.HandleFunc("POST /api/v1/broadcast-keys/{id}/rotate", s.with(tenancy.ActionManageOwners, s.createBroadcastKey))
	mux.HandleFunc("POST /api/v1/broadcast-keys/{id}/revoke", s.with(tenancy.ActionManageOwners, s.revokeBroadcastKey))

	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)

	mux.HandleFunc("POST /api/v1/incidents", s.with(tenancy.ActionRespond, s.createIncident))
	mux.HandleFunc("GET /api/v1/incidents", s.with(tenancy.ActionRead, s.listIncidents))
	mux.HandleFunc("GET /api/v1/incidents/{id}", s.with(tenancy.ActionRead, s.getIncident))
	mux.HandleFunc("POST /api/v1/incidents/{id}/room/retry", s.with(tenancy.ActionRespond, s.retryIncidentRoom))
	mux.HandleFunc("POST /api/v1/incidents/bulk", s.with(tenancy.ActionRespond, s.bulkIncidents))
	mux.HandleFunc("POST /api/v1/incidents/{id}/route", s.with(tenancy.ActionRespond, s.routeIncident))
	mux.HandleFunc("POST /api/v1/incidents/{id}/ack", s.with(tenancy.ActionRespond, s.ackIncident))
	mux.HandleFunc("POST /api/v1/incidents/{id}/snooze", s.with(tenancy.ActionRespond, s.snoozeIncident))
	mux.HandleFunc("POST /api/v1/incidents/{id}/resolve", s.with(tenancy.ActionRespond, s.resolveIncident))

	mux.HandleFunc("GET /api/v1/services", s.with(tenancy.ActionRead, s.listServices))
	mux.HandleFunc("POST /api/v1/services", s.with(tenancy.ActionManage, s.createService))
	mux.HandleFunc("PATCH /api/v1/services/{id}", s.with(tenancy.ActionManage, s.updateService))
	mux.HandleFunc("GET /api/v1/incidents/{id}/review", s.with(tenancy.ActionRead, s.getReview))
	mux.HandleFunc("PUT /api/v1/incidents/{id}/review", s.with(tenancy.ActionRespond, s.putReview))
	mux.HandleFunc("POST /api/v1/services/{id}/email-address", s.with(tenancy.ActionManage, s.serviceEmailAddress))
	mux.HandleFunc("DELETE /api/v1/services/{id}/email-address", s.with(tenancy.ActionManage, s.serviceEmailAddress))
	mux.HandleFunc("GET /api/v1/services/{id}/tokens", s.with(tenancy.ActionManage, s.listServiceTokens))
	mux.HandleFunc("DELETE /api/v1/services/{id}/tokens/{token_id}", s.with(tenancy.ActionManage, s.revokeServiceToken))
	mux.HandleFunc("POST /api/v1/services/{id}/tokens", s.with(tenancy.ActionManage, s.rotateServiceToken))

	mux.HandleFunc("GET /api/v1/escalation-policies", s.with(tenancy.ActionRead, s.listPolicies))
	mux.HandleFunc("POST /api/v1/escalation-policies", s.with(tenancy.ActionManage, s.createPolicy))

	mux.HandleFunc("GET /api/v1/schedules", s.with(tenancy.ActionRead, s.listSchedules))
	mux.HandleFunc("POST /api/v1/schedules", s.with(tenancy.ActionManage, s.createSchedule))
	mux.HandleFunc("GET /api/v1/schedules/{id}/layers", s.with(tenancy.ActionRead, s.listLayers))
	mux.HandleFunc("PUT /api/v1/schedules/{id}/layers/{index}/windows", s.with(tenancy.ActionManage, s.setWindows))
	mux.HandleFunc("POST /api/v1/schedules/{id}/layers", s.with(tenancy.ActionManage, s.addLayer))
	mux.HandleFunc("POST /api/v1/schedules/{id}/overrides", s.with(tenancy.ActionManage, s.addOverride))
	mux.HandleFunc("GET /api/v1/audit", s.with(tenancy.ActionManage, s.listAudit))
	mux.HandleFunc("GET /api/v1/oncall", s.with(tenancy.ActionRead, s.oncall))
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.DisablePasswordLogin {
		httpErrCode(w, http.StatusForbidden, "password_disabled", "password sign-in is turned off; use single sign-on")
		return
	}
	var in struct{ Email, Password string }
	if !s.decode(w, r, &in) {
		return
	}
	wait, err := s.Store.LoginBudget(r.Context(), s.clientAddr(r), in.Email)
	if !budgetResponse(w, wait, err) {
		return
	}
	res, err := s.Store.LoginStep(r.Context(), in.Email, in.Password, s.sessionTTL())
	if errors.Is(err, tenancy.ErrInvalidCredentials) {
		httpErr(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	if errors.Is(err, tenancy.ErrEmailUnverified) {
		httpErrCode(w, http.StatusForbidden, "email_unverified", "confirm your email address first: open the link we sent you, or ask for it again")
		return
	}
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if res.Challenge != "" {
		// The password was right, but the account has two-factor on: no session yet.
		writeJSON(w, http.StatusOK, map[string]any{"two_factor_required": true, "challenge": res.Challenge})
		return
	}
	s.sessionResponse(w, r, res.Token, res.UserID)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if browserRequest(r) {
		s.sessionCookie(w, r, "", -1)
	}
	if tok := bearer(r); tok != "" {
		_ = s.Store.Logout(r.Context(), tok)
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- incidents ----

type incidentJSON struct {
	Priority     string     `json:"priority,omitempty"`
	CommanderID  string     `json:"commander_id,omitempty"`
	ResponderIDs []string   `json:"responder_ids,omitempty"`
	ID           string     `json:"id"`
	ServiceID    string     `json:"service_id"`
	Title        string     `json:"title"`
	State        string     `json:"state"`
	Urgency      string     `json:"urgency"`
	Severity     string     `json:"severity"`
	RunbookURL   string     `json:"runbook_url,omitempty"`
	Source       string     `json:"source"`
	TriggeredAt  time.Time  `json:"triggered_at"`
	AckedAt      *time.Time `json:"acked_at,omitempty"`
	ResolvedAt   *time.Time `json:"resolved_at,omitempty"`
	Note         *string    `json:"resolution_note,omitempty"`
}

const incidentCols = `coalesce(priority,''), coalesce(commander_id::text,''), responder_ids::text[], id::text, service_id::text, title, state, urgency, severity, source, triggered_at, acked_at, resolved_at, resolution_note,
	coalesce((SELECT s.runbook_url FROM service s WHERE s.id = incident.service_id), '')`

func scanIncident(row pgx.Row) (i incidentJSON, err error) {
	err = row.Scan(&i.Priority, &i.CommanderID, &i.ResponderIDs, &i.ID, &i.ServiceID, &i.Title, &i.State, &i.Urgency, &i.Severity, &i.Source, &i.TriggeredAt, &i.AckedAt, &i.ResolvedAt, &i.Note, &i.RunbookURL)
	return
}

func (s *Server) createIncident(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		ServiceID string `json:"service_id"`
		Title     string `json:"title"`
		Urgency   string `json:"urgency"`
		Summary   string `json:"summary"`
		DedupKey  string `json:"dedup_key"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("invalid incident body")
	}
	in.Title = strings.TrimSpace(in.Title)
	if !uuidRe.MatchString(in.ServiceID) || in.Title == "" {
		return nil, 0, bad("service_id and title are required")
	}
	if in.Urgency != "high" && in.Urgency != "low" {
		return nil, 0, bad("urgency must be high or low")
	}
	var archived bool
	err := tx.QueryRow(ctx, "SELECT archived_at IS NOT NULL FROM service WHERE id=$1 FOR SHARE", in.ServiceID).Scan(&archived)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, notFound("service not found")
	}
	if err != nil {
		return nil, 0, err
	}
	if archived {
		return nil, 0, apiError{http.StatusConflict, archivedAlertMsg}
	}
	if strings.TrimSpace(in.Summary) == "" {
		in.Summary = in.Title
	}
	res, err := s.Engine.Ingest(ctx, tx, strings.ToLower(in.ServiceID), incident.AlertIn{
		Action: "trigger", Source: "manual", Title: in.Title, Summary: in.Summary, Urgency: in.Urgency, DedupKey: in.DedupKey,
	})
	if err != nil {
		return nil, 0, err
	}
	if res.Status == incident.StatusArchived {
		return nil, 0, apiError{http.StatusConflict, archivedAlertMsg}
	}
	r.SetPathValue("id", res.IncidentID)
	return map[string]string{"incident_id": res.IncidentID, "status": res.Status, "dedup_key": res.DedupKey}, http.StatusAccepted, nil
}

func (s *Server) listIncidents(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 200 {
			return nil, 0, bad("limit must be 1-200")
		}
		limit = n
	}
	f, err := incidentFilters(r)
	if err != nil {
		return nil, 0, err
	}
	rows, err := tx.Query(ctx, `SELECT `+incidentCols+` FROM incident
 WHERE ($1 = '' OR state = $1)
   AND ($2 = '' OR service_id = NULLIF($2, '')::uuid)
   AND ($3 = '' OR urgency = $3)
 ORDER BY triggered_at DESC, id DESC LIMIT $4 OFFSET $5`, f.State, f.ServiceID, f.Urgency, limit, f.Offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []incidentJSON{}
	for rows.Next() {
		i, err := scanIncident(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, i)
	}
	return map[string]any{"incidents": out}, http.StatusOK, rows.Err()
}

func (s *Server) getIncident(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	inc, err := scanIncident(tx.QueryRow(ctx, `SELECT `+incidentCols+` FROM incident WHERE id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, notFound("incident not found")
	}
	if err != nil {
		return nil, 0, bad("invalid incident id")
	}
	rows, err := tx.Query(ctx, `SELECT ts, kind, actor, detail_json FROM incident_event WHERE incident_id = $1::uuid ORDER BY ts, id`, id)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	events := []map[string]any{}
	for rows.Next() {
		var ts time.Time
		var kind, actor string
		var detail map[string]any
		if err := rows.Scan(&ts, &kind, &actor, &detail); err != nil {
			return nil, 0, err
		}
		events = append(events, map[string]any{"ts": ts, "kind": kind, "actor": actor, "detail": detail})
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	rows.Close()
	// Evidence is already redacted at capture. For a generated explanation the
	// body carries the exact prompt beside the response.
	ev, err := tx.Query(ctx, `SELECT investigator, collected_at, expires_at, body_json FROM evidence WHERE incident_id = $1::uuid ORDER BY collected_at`, id)
	if err != nil {
		return nil, 0, err
	}
	defer ev.Close()
	evidence := []map[string]any{}
	for ev.Next() {
		var name string
		var at, exp time.Time
		var body any
		if err := ev.Scan(&name, &at, &exp, &body); err != nil {
			return nil, 0, err
		}
		evidence = append(evidence, map[string]any{"investigator": name, "collected_at": at, "expires_at": exp, "body": body})
	}
	ev.Close()
	changes, err := incidentChanges(ctx, tx, inc.ServiceID, inc.TriggeredAt, inc.ResolvedAt)
	if err != nil {
		return nil, 0, err
	}
	out := map[string]any{"incident": inc, "timeline": events, "evidence": evidence, "changes": changes}
	if room, err := incidentRoomOf(ctx, tx, id); err != nil {
		return nil, 0, err
	} else if room != nil {
		out["room"] = room
	}
	return out, http.StatusOK, nil
}

func (s *Server) ackIncident(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	if agentFrom(r.Context()) != nil {
		if held, err := needsApproval(ctx, tx, "ack"); err != nil {
			return nil, 0, err
		} else if held {
			out, err := s.holdForApproval(ctx, tx, r, "ack", r.PathValue("id"), "acknowledge", map[string]any{})
			return out, http.StatusAccepted, err
		}
	}
	return map[string]string{"status": "acknowledged"}, http.StatusOK, s.Engine.Ack(ctx, tx, r.PathValue("id"), uid, actorFor(r, uid))
}

// agentReason reads the reason an automation agent gives for an action that quiets a pager. Members need not give
// one; an agent must, so the timeline says why.
func agentReason(r *http.Request, given string) (string, error) {
	if agentFrom(r.Context()) == nil {
		return given, nil
	}
	given = strings.TrimSpace(given)
	if given == "" || len([]rune(given)) > maxReason {
		return "", bad("an automation agent must give a reason of up to 500 characters")
	}
	return given, nil
}

func (s *Server) snoozeIncident(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	var in struct {
		Minutes int
		Reason  string
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad(err.Error())
	}
	if in.Minutes <= 0 || in.Minutes > 24*60 {
		return nil, 0, bad("minutes must be between 1 and 1440")
	}
	reason, err := agentReason(r, in.Reason)
	if err != nil {
		return nil, 0, err
	}
	if agentFrom(r.Context()) != nil {
		if held, err := needsApproval(ctx, tx, "snooze"); err != nil {
			return nil, 0, err
		} else if held {
			out, err := s.holdForApproval(ctx, tx, r, "snooze", r.PathValue("id"), reason, map[string]any{"minutes": in.Minutes})
			return out, http.StatusAccepted, err
		}
	}
	if err := s.Engine.Snooze(ctx, tx, r.PathValue("id"), uid, actorFor(r, uid), time.Duration(in.Minutes)*time.Minute); err != nil {
		return nil, 0, err
	}
	if reason != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, detail_json) VALUES ($1::uuid, $2::uuid, 'note', $3, $4::jsonb)`,
			tx.OrgID(), r.PathValue("id"), actorFor(r, uid), noteJSON("Snoozed: "+reason)); err != nil {
			return nil, 0, err
		}
	}
	return map[string]string{"status": "snoozed"}, http.StatusOK, nil
}

func (s *Server) resolveIncident(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	var in struct{ Note string }
	_ = decodeBody(r, &in) // body is optional
	note, err := agentReason(r, in.Note)
	if err != nil {
		return nil, 0, err
	}
	if agentFrom(r.Context()) != nil {
		if held, err := needsApproval(ctx, tx, "resolve"); err != nil {
			return nil, 0, err
		} else if held {
			out, err := s.holdForApproval(ctx, tx, r, "resolve", r.PathValue("id"), note, map[string]any{})
			return out, http.StatusAccepted, err
		}
	}
	return map[string]string{"status": "resolved"}, http.StatusOK, s.Engine.Resolve(ctx, tx, r.PathValue("id"), uid, actorFor(r, uid), note)
}

// ---- services ----

// listServices lists the active services. ?archived=include adds the archived ones (each marked), ?archived=only
// lists just those. Archived services are left out of pickers by default.
func (s *Server) listServices(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	filter := ""
	switch r.URL.Query().Get("archived") {
	case "", "no":
		filter = "WHERE archived_at IS NULL"
	case "include", "all":
	case "only":
		filter = "WHERE archived_at IS NOT NULL"
	default:
		return nil, 0, bad("archived must be include, only or omitted")
	}
	rows, err := tx.Query(ctx, `SELECT id::text, name, slug, escalation_policy_id::text, auto_resolve, coalesce(runbook_url,''), hold_max_seconds,
	       coalesce((SELECT array_agg(d.upstream_id::text ORDER BY d.upstream_id) FROM service_dependency d WHERE d.service_id = service.id), '{}'),
	       archived_at, incident_room, incident_room_urgency
	  FROM service `+filter+` ORDER BY name`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, name, slug, pol, runbook string
		var auto bool
		var hold int
		var deps []string
		var archivedAt *time.Time
		var room bool
		var roomUrgency string
		if err := rows.Scan(&id, &name, &slug, &pol, &auto, &runbook, &hold, &deps, &archivedAt, &room, &roomUrgency); err != nil {
			return nil, 0, err
		}
		out = append(out, map[string]any{"id": id, "name": name, "slug": slug, "escalation_policy_id": pol, "auto_resolve": auto, "runbook_url": runbook,
			"hold_max_seconds": hold, "depends_on": deps, "archived": archivedAt != nil, "archived_at": archivedAt,
			"incident_room": room, "incident_room_urgency": roomUrgency})
	}
	return map[string]any{"services": out, "slack_rooms_available": s.SlackRooms}, http.StatusOK, rows.Err()
}

// MintServiceToken creates an ingest token for a service and returns it once;
// only its hash is stored.
func MintServiceToken(ctx context.Context, tx tenancy.TenantTx, serviceID string) (string, error) {
	return mintServiceToken(ctx, tx, serviceID, "Initial")
}

func mintServiceToken(ctx context.Context, tx tenancy.TenantTx, serviceID, label string) (string, error) {
	tok := newToken("odk_")
	_, err := tx.Exec(ctx, `INSERT INTO service_token (org_id, service_id, token_hash, label) VALUES ($1::uuid, $2::uuid, $3, $4)`,
		tx.OrgID(), serviceID, hashToken(tok), label)
	return tok, err
}

func (s *Server) createService(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		Name, Slug         string
		EscalationPolicyID string `json:"escalation_policy_id"`
		AutoResolve        *bool  `json:"auto_resolve"`
		RunbookURL         string `json:"runbook_url"`
	}
	if err := decodeBody(r, &in); err != nil || in.Name == "" || in.Slug == "" || in.EscalationPolicyID == "" {
		return nil, 0, bad("name, slug and escalation_policy_id are required")
	}
	if err := validateRunbookURL(in.RunbookURL); err != nil {
		return nil, 0, bad(err.Error())
	}
	auto := true
	if in.AutoResolve != nil {
		auto = *in.AutoResolve
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO service (org_id, name, slug, escalation_policy_id, auto_resolve, runbook_url)
	                            VALUES ($1::uuid,$2,$3,$4::uuid,$5,$6) RETURNING id::text`, tx.OrgID(), in.Name, in.Slug, in.EscalationPolicyID, auto, nilIfEmpty(in.RunbookURL)).Scan(&id); err != nil {
		if q, ok := tenancy.AsQuotaError(err); ok {
			return nil, 0, q
		}
		return nil, 0, bad("could not create service (duplicate slug or unknown policy)")
	}
	tok, err := MintServiceToken(ctx, tx, id)
	if err != nil {
		return nil, 0, err
	}
	// The token is shown exactly once; only its hash is stored.
	return map[string]any{"id": id, "ingest_token": tok}, http.StatusCreated, nil
}

func checkTokenService(ctx context.Context, tx tenancy.TenantTx, id string) error {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM service WHERE id = $1::uuid)`, id).Scan(&exists)
	if err != nil {
		return tokenQueryError(err)
	}
	if !exists {
		return notFound("service not found")
	}
	return nil
}

func tokenQueryError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "22P02" {
		return bad("invalid service or token ID")
	}
	return err
}

func (s *Server) rotateServiceToken(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		Label          string `json:"label"`
		RevokeExisting bool   `json:"revoke_existing"`
	}
	if r.ContentLength != 0 && decodeBody(r, &in) != nil {
		return nil, 0, bad("invalid token options")
	}
	in.Label = strings.TrimSpace(in.Label)
	if len([]rune(in.Label)) > 120 || strings.ContainsRune(in.Label, 0) {
		return nil, 0, bad("invalid label (maximum 120 characters)")
	}
	id := r.PathValue("id")
	if err := checkTokenService(ctx, tx, id); err != nil {
		return nil, 0, err
	}
	tok, err := mintServiceToken(ctx, tx, id, in.Label)
	if err != nil {
		return nil, 0, err
	}
	if in.RevokeExisting {
		if _, err := tx.Exec(ctx, `UPDATE service_token SET revoked_at = now() WHERE service_id = $1::uuid AND token_hash <> $2 AND revoked_at IS NULL`, id, hashToken(tok)); err != nil {
			return nil, 0, err
		}
	}
	return map[string]any{"ingest_token": tok}, http.StatusCreated, nil
}

func (s *Server) listServiceTokens(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	if err := checkTokenService(ctx, tx, id); err != nil {
		return nil, 0, err
	}
	rows, err := tx.Query(ctx, `SELECT id::text, label, created_at, last_used_at, revoked_at FROM service_token
        WHERE service_id = $1::uuid AND revoked_at IS NULL ORDER BY created_at DESC, id`, id)
	if err != nil {
		return nil, 0, err
	}
	tokens, err := pgx.CollectRows(rows, pgx.RowToMap)
	return map[string]any{"tokens": tokens}, http.StatusOK, err
}

func (s *Server) revokeServiceToken(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	tag, err := tx.Exec(ctx, `UPDATE service_token SET revoked_at = now()
        WHERE service_id = $1::uuid AND id = $2::uuid AND revoked_at IS NULL`, r.PathValue("id"), r.PathValue("token_id"))
	if err != nil {
		return nil, 0, tokenQueryError(err)
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("token not found")
	}
	return map[string]string{"status": "revoked"}, http.StatusOK, nil
}

// ---- escalation policies ----

func (s *Server) listPolicies(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT p.id::text, p.name, p.repeat_count,
	    coalesce((SELECT json_agg(json_build_object('step_index', step_index, 'delay_seconds', delay_seconds,
	        'target_kind', target_kind, 'target_id', target_id,'additional_targets',additional_targets,'routing',routing) ORDER BY step_index)
	      FROM escalation_step s WHERE s.policy_id = p.id), '[]'::json) FROM escalation_policy p ORDER BY p.name`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, name string
		var repeat int
		var steps any
		if err := rows.Scan(&id, &name, &repeat, &steps); err != nil {
			return nil, 0, err
		}
		out = append(out, map[string]any{"id": id, "name": name, "repeat_count": repeat, "steps": steps})
	}
	return map[string]any{"escalation_policies": out}, http.StatusOK, rows.Err()
}

func (s *Server) createPolicy(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in policyInput
	if err := decodeBody(r, &in); err != nil || in.Name == "" || len(in.Steps) == 0 {
		return nil, 0, bad("name and at least one step are required")
	}
	if in.RepeatCount < 0 || in.RepeatCount > 50 {
		return nil, 0, bad("repeat_count must be between 0 and 50")
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO escalation_policy (org_id, name, repeat_count) VALUES ($1::uuid,$2,$3) RETURNING id::text`,
		tx.OrgID(), in.Name, in.RepeatCount).Scan(&id); err != nil {
		return nil, 0, bad("could not create policy (duplicate name?)")
	}
	if err := insertSteps(ctx, tx, id, in); err != nil {
		return nil, 0, err
	}
	return map[string]any{"id": id}, http.StatusCreated, nil
}

// ---- schedules ----

func (s *Server) listSchedules(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, name, timezone FROM schedule ORDER BY name`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]string{}
	for rows.Next() {
		var id, name, tz string
		if err := rows.Scan(&id, &name, &tz); err != nil {
			return nil, 0, err
		}
		out = append(out, map[string]string{"id": id, "name": name, "timezone": tz})
	}
	return map[string]any{"schedules": out}, http.StatusOK, rows.Err()
}

func (s *Server) createSchedule(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct{ Name, Timezone string }
	if err := decodeBody(r, &in); err != nil || in.Name == "" {
		return nil, 0, bad("name is required")
	}
	if in.Timezone == "" {
		in.Timezone = "UTC"
	}
	if _, err := time.LoadLocation(in.Timezone); err != nil {
		return nil, 0, bad("unknown timezone")
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO schedule (org_id, name, timezone) VALUES ($1::uuid,$2,$3) RETURNING id::text`, tx.OrgID(), in.Name, in.Timezone).Scan(&id); err != nil {
		return nil, 0, bad("could not create schedule (duplicate name?)")
	}
	return map[string]any{"id": id}, http.StatusCreated, schedule.EnsureNightlyJob(ctx, tx)
}

type layerHours struct {
	Windows  []schedule.Window `json:"windows"`
	Timezone string            `json:"timezone"`
}

func (s *Server) listLayers(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT layer_index, rotation_kind, windows, timezone FROM schedule_layer WHERE schedule_id=$1 ORDER BY layer_index`, r.PathValue("id"))
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	type info struct {
		layerHours
		Index int    `json:"layer_index"`
		Kind  string `json:"rotation_kind"`
	}
	layers := []info{}
	for rows.Next() {
		var l info
		if err := rows.Scan(&l.Index, &l.Kind, &l.Windows, &l.Timezone); err != nil {
			return nil, 0, err
		}
		layers = append(layers, l)
	}
	return map[string]any{"layers": layers}, 200, rows.Err()
}

func (s *Server) setWindows(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in layerHours
	i, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || i < 0 || decodeBody(r, &in) != nil || in.Windows == nil {
		return nil, 0, bad("provide a layer index and windows array")
	}
	id := r.PathValue("id")
	tag, err := tx.Exec(ctx, `UPDATE schedule_layer SET windows=$3, timezone=$4 WHERE schedule_id=$1 AND layer_index=$2`, id, i, in.Windows, in.Timezone)
	if err != nil {
		return nil, 0, err
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("layer not found")
	}
	if err := schedule.Regenerate(ctx, tx, id, time.Now()); err != nil {
		return nil, 0, bad(err.Error())
	}
	return in, 200, nil
}

func (s *Server) addLayer(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		layerHours
		RotationKind       string    `json:"rotation_kind"`
		ShiftLengthSeconds int       `json:"shift_length_seconds"`
		HandoffAt          time.Time `json:"handoff_at"`
		Users              []string  `json:"users"`
	}
	if err := decodeBody(r, &in); err != nil || len(in.Users) == 0 || in.HandoffAt.IsZero() {
		return nil, 0, bad("rotation_kind, handoff_at and users are required")
	}
	id := r.PathValue("id")
	var next int
	if err := tx.QueryRow(ctx, `SELECT coalesce(max(layer_index) + 1, 0) FROM schedule_layer WHERE schedule_id = $1::uuid`, id).Scan(&next); err != nil {
		return nil, 0, bad("invalid schedule id")
	}
	if in.Windows == nil {
		in.Windows = []schedule.Window{}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO schedule_layer (org_id,schedule_id,layer_index,rotation_kind,shift_length_seconds,handoff_at_utc,users_json,windows,timezone)
 VALUES ($1,$2,$3,$4,nullif($5,0),$6,$7,$8,$9)`, tx.OrgID(), id, next, in.RotationKind, in.ShiftLengthSeconds, in.HandoffAt, in.Users, in.Windows, in.Timezone); err != nil {
		return nil, 0, bad("invalid layer")
	}
	if err := schedule.Regenerate(ctx, tx, id, time.Now()); err != nil {
		return nil, 0, bad(err.Error())
	}
	return map[string]any{"layer_index": next}, http.StatusCreated, nil
}

func (s *Server) addOverride(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		UserID string    `json:"user_id"`
		Start  time.Time `json:"starts_at"`
		End    time.Time `json:"ends_at"`
	}
	if err := decodeBody(r, &in); err != nil || in.UserID == "" || !in.End.After(in.Start) {
		return nil, 0, bad("user_id, starts_at and ends_at (after starts_at) are required")
	}
	if !in.End.After(time.Now()) {
		return nil, 0, bad("ends_at is in the past")
	}
	if ok, err := isMember(ctx, tx, in.UserID); err != nil {
		return nil, 0, bad("user_id is not valid")
	} else if !ok {
		return nil, 0, bad("user_id is not a member of this organization")
	}
	if err := schedule.AddOverride(ctx, tx, r.PathValue("id"), in.UserID, in.Start, in.End, time.Now()); err != nil {
		return nil, 0, bad("could not add override")
	}
	return map[string]string{"status": "ok"}, http.StatusCreated, nil
}

func (s *Server) oncall(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	sid := r.URL.Query().Get("schedule")
	if sid == "" {
		return nil, 0, bad("schedule is required")
	}
	at := time.Now()
	if v := r.URL.Query().Get("at"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return nil, 0, bad("at must be RFC 3339")
		}
		at = t
	}
	u, ok, err := schedule.OnCall(ctx, tx, sid, at)
	if err != nil {
		return nil, 0, bad("invalid schedule id")
	}
	if !ok {
		return map[string]any{"schedule": sid, "at": at, "user": nil}, http.StatusOK, nil
	}
	var name, email string
	_ = tx.QueryRow(ctx, `SELECT name, email FROM app_user WHERE id = $1::uuid`, u).Scan(&name, &email)
	return map[string]any{"schedule": sid, "at": at, "user": map[string]string{"id": u, "name": name, "email": email}}, http.StatusOK, nil
}

func (s *Server) listAudit(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	// actor_name is the member's name (or email) when the actor is a current member; the raw actor is always kept.
	rows, err := tx.Query(ctx, `SELECT a.ts, a.actor, a.action, a.subject, coalesce(nullif(u.name, ''), u.email, '')
	                              FROM audit_log a
	                              LEFT JOIN membership m ON a.actor = 'user:' || m.user_id::text
	                              LEFT JOIN app_user u ON u.id = m.user_id
	                             ORDER BY a.id DESC LIMIT 200`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var ts time.Time
		var actor, action, subject, who string
		if err := rows.Scan(&ts, &actor, &action, &subject, &who); err != nil {
			return nil, 0, err
		}
		out = append(out, map[string]any{"ts": ts, "actor": actor, "actor_name": who, "action": action, "subject": subject})
	}
	return map[string]any{"entries": out}, http.StatusOK, rows.Err()
}

// noteJSON is the detail of a timeline note.
func noteJSON(text string) []byte {
	b, _ := json.Marshal(map[string]string{"text": text})
	return b
}
