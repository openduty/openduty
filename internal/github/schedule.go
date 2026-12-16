package github

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/heartbeat"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
	"github.com/robfig/cron/v3"
)

const Tick = "workflow_tick"
const Execute = "workflow_execute"

type Schedule struct {
	Target
	Cron    string            `json:"cron"`
	Zone    string            `json:"timezone"`
	Inputs  map[string]string `json:"inputs"`
	Grace   int               `json:"grace_seconds"`
	Runtime int               `json:"runtime_seconds"`
	Retries int               `json:"retries"`
}

func (s Schedule) Next(now time.Time) (time.Time, error) {
	if len(s.Cron) > 160 || len(strings.Fields(s.Cron)) != 5 || strings.ContainsAny(s.Cron, "@=") || s.Zone == "" || s.Zone == "Local" {
		return time.Time{}, errors.New("use five cron fields and an IANA timezone")
	}
	loc, err := time.LoadLocation(s.Zone)
	if err != nil {
		return time.Time{}, errors.New("invalid timezone")
	}
	expr, err := cron.ParseStandard(s.Cron)
	if err != nil {
		return time.Time{}, errors.New("invalid cron expression")
	}
	next := expr.Next(now.In(loc))
	if next.IsZero() {
		return next, errors.New("no upcoming execution")
	}
	return next.UTC(), nil
}

type Targets []Target

func (ts Targets) Allows(org string, t Target) bool {
	t.Org = org
	for _, a := range ts {
		if t == a && a.Valid() {
			return true
		}
	}
	return false
}

func Queue(ctx context.Context, tx tenancy.TenantTx, id string, due time.Time, manual bool) error {
	var run string
	err := tx.QueryRow(ctx, `INSERT INTO workflow_execution(org_id,schedule_id,due_at,manual) VALUES(app_org_id(),$1,$2,$3) ON CONFLICT DO NOTHING RETURNING id::text`, id, due, manual).Scan(&run)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = timerq.Schedule(ctx, tx, timerq.Spec{Kind: Execute, SubjectID: run})
	return err
}

type Scheduler struct {
	Targets Targets
	Client  *Client
	Engine  *incident.Engine
}

func (s Scheduler) Tick(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
	tx, id := h.Tx, h.Timer.SubjectID
	var cfg Schedule
	var now time.Time
	var next *time.Time
	var active bool
	err := tx.QueryRow(ctx, `SELECT w.config,w.next_at,now(),s.archived_at IS NULL FROM workflow_schedule w JOIN service s ON s.id=w.service_id WHERE w.id=$1 FOR UPDATE OF w`, id).Scan(&cfg, &next, &now, &active)
	if err != nil {
		return timerq.Done, err
	}
	if next == nil || next.After(now) {
		return timerq.Done, nil
	}
	if active {
		if err := Queue(ctx, tx, id, *next, false); err != nil {
			return timerq.Done, err
		}
	}
	following, err := cfg.Next(now)
	if err != nil {
		return timerq.Done, err
	}
	_, err = tx.Exec(ctx, "UPDATE workflow_schedule SET next_at=$2 WHERE id=$1", id, following)
	return timerq.RescheduleAt(following), err
}

type execution struct {
	ID, ScheduleID, Service, Name, State string
	Config                               Schedule
	Attempts                             int
	Now, Due                             time.Time
	Deadline                             *time.Time
	Paused, Archived                     bool
}

// Lock the schedule before the run so simultaneous callbacks and deadlines
// cannot apply out-of-order incident transitions.
func load(ctx context.Context, tx tenancy.TenantTx, id string) (execution, error) {
	var r execution
	err := tx.QueryRow(ctx, `SELECT w.id::text,w.service_id::text,w.name,w.config,w.next_at IS NULL,s.archived_at IS NOT NULL,clock_timestamp()
 FROM workflow_schedule w JOIN service s ON s.id=w.service_id WHERE w.id=$1 FOR UPDATE OF w`, id).Scan(&r.ScheduleID, &r.Service, &r.Name, &r.Config, &r.Paused, &r.Archived, &r.Now)
	return r, err
}

func (r execution) finish(ctx context.Context, tx tenancy.TenantTx, eng *incident.Engine, state string) error {
	var latest bool
	err := tx.QueryRow(ctx, `UPDATE workflow_execution SET state=$2,deadline=NULL,finished_at=clock_timestamp() WHERE id=$1
 RETURNING NOT EXISTS(SELECT FROM workflow_execution newer WHERE newer.schedule_id=$3 AND newer.due_at>$4 AND newer.finished_at IS NOT NULL AND newer.state<>'skipped')`, r.ID, state, r.ScheduleID, r.Due).Scan(&latest)
	if err != nil || !latest || state == "skipped" || r.Archived {
		return err
	}
	a := incident.AlertIn{Source: "heartbeat", DedupKey: "workflow:" + r.ScheduleID, Action: "trigger", Severity: "critical", Summary: fmt.Sprintf("GitHub Actions: %s (%s)", r.Name, strings.ReplaceAll(state, "_", " "))}
	if state == "success" {
		a.Action = "resolve"
	}
	_, err = eng.Ingest(ctx, tx, r.Service, a)
	return err
}

