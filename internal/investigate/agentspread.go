package investigate

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
)

// AgentSpread answers the first question an on-call asks about a failing
// check: is it everywhere, or only from some vantage points? It reads the
// latest per-agent state; it neither runs checks nor calls anything external.
type AgentSpread struct{}

func (AgentSpread) Name() string { return "agent_spread" }

func (AgentSpread) Applies(Incident) bool { return true }

func checkIDFromDedup(key string) string {
	k := strings.TrimPrefix(key, "check:")
	return strings.TrimSuffix(k, ":partial")
}

func (AgentSpread) Collect(ctx context.Context, tx tenancy.TenantTx, inc Incident) (Evidence, error) {
	var key string
	if err := tx.QueryRow(ctx, `SELECT dedup_key FROM alert WHERE incident_id = $1::uuid AND dedup_key LIKE 'check:%' ORDER BY received_at DESC LIMIT 1`,
		inc.ID).Scan(&key); err != nil {
		return Evidence{}, ErrNothing // not a check-born incident
	}
	checkID := checkIDFromDedup(key)
	rows, err := tx.Query(ctx, `
	  SELECT a.name, a.labels::text, s.ok, s.last_result_at, s.changed_at,
	         coalesce((SELECT r.error FROM check_result r WHERE r.check_id = s.check_id AND r.agent_id = s.agent_id AND NOT r.observation_error AND NOT r.ok AND NOT r.replayed
	                    ORDER BY r.ts DESC LIMIT 1), ''),
	         now()
	    FROM check_agent_state s JOIN agent a ON a.id = s.agent_id
	   WHERE s.check_id = $1::uuid ORDER BY a.name`, checkID)
	if err != nil {
		return Evidence{}, err
	}
	defer rows.Close()
	type vp struct {
		Agent     string `json:"agent"`
		Labels    string `json:"labels"`
		Status    string `json:"status"` // failing | passing | quiet
		LastError string `json:"last_error,omitempty"`
		Since     any    `json:"since"`
	}
	var out []vp
	var failing, passing, quiet []string
	for rows.Next() {
		var name, labels, lastErr string
		var ok bool
		var last, changed, now time.Time
		if err := rows.Scan(&name, &labels, &ok, &last, &changed, &lastErr, &now); err != nil {
			return Evidence{}, err
		}
		st := "passing"
		switch {
		case now.Sub(last) > 10*time.Minute:
			st = "quiet" // no recent result: no evidence either way
			quiet = append(quiet, name)
		case !ok:
			st = "failing"
			failing = append(failing, name)
		default:
			passing = append(passing, name)
		}
		out = append(out, vp{Agent: name, Labels: labels, Status: st, LastError: lastErr, Since: changed})
	}
	if err := rows.Err(); err != nil {
		return Evidence{}, err
	}
	if len(out) == 0 {
		return Evidence{}, ErrNothing
	}
	var verdict string
	switch {
	case len(failing) > 0 && len(passing) == 0:
		verdict = fmt.Sprintf("failing from all %d reporting vantage point(s): %s", len(failing), strings.Join(failing, ", "))
	case len(failing) > 0:
		verdict = fmt.Sprintf("failing from %s; passing from %s: likely regional or path-specific", strings.Join(failing, ", "), strings.Join(passing, ", "))
	default:
		verdict = "no vantage point is currently failing"
	}
	if len(quiet) > 0 {
		verdict += fmt.Sprintf(" (%d quiet: %s)", len(quiet), strings.Join(quiet, ", "))
	}
	return Evidence{Body: map[string]any{"check_id": checkID, "vantage_points": out, "verdict": verdict}, Summary: verdict}, nil
}
