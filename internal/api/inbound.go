package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/mapping"
	"github.com/openduty/openduty/internal/tenancy"
)

// Inbound mappings let any JSON-posting system become an alert source without
// code: the mapping says which fields are the title, dedup key and severity.

func (s *Server) inboundRoutes(mux *routeMux) {
	mux.HandleFunc("POST /api/v1/inbound/{name}", s.handleInbound)
	mux.HandleFunc("GET /api/v1/inbound-mappings", s.with(tenancy.ActionRead, s.listMappings))
	mux.HandleFunc("POST /api/v1/inbound-mappings", s.with(tenancy.ActionManage, s.createMapping))
	mux.HandleFunc("DELETE /api/v1/inbound-mappings/{id}", s.with(tenancy.ActionManage, s.deleteMapping))
	mux.HandleFunc("POST /api/v1/inbound-mappings/test", s.with(tenancy.ActionManage, s.testMapping))
}

func (s *Server) createMapping(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		ServiceID string         `json:"service_id"`
		Name      string         `json:"name"`
		Config    mapping.Config `json:"config"`
	}
	if err := decodeBody(r, &in); err != nil || in.ServiceID == "" || in.Name == "" {
		return nil, 0, bad("service_id, name and config are required")
	}
	if err := in.Config.Validate(); err != nil {
		return nil, 0, bad("config: " + err.Error())
	}
	cfg, _ := json.Marshal(in.Config)
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO inbound_mapping (org_id, service_id, name, config_json) VALUES ($1::uuid,$2::uuid,$3,$4::jsonb) RETURNING id::text`,
		tx.OrgID(), in.ServiceID, in.Name, cfg).Scan(&id)
	if err != nil {
		return nil, 0, bad("could not create mapping (name: lowercase letters, digits, dashes; unique per service; service must exist)")
	}
	return map[string]any{"id": id, "url_path": "/api/v1/inbound/" + in.Name}, http.StatusCreated, nil
}

func (s *Server) listMappings(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, service_id::text, name, config_json FROM inbound_mapping ORDER BY name`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, svc, name string
		var cfg json.RawMessage
		if err := rows.Scan(&id, &svc, &name, &cfg); err != nil {
			return nil, 0, err
		}
		out = append(out, map[string]any{"id": id, "service_id": svc, "name": name, "config": cfg, "url_path": "/api/v1/inbound/" + name})
	}
	return map[string]any{"inbound_mappings": out}, http.StatusOK, rows.Err()
}

func (s *Server) deleteMapping(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	ct, err := tx.Exec(ctx, `DELETE FROM inbound_mapping WHERE id = $1::uuid`, r.PathValue("id"))
	if err != nil {
		return nil, 0, bad("invalid id")
	}
	if ct.RowsAffected() == 0 {
		return nil, 0, notFound("mapping not found")
	}
	return map[string]string{"status": "deleted"}, http.StatusOK, nil
}

// testMapping is a dry run: it shows what a sample payload would become and
// creates nothing, so a mapping can be written without paging anyone.
func (s *Server) testMapping(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		Config  mapping.Config  `json:"config"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := decodeBody(r, &in); err != nil || len(in.Payload) == 0 {
		return nil, 0, bad("config and payload are required")
	}
	if err := in.Config.Validate(); err != nil {
		return nil, 0, bad("config: " + err.Error())
	}
	a, err := in.Config.Apply(in.Payload)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}, http.StatusOK, nil
	}
	return map[string]any{"ok": true, "ignored": a.Ignored, "action": a.Action, "summary": a.Summary,
		"dedup_key": a.DedupKey, "severity": a.Severity, "urgency": urgencyFor(a.Severity)}, http.StatusOK, nil
}

// handleInbound receives a source's own payload. The service token goes in the
// Authorization header, or in ?token= for senders that can only set a URL.
func (s *Server) handleInbound(w http.ResponseWriter, r *http.Request) {
	tok := bearer(r)
	if tok == "" {
		tok = r.URL.Query().Get("token")
	}
	org, svc, ok, err := s.resolveService(r.Context(), tok)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !ok {
		httpErr(w, http.StatusUnauthorized, "invalid token")
		return
	}
	if !s.allowIngest(w, r, org, svc, 1, false) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
	if err != nil || len(body) > 1<<20 {
		httpErr(w, http.StatusRequestEntityTooLarge, "payload too large")
		return
	}
	name := r.PathValue("name")
	var res incident.Result
	var status int
	var msg string
	var ignored bool
	err = s.Store.InTenant(r.Context(), org, "", func(tx tenancy.TenantTx) error {
		var raw []byte
		if err := tx.QueryRow(r.Context(), `SELECT config_json FROM inbound_mapping WHERE service_id = $1::uuid AND name = $2`, svc, name).Scan(&raw); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				status, msg = http.StatusNotFound, "no such mapping for this service"
				return nil
			}
			return err
		}
		var cfg mapping.Config
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return err
		}
		a, err := cfg.Apply(body)
		if err != nil {
			// The sender's payload does not fit the mapping. Say why: this is
			// what an operator sees in the source's webhook delivery log.
			status, msg = http.StatusUnprocessableEntity, err.Error()
			return nil
		}
		if a.Ignored {
			ignored = true
			return nil
		}
		res, err = s.Engine.Ingest(r.Context(), tx, svc, incident.AlertIn{
			Action: a.Action, Source: "inbound:" + name, DedupKey: a.DedupKey, Severity: a.Severity,
			Summary: a.Summary, Urgency: urgencyFor(a.Severity), Payload: body})
		return err
	})
	switch {
	case err != nil:
		s.log().Error("inbound ingest", "err", err)
		httpErr(w, http.StatusInternalServerError, "internal error")
	case status != 0:
		httpErr(w, status, msg)
	case ignored:
		writeJSON(w, http.StatusOK, map[string]any{"status": "ignored"})
	case res.Status == incident.StatusArchived:
		httpErr(w, http.StatusConflict, archivedAlertMsg)
	default:
		writeJSON(w, http.StatusAccepted, map[string]any{"status": res.Status, "dedup_key": res.DedupKey, "incident_id": res.IncidentID})
	}
}
