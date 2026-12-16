package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/github"
	"github.com/openduty/openduty/internal/heartbeat"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

func (s *Server) workflowRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/workflow-schedules", s.with(tenancy.ActionRead, s.workflows))
	mux.HandleFunc("GET /api/v1/workflow-schedules/preview", s.with(tenancy.ActionManage, s.previewWorkflow))
	mux.HandleFunc("POST /api/v1/workflow-schedules", s.with(tenancy.ActionManage, s.newWorkflow))
	mux.HandleFunc("POST /api/v1/workflow-schedules/{id}/{operation}", s.with(tenancy.ActionManage, s.workflowAction))
}

func (s *Server) workflows(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	targets := github.Targets{}
	for _, t := range s.WorkflowTargets {
		if t.Org == tx.OrgID() {
			t.Org = ""
			targets = append(targets, t)
		}
	}
	var list json.RawMessage
	err := tx.QueryRow(ctx, `SELECT coalesce(jsonb_agg(to_jsonb(row) ORDER BY row.name),'[]') FROM (
 SELECT w.id,w.name,w.service_id,w.next_at,w.config-'inputs' AS config,
 (SELECT coalesce(jsonb_agg(to_jsonb(r) ORDER BY r.due_at DESC),'[]') FROM (
 SELECT due_at,manual,state,attempts,github_id::text,started_at,finished_at FROM workflow_execution
 WHERE schedule_id=w.id ORDER BY due_at DESC LIMIT 25) r) AS runs
 FROM workflow_schedule w) row`).Scan(&list)
	return map[string]any{"schedules": list, "targets": targets}, 200, err
}

func (s *Server) newWorkflow(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		github.Schedule
		Service string `json:"service_id"`
		Name    string `json:"name"`
	}
	in.Grace, in.Runtime, in.Retries = 300, 1800, 3
	if decodeBody(r, &in) != nil || strings.TrimSpace(in.Name) == "" || len(in.Name) > 160 || in.Service == "" || in.Runtime < 1 || in.Runtime > 604800 || in.Grace < 1 || in.Grace > 86400 || in.Retries < 0 || in.Retries > 8 {
		return nil, 0, bad("provide a service, name, 1–604800 runtime seconds, 1–86400 grace seconds and 0–8 retries")
	}
	in.Org = ""
	if !s.WorkflowTargets.Allows(tx.OrgID(), in.Target) {
		return nil, 0, bad("workflow target is not approved for this organization")
	}
	if err := requireActiveService(ctx, tx, in.Service); err != nil {
		return nil, 0, err
	}
	if in.Inputs == nil {
		in.Inputs = map[string]string{}
	}
	b, _ := json.Marshal(in.Inputs)
	if len(in.Inputs) > 25 || len(b) > 65535 {
		return nil, 0, bad("too many workflow inputs or input data too large")
	}
	for k := range in.Inputs {
		if strings.TrimSpace(k) == "" {
			return nil, 0, bad("input names cannot be blank")
		}
	}
	next, err := in.Next(s.now())
	if err != nil {
		return nil, 0, bad(err.Error())
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, 0, err
	}
	token := "ghw_" + tx.OrgID() + "_" + hex.EncodeToString(secret[:])
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO workflow_schedule(org_id,service_id,name,config,token_hash) VALUES(app_org_id(),$1,$2,$3,$4) RETURNING id::text`, in.Service, in.Name, in.Schedule, heartbeat.HashToken(token)).Scan(&id); err != nil {
		return nil, 0, bad("could not save schedule, use a unique name")
	}
	return map[string]any{"id": id, "ping_path": "/ping/" + token, "preview": next}, 201, nil
}

func (s *Server) workflowAction(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id, op := r.PathValue("id"), r.PathValue("operation")
	var cfg github.Schedule
	var svc string
	var next *time.Time
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT service_id::text,config,next_at,clock_timestamp() FROM workflow_schedule WHERE id=$1 FOR UPDATE", id).Scan(&svc, &cfg, &next, &now); err != nil {
		return nil, 0, notFound("schedule not found")
	}
	if op != "pause" {
		if err := requireActiveService(ctx, tx, svc); err != nil {
			return nil, 0, err
		}
		if !s.WorkflowTargets.Allows(tx.OrgID(), cfg.Target) {
			return nil, 0, bad("workflow target is no longer approved")
		}
	}
	switch op {
	case "pause":
		if _, err := tx.Exec(ctx, `UPDATE workflow_execution SET state='skipped',finished_at=clock_timestamp() WHERE schedule_id=$1 AND state='queued'`, id); err != nil {
			return nil, 0, err
		}
		next = nil
	case "resume":
		if next == nil {
			due, err := cfg.Next(now)
			if err != nil {
				return nil, 0, bad(err.Error())
			}
			next = &due
			if _, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: github.Tick, SubjectID: id, DueAt: due}); err != nil {
				return nil, 0, err
			}
		}
	case "run":
		if next == nil {
			return nil, 0, conflict("resume the schedule first")
		}
		var busy bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM workflow_execution WHERE schedule_id=$1 AND (finished_at IS NULL OR due_at>now()-interval '10 seconds'))`, id).Scan(&busy); err != nil {
			return nil, 0, err
		}
		if busy || !next.After(now) {
			return nil, 0, conflict("a run is already due, active or just requested")
		}
		if err := github.Queue(ctx, tx, id, now, true); err != nil {
			return nil, 0, err
		}
		return map[string]string{"status": "queued"}, 202, nil
	default:
		return nil, 0, bad("expected pause, resume or run")
	}
	_, err := tx.Exec(ctx, "UPDATE workflow_schedule SET next_at=$2 WHERE id=$1", id, next)
	return map[string]any{"next_at": next}, 200, err
}

func (s *Server) previewWorkflow(_ context.Context, _ tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	q := r.URL.Query()
	cfg := github.Schedule{Cron: q.Get("cron"), Zone: q.Get("timezone")}
	next, err := cfg.Next(s.now())
	if err != nil {
		return nil, 0, bad(err.Error())
	}
	return map[string]time.Time{"next_at": next}, 200, nil
}
