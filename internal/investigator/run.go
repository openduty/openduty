package investigator

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/redact"
)

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// MaxBudget is the longest an investigation may take, whatever it was asked for.
var MaxBudget = 5 * time.Minute

// Runner carries out one investigation.
type Runner struct {
	Connectors []Connector
	Model      Model             // optional
	GitHubRepo map[string]string // service name -> repository, for the deploy list
	Log        func(format string, args ...any)
}

func (r *Runner) tools() (tools []Tool, by map[string]Connector) {
	by = map[string]Connector{}
	for _, c := range r.Connectors {
		for _, t := range c.Tools() {
			tools = append(tools, t)
			by[t.Name] = c
		}
	}
	return
}

// Investigate gathers evidence for one incident within budget and posts it. It always posts something, so what was
// looked at (and what failed) is on the incident even when nothing was found.
func (r *Runner) Investigate(ctx context.Context, d Duty, incidentID string, budget time.Duration) error {
	if budget <= 0 || budget > MaxBudget {
		budget = MaxBudget
	}
	work, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	inc, err := d.Incident(work, incidentID)
	if err != nil {
		return fmt.Errorf("reading the incident: %w", err)
	}
	tools, by := r.tools()
	_, hasGitHub := by["github_deployments"]
	var calls []Call
	var items []Finding
	if r.Model != nil {
		c, dropped, err := ModelPlan(work, r.Model, inc, tools)
		switch {
		case err != nil:
			items = append(items, Finding{Title: "The model could not choose checks", Source: "investigator", Text: "Fell back to choosing checks from the alert labels. " + redact.Truncate(redact.String(err.Error()), 200)})
		default:
			calls = c
			if dropped > 0 {
				items = append(items, Finding{Title: "Ignored requests for tools that are not offered", Source: "investigator", Text: fmt.Sprintf("%d requested calls were not on the list of read tools, or had arguments that are not allowed, and were not run.", dropped)})
			}
		}
	}
	if len(calls) == 0 { // no model, a model that failed, or one whose every request was refused
		calls = RulePlan(inc, tools, hasGitHub && r.GitHubRepo[inc.Service] != "")
	}
	var findings []Finding
	stopped := false
	for _, c := range calls {
		if work.Err() != nil {
			stopped = true
			break
		}
		conn := by[c.Tool]
		if c.Tool == "github_deployments" {
			c.Args = map[string]string{"_service": inc.Service}
		}
		cctx, ccancel := context.WithTimeout(work, callTimeout)
		f, err := conn.Call(cctx, c, inc.Started)
		ccancel()
		if err != nil {
			if f.Title == "" {
				f.Title, f.Source = c.Tool, strings.SplitN(c.Tool, "_", 2)[0]
				f.Query = describe(c)
			}
			f.Text = "Did not complete: " + redact.Truncate(redact.String(err.Error()), 300)
			if errors.Is(cctx.Err(), context.DeadlineExceeded) {
				f.Text = "Did not complete: no answer within the time allowed for one check"
			}
		}
		findings = append(findings, f)
		items = append(items, f)
	}
	if stopped {
		items = append(items, Finding{Title: "Stopped: the time budget was used", Source: "investigator", Text: fmt.Sprintf("The investigation was limited to %s; the checks above are all that finished.", budget.Round(time.Second))})
	}
	items = append(items, inc.Changes...)
	modelName := ""
	if r.Model != nil && len(findings) > 0 && work.Err() == nil {
		if text, err := ModelSummary(work, r.Model, inc, append(append([]Finding(nil), findings...), inc.Changes...)); err == nil && text != "" {
			items = append(items, Finding{Title: "Summary written by a model", Source: "model", Text: text})
			modelName = r.Model.Name()
		}
	}
	if len(findings) == 0 {
		items = append(items, Finding{Title: "Nothing to check", Source: "investigator", Text: "The alert carried no labels this investigator knows how to use (namespace, pod, job), and no checks are configured for the service."})
	}
	if len(items) > maxItems {
		items = append(items[:maxItems-1], Finding{Title: "More results were left out", Source: "investigator", Text: "The limit of results per post was reached."})
	}
	post, pcancel := context.WithTimeout(ctx, 20*time.Second) // posting is not part of the budget that may be used up
	defer pcancel()
	return d.PostEvidence(post, incidentID, summarise(findings, len(inc.Changes)), modelName, items)
}

const maxItems = 20

func describe(c Call) string {
	keys := make([]string, 0, len(c.Args))
	for k := range c.Args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, k+"="+shorten(c.Args[k], 120))
	}
	return c.Tool + " " + strings.Join(parts, " ")
}

func summarise(findings []Finding, changes int) string {
	if len(findings) == 0 {
		return "No checks were run."
	}
	counts := map[string]int{}
	failed := 0
	for _, f := range findings {
		counts[f.Source]++
		if strings.HasPrefix(f.Text, "Did not complete") {
			failed++
		}
	}
	srcs := make([]string, 0, len(counts))
	for s, n := range counts {
		srcs = append(srcs, fmt.Sprintf("%s %d", s, n))
	}
	sort.Strings(srcs)
	s := fmt.Sprintf("Ran %d read-only checks (%s)", len(findings), strings.Join(srcs, ", "))
	if failed > 0 {
		s += fmt.Sprintf("; %d did not complete", failed)
	}
	if changes > 0 {
		s += fmt.Sprintf("; %d recent changes listed", changes)
	}
	return s + ". Machine-gathered: check the query on each item."
}