func (s Scheduler) Execute(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
	tx, id := h.Tx, h.Timer.SubjectID
	var sid string
	if err := tx.QueryRow(ctx, "SELECT schedule_id::text FROM workflow_execution WHERE id=$1", id).Scan(&sid); err != nil {
		return timerq.Done, err
	}
	r, err := load(ctx, tx, sid)
	if err != nil {
		return timerq.Done, err
	}
	r.ID = id
	if err := tx.QueryRow(ctx, "SELECT state,attempts,due_at,deadline FROM workflow_execution WHERE id=$1", id).Scan(&r.State, &r.Attempts, &r.Due, &r.Deadline); err != nil {
		return timerq.Done, err
	}
	finish := func(state string) (timerq.Outcome, error) { return timerq.Done, r.finish(ctx, tx, s.Engine, state) }
	switch r.State {
	case "waiting", "running":
		if r.Deadline.After(r.Now) {
			return timerq.RescheduleAt(*r.Deadline), nil
		}
		if r.State == "running" {
			return finish("overrun")
		}
		return finish("no_start")
	case "queued":
	default:
		return timerq.Done, nil
	}
	if r.Archived || r.Paused {
		return finish("skipped")
	}
	// A reclaimed dispatch lease may have sent a POST before its transaction
	// rolled back. Only deliberate reschedules reset the lease attempt count.
	if h.Timer.Attempts > 1 {
		return finish("dispatch_uncertain")
	}
	cfg := r.Config
	if r.Attempts == 0 && r.Now.Sub(r.Due) > time.Duration(cfg.Grace)*time.Second {
		return finish("missed")
	}
	if !s.Targets.Allows(tx.OrgID(), cfg.Target) {
		return finish("not_authorized")
	}
	if _, err := tx.Exec(ctx, "UPDATE workflow_execution SET attempts=attempts+1 WHERE id=$1", id); err != nil {
		return timerq.Done, err
	}
	run, reason := s.Client.Dispatch(ctx, cfg.Target, cfg.Inputs)
	if reason != "" {
		if (reason == "unavailable" || reason == "authentication_failed") && r.Attempts < cfg.Retries {
			return timerq.RescheduleAfter(5 * time.Second << r.Attempts), nil
		}
		return finish(reason)
	}
	var deadline time.Time
	err = tx.QueryRow(ctx, `UPDATE workflow_execution SET github_id=$2,state='waiting',deadline=clock_timestamp()+make_interval(secs=>$3) WHERE id=$1 RETURNING deadline`, id, run, cfg.Grace).Scan(&deadline)
	return timerq.RescheduleAt(deadline), err
}

func Ping(ctx context.Context, store *tenancy.Store, eng *incident.Engine, token, kind, body string) (heartbeat.PingResult, error) {
	var out heartbeat.PingResult
	parts := strings.Split(token, "_")
	if len(parts) != 4 || uuid.Validate(parts[1]) != nil || len(parts[2]) != 64 {
		return out, nil
	}
	run, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || run <= 0 {
		return out, nil
	}
	err = store.InTenant(ctx, parts[1], "", func(tx tenancy.TenantTx) error {
		var sid string
		if err := tx.QueryRow(ctx, "SELECT id::text FROM workflow_schedule WHERE token_hash=$1", heartbeat.HashToken(strings.Join(parts[:3], "_"))).Scan(&sid); err != nil {
			return err
		}
		out = heartbeat.PingResult{Found: true, OrgID: tx.OrgID()}
		if kind == "fail" {
			kind = "failure"
			if strings.HasPrefix(body, "cancelled ") {
				kind = "cancelled"
			}
		}
		return record(ctx, tx, eng, sid, run, kind)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return heartbeat.PingResult{}, nil
	}
	return out, err
}

func record(ctx context.Context, tx tenancy.TenantTx, eng *incident.Engine, sid string, run int64, kind string) error {
	r, err := load(ctx, tx, sid)
	if err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, "SELECT id::text,state,due_at FROM workflow_execution WHERE schedule_id=$1 AND github_id=$2", sid, run).Scan(&r.ID, &r.State, &r.Due); err != nil {
		return err
	}

	switch r.State {
	case "waiting", "running", "overrun", "no_start":
	default:
		return nil
	}
	if kind == "start" {
		if r.State != "waiting" {
			return nil
		}
		var deadline time.Time
		err := tx.QueryRow(ctx, `UPDATE workflow_execution SET state='running',started_at=clock_timestamp(),deadline=clock_timestamp()+make_interval(secs=>$2) WHERE id=$1 RETURNING deadline`, r.ID, r.Config.Runtime).Scan(&deadline)
		if err != nil {
			return err
		}
		// The start timer will rearm itself unless runtime expires sooner.
		if r.Config.Runtime >= r.Config.Grace {
			return nil
		}
		_, err = timerq.Schedule(ctx, tx, timerq.Spec{Kind: Execute, SubjectID: r.ID, DueAt: deadline})
		return err
	}
	return r.finish(ctx, tx, eng, kind)
}

// A cancelled runner may never reach the final heartbeat step. For signed
// workflow_run deliveries, look up only runs dispatched by this installation.
func (h *Handler) scheduledFailure(ctx context.Context, ev event) (bool, error) {
	w := ev.WorkflowRun
	if w.ID <= 0 || (w.Conclusion != "cancelled" && !failing[w.Conclusion]) {
		return false, nil
	}
	seen := map[string]bool{}
	for _, t := range h.Targets {
		if seen[t.Org] || t.Installation != ev.Installation.ID || !strings.EqualFold(t.Repo, ev.Repository.FullName) {
			continue
		}
		seen[t.Org] = true
		found := false
		err := h.Store.InTenant(ctx, t.Org, "", func(tx tenancy.TenantTx) error {
			var sid string
			err := tx.QueryRow(ctx, `SELECT w.id::text FROM workflow_schedule w JOIN workflow_execution e ON e.schedule_id=w.id
 WHERE e.github_id=$1 AND w.config->>'installation_id'=$2 AND lower(w.config->>'repository')=lower($3)`, w.ID, strconv.FormatInt(t.Installation, 10), t.Repo).Scan(&sid)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			found = true
			return record(ctx, tx, h.Engine, sid, w.ID, w.Conclusion)
		})
		if found || err != nil {
			return found, err
		}
	}
	return false, nil
}
