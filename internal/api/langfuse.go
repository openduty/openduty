package api

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/sealed"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) langfuseRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/langfuse-hooks", s.with(tenancy.ActionManage, s.listLangfuse))
	mux.HandleFunc("POST /api/v1/langfuse-hooks", s.with(tenancy.ActionManage, s.createLangfuse))
	mux.HandleFunc("DELETE /api/v1/langfuse-hooks/{id}", s.with(tenancy.ActionManage, s.deleteLangfuse))
	mux.HandleFunc("POST /api/v1/langfuse/{org}/{service}/{project}", s.handleLangfuse)
}

var langfuseID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,200}$`)

func langfusePurpose(org, svc, project, id string) string {
	return "langfuse/" + org + "/" + svc + "/" + project + "/" + id
}

func (s *Server) listLangfuse(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT id::text,service_id::text,project_id FROM langfuse_hook ORDER BY project_id`)
	if err != nil {
		return nil, 0, err
	}
	hooks, err := pgx.CollectRows(rows, pgx.RowToMap)
	return map[string]any{"hooks": hooks}, 200, err
}

func (s *Server) createLangfuse(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		Service string `json:"service_id"`
		Project string `json:"project_id"`
		Secret  string `json:"secret"`
	}
	if decodeBody(r, &in) != nil {
		return nil, 0, bad("invalid Langfuse configuration")
	}
	svc, err := uuid.Parse(in.Service)
	if err != nil || !langfuseID.MatchString(in.Project) || len(in.Secret) < 16 || len(in.Secret) > 512 || strings.TrimSpace(in.Secret) != in.Secret {
		return nil, 0, bad("service, project ID and full Langfuse signing secret required")
	}
	id := uuid.NewString()
	enc, err := sealed.Seal(sealed.Key(s.Signer.Secret), langfusePurpose(tx.OrgID(), svc.String(), in.Project, id), []byte(in.Secret), 0, s.now())
	if err != nil {
		return nil, 0, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO langfuse_hook(org_id,id,service_id,project_id,secret_enc,secret_hash) VALUES ($1,$2,$3,$4,$5,$6)`, tx.OrgID(), id, svc, in.Project, enc, hashToken(in.Secret))
	if err != nil {
		return nil, 0, bad("check the service and use a unique project per service and a fresh signing secret")
	}
	return map[string]string{"id": id}, 201, nil
}

func (s *Server) deleteLangfuse(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	ct, err := tx.Exec(ctx, "DELETE FROM langfuse_hook WHERE id=$1", r.PathValue("id"))
	if err != nil {
		return nil, 0, bad("invalid hook ID")
	}
	if ct.RowsAffected() == 0 {
		return nil, 0, notFound("hook not found")
	}
	return map[string]string{"status": "deleted"}, 200, nil
}

func validLangfuseSignature(header string, secret, body []byte, now time.Time) bool {
	stamp, sig, ok := strings.Cut(header, ",v1=")
	if !ok || !strings.HasPrefix(stamp, "t=") || len(sig) != 64 {
		return false
	}
	stamp = stamp[2:]
	t, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || t < now.Unix()-300 || t > now.Unix()+300 || strconv.FormatInt(t, 10) != stamp {
		return false
	}
	return hmac.Equal([]byte(sig), []byte(hmacHex(string(secret), stamp+"."+string(body))))
}

type langfuseEvent struct {
	Type       string
	APIVersion string
	Payload    struct {
		ProjectID, MonitorID, Severity string
		Timestamp                      time.Time
		Message                        struct{ Title string }
	}
}

func (s *Server) handleLangfuse(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	org, svc, project := r.PathValue("org"), r.PathValue("service"), r.PathValue("project")
	const unauthorized = "invalid Langfuse signature"
	orgID, orgErr := uuid.Parse(org)
	svcID, svcErr := uuid.Parse(svc)
	if orgErr != nil || svcErr != nil || orgID.String() != org || svcID.String() != svc || !langfuseID.MatchString(project) || len(r.Header.Values("X-Langfuse-Signature")) != 1 {
		httpErr(w, 401, unauthorized)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.maxBody()))
	if err != nil {
		httpErr(w, 413, "invalid or oversized body")
		return
	}
	var id string
	var enc []byte
	err = s.Store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT id::text,secret_enc FROM langfuse_hook WHERE service_id=$1 AND project_id=$2`, svc, project).Scan(&id, &enc)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		httpErr(w, 401, unauthorized)
		return
	}
	if err != nil {
		httpErr(w, 500, "internal error")
		return
	}
	secret, err := sealed.Open(sealed.Key(s.Signer.Secret), langfusePurpose(org, svc, project, id), enc, s.now())
	if err != nil {
		httpErr(w, 500, "internal error")
		return
	}
	if !validLangfuseSignature(r.Header.Get("X-Langfuse-Signature"), secret, body, s.now()) {
		httpErr(w, 401, unauthorized)
		return
	}
	var event langfuseEvent
	if json.Unmarshal(body, &event) != nil || event.Type != "monitor-alert" || event.APIVersion != "v1" {
		httpErr(w, 400, "expected a v1 monitor-alert")
		return
	}
	p := event.Payload
	if p.ProjectID != project || !langfuseID.MatchString(p.MonitorID) || p.Timestamp.IsZero() || p.Timestamp.After(s.now().Add(5*time.Minute)) || strings.ContainsRune(p.Message.Title, 0) {
		httpErr(w, 400, "invalid monitor or project")
		return
	}
	a := incident.AlertIn{Source: "langfuse", DedupKey: project + ":" + p.MonitorID, Action: "trigger", Summary: strings.TrimSpace(p.Message.Title)}
	if a.Summary == "" {
		a.Summary = "Langfuse " + p.MonitorID + " " + p.Severity
	}
	switch p.Severity {
	case "WARNING", "NO_DATA":
		a.Severity = "warning"
	case "ALERT":
		a.Severity = "critical"
	case "OK":
		a.Action = "resolve"
		a.Severity = "info"
	default:
		httpErr(w, 400, "invalid monitor severity")
		return
	}
	a.Urgency = urgencyFor(a.Severity)
	a.Payload, _ = json.Marshal(map[string]string{"projectId": project, "monitorId": p.MonitorID, "severity": p.Severity})
	recovery := a.Action == "resolve"
	if !s.allowIngest(w, r, org, svc, 1, recovery) {
		return
	}
	res := incident.Result{Status: "ignored", DedupKey: a.DedupKey}
	err = s.Store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		// Recheck the binding after spending the ingest budget, which uses a separate connection.
		var active bool
		if err := tx.QueryRow(ctx, "SELECT true FROM langfuse_hook WHERE id=$1 FOR SHARE", id).Scan(&active); err != nil {
			return err
		}
		ct, err := tx.Exec(ctx, `INSERT INTO langfuse_monitor AS m(org_id,service_id,project_id,monitor_id,observed_at,recovered)
 VALUES ($1,$2,$3,$4,$5,$6)
 ON CONFLICT (org_id,service_id,project_id,monitor_id) DO UPDATE
 SET observed_at=excluded.observed_at,recovered=excluded.recovered
 WHERE (m.observed_at,m.recovered)<(excluded.observed_at,excluded.recovered)`, org, svc, project, p.MonitorID, p.Timestamp, recovery)
		if err != nil || ct.RowsAffected() == 0 {
			return err
		}
		res, err = s.Engine.Ingest(ctx, tx, svc, a)
		if err == nil && res.Status == incident.StatusArchived {
			return errors.New(archivedAlertMsg)
		}
		return err
	})
	switch {
	case res.Status == incident.StatusArchived:
		httpErr(w, 409, archivedAlertMsg)
	case errors.Is(err, pgx.ErrNoRows):
		httpErr(w, 401, unauthorized)
	case err != nil:
		s.log().Error("langfuse ingest", "err", err)
		httpErr(w, 500, "internal error")
	default:
		writeJSON(w, 202, map[string]string{"status": res.Status, "dedup_key": res.DedupKey, "incident_id": res.IncidentID})
	}
}
