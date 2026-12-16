// Package github processes signed GitHub webhooks and dispatches approved workflows.
package github

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/investigate"
	"github.com/openduty/openduty/internal/redact"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

const TimerEvidence = "github_evidence"

// VerifySignature checks X-Hub-Signature-256 over the raw body.
func VerifySignature(secret string, body []byte, header string) bool {
	if secret == "" || !strings.HasPrefix(header, "sha256=") {
		return false
	}
	got, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hmac.Equal(got, m.Sum(nil))
}

type repoRef struct {
	FullName string `json:"full_name"`
}

type event struct {
	Action       string  `json:"action"`
	Repository   repoRef `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	WorkflowRun *struct {
		ID         int64  `json:"id"`
		WorkflowID int64  `json:"workflow_id"`
		Name       string `json:"name"`
		HeadBranch string `json:"head_branch"`
		Conclusion string `json:"conclusion"`
		HTMLURL    string `json:"html_url"`
	} `json:"workflow_run"`
	CheckRun *struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		Conclusion string `json:"conclusion"`
		HTMLURL    string `json:"html_url"`
		CheckSuite struct {
			HeadBranch string `json:"head_branch"`
		} `json:"check_suite"`
	} `json:"check_run"`
}

// Handler receives webhooks.
type Handler struct {
	Targets Targets
	Store   *tenancy.Store
	Engine  *incident.Engine
	Secret  string
}

// Result describes what a delivery did, for the HTTP layer and tests.
type Result struct {
	Action     string // triggered | resolved | ignored
	IncidentID string
}

var failing = map[string]bool{"failure": true, "timed_out": true, "startup_failure": true}

// Handle processes one verified webhook delivery.
func (h *Handler) Handle(ctx context.Context, eventType string, body []byte) (Result, error) {
	var ev event
	if err := json.Unmarshal(body, &ev); err != nil {
		return Result{}, fmt.Errorf("github: bad payload: %w", err)
	}
	var (
		key, title, link, branch, conclusion string
		runID                                int64
	)
	switch eventType {
	case "workflow_run":
		w := ev.WorkflowRun
		if w == nil || ev.Action != "completed" {
			return Result{Action: "ignored"}, nil
		}
		if handled, err := h.scheduledFailure(ctx, ev); err != nil || handled {
			return Result{Action: "scheduled"}, err
		}
		key = fmt.Sprintf("github:%s:%s:wf%d", ev.Repository.FullName, w.HeadBranch, w.WorkflowID)
		title = fmt.Sprintf("%s: workflow %q failed on %s", ev.Repository.FullName, w.Name, w.HeadBranch)
		link, branch, conclusion, runID = w.HTMLURL, w.HeadBranch, w.Conclusion, w.ID
	case "check_run":
		c := ev.CheckRun
		if c == nil || ev.Action != "completed" {
			return Result{Action: "ignored"}, nil
		}
		key = fmt.Sprintf("github:%s:%s:check:%s", ev.Repository.FullName, c.CheckSuite.HeadBranch, c.Name)
		title = fmt.Sprintf("%s: check %q failed on %s", ev.Repository.FullName, c.Name, c.CheckSuite.HeadBranch)
		link, branch, conclusion = c.HTMLURL, c.CheckSuite.HeadBranch, c.Conclusion
	default:
		return Result{Action: "ignored"}, nil
	}
	_ = branch
	org, svc, ok, err := h.Store.ResolveGitHubRoute(ctx, ev.Installation.ID, ev.Repository.FullName)
	if err != nil {
		return Result{}, err
	}
	if !ok {
		return Result{Action: "ignored"}, nil // no route configured: not an error, just not paged
	}
	var res Result
	err = h.Store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		switch {
		case failing[conclusion]:
			payload, _ := json.Marshal(map[string]any{"url": link, "repo": ev.Repository.FullName, "branch": branch})
			r, err := h.Engine.Ingest(ctx, tx, svc, incident.AlertIn{Action: "trigger", Source: "github", DedupKey: key,
				Severity: "error", Summary: title, Payload: payload})
			if err != nil {
				return err
			}
			res = Result{Action: "triggered", IncidentID: r.IncidentID}
			if r.IncidentID != "" && runID != 0 && r.Status == "triggered" {
				p, _ := json.Marshal(map[string]any{"installation": ev.Installation.ID, "repo": ev.Repository.FullName, "run_id": runID})
				_, err = timerq.Schedule(ctx, tx, timerq.Spec{Kind: TimerEvidence, SubjectID: r.IncidentID, Payload: json.RawMessage(p),
					Delay: 0, MaxAttempts: 3, DedupeKey: "ghev:" + r.IncidentID})
			}
			return err
		case conclusion == "success":
			// A later green run on the same branch and workflow/check resolves it.
			r, err := h.Engine.Ingest(ctx, tx, svc, incident.AlertIn{Action: "resolve", Source: "github", DedupKey: key})
			if err != nil {
				return err
			}
			res = Result{Action: "resolved", IncidentID: r.IncidentID}
			return nil
		default: // cancelled, skipped, neutral...: neither pages nor clears
			res = Result{Action: "ignored"}
			return nil
		}
	})
	return res, err
}

// API is the slice of the GitHub REST API we read.
type API interface {
	FailedJobs(ctx context.Context, installation int64, repo string, runID int64) ([]Job, error)
	JobLog(ctx context.Context, installation int64, repo string, jobID int64) (string, error)
}

// Job is a failed job with its failed steps.
type Job struct {
	ID          int64
	Name        string
	FailedSteps []string
}

var errorWords = []string{"error", "fail", "fatal", "panic", "exception", "traceback", "exit code", "cannot", "undefined"}

// ExtractErrors returns up to maxLines lines that look like errors, in order,
// from the log tail, redacted. If none match, the last few lines are used.
func ExtractErrors(log string, maxLines int) []string {
	lines := strings.Split(log, "\n")
	if len(lines) > 2000 {
		lines = lines[len(lines)-2000:]
	}
	var hits []string
	for _, l := range lines {
		ll := strings.ToLower(l)
		for _, w := range errorWords {
			if strings.Contains(ll, w) {
				hits = append(hits, redact.Truncate(redact.String(strings.TrimSpace(l)), 300))
				break
			}
		}
	}
	if len(hits) == 0 {
		for _, l := range lines {
			if s := strings.TrimSpace(l); s != "" {
				hits = append(hits, redact.Truncate(redact.String(s), 300))
			}
		}
	}
	if len(hits) > maxLines {
		hits = hits[len(hits)-maxLines:]
	}
	return hits
}

// EvidenceHandler collects the failing step and error lines for an incident.
func EvidenceHandler(api API) timerq.Handler {
	return func(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
		var p struct {
			Installation int64  `json:"installation"`
			Repo         string `json:"repo"`
			RunID        int64  `json:"run_id"`
		}
		if err := json.Unmarshal(h.Timer.Payload, &p); err != nil {
			return timerq.Done, nil
		}
		jobs, err := api.FailedJobs(ctx, p.Installation, p.Repo, p.RunID)
		if err != nil {
			return timerq.Done, err // retried with backoff
		}
		type jobEv struct {
			Job    string   `json:"job"`
			Steps  []string `json:"failed_steps"`
			Errors []string `json:"error_lines,omitempty"`
		}
		var out []jobEv
		for i, j := range jobs {
			ev := jobEv{Job: j.Name, Steps: j.FailedSteps}
			if i < 3 { // bound the work per incident
				if log, err := api.JobLog(ctx, p.Installation, p.Repo, j.ID); err == nil {
					ev.Errors = ExtractErrors(log, 15)
				}
			}
			out = append(out, ev)
		}
		if len(out) == 0 {
			return timerq.Done, nil
		}
		if _, err := investigate.Capture(ctx, h.Tx, h.Timer.SubjectID, "github_actions", map[string]any{"jobs": out}); err != nil {
			return timerq.Done, err
		}
		_, err = h.Tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, detail_json) VALUES ($1::uuid,$2::uuid,'enrichment','github',$3::jsonb)`,
			h.Tx.OrgID(), h.Timer.SubjectID, mustJSON(map[string]any{"summary": fmt.Sprintf("%d failed job(s); see evidence", len(out))}))
		return timerq.Done, err
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func stringsReader(s string) *strings.Reader { return strings.NewReader(s) }
