package investigate

import (
	"context"
	"fmt"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
)

// History surfaces prior incidents on the same fingerprint, with the
// resolution notes people wrote. If this fired in September and someone
// recorded the fix, that beats anything a model will produce, and it is pure SQL.
type History struct{}

func (History) Name() string          { return "history" }
func (History) Applies(Incident) bool { return true }

func (History) Collect(ctx context.Context, tx tenancy.TenantTx, inc Incident) (Evidence, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, title, triggered_at, resolved_at, coalesce(resolution_note,'')
	                              FROM incident WHERE fingerprint = $1 AND id <> $2::uuid AND state <> 'suppressed'
	                              ORDER BY triggered_at DESC LIMIT 5`, inc.Fingerprint, inc.ID)
	if err != nil {
		return Evidence{}, err
	}
	defer rows.Close()
	type prior struct {
		ID         string     `json:"id"`
		Title      string     `json:"title"`
		At         time.Time  `json:"triggered_at"`
		ResolvedAt *time.Time `json:"resolved_at,omitempty"`
		Note       string     `json:"resolution_note,omitempty"`
	}
	var ps []prior
	lastNote := ""
	for rows.Next() {
		var p prior
		if err := rows.Scan(&p.ID, &p.Title, &p.At, &p.ResolvedAt, &p.Note); err != nil {
			return Evidence{}, err
		}
		if lastNote == "" && p.Note != "" {
			lastNote = fmt.Sprintf("last fixed %s: %s", p.At.Format("2006-01-02"), p.Note)
		}
		ps = append(ps, p)
	}
	if err := rows.Err(); err != nil {
		return Evidence{}, err
	}
	if len(ps) == 0 {
		return Evidence{}, ErrNothing
	}
	sum := fmt.Sprintf("seen %d time(s) before", len(ps))
	if lastNote != "" {
		sum += "; " + lastNote
	}
	return Evidence{Body: map[string]any{"prior_incidents": ps}, Summary: sum}, nil
}

// Related lists other open incidents on the same service right now.
type Related struct{}

func (Related) Name() string          { return "related" }
func (Related) Applies(Incident) bool { return true }

func (Related) Collect(ctx context.Context, tx tenancy.TenantTx, inc Incident) (Evidence, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, title, state, triggered_at FROM incident
	                              WHERE service_id = $1::uuid AND id <> $2::uuid AND state IN ('triggered','acknowledged')
	                              ORDER BY triggered_at DESC LIMIT 10`, inc.ServiceID, inc.ID)
	if err != nil {
		return Evidence{}, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var id, title, state string
		var at time.Time
		if err := rows.Scan(&id, &title, &state, &at); err != nil {
			return Evidence{}, err
		}
		out = append(out, map[string]any{"id": id, "title": title, "state": state, "triggered_at": at})
	}
	if err := rows.Err(); err != nil {
		return Evidence{}, err
	}
	if len(out) == 0 {
		return Evidence{}, ErrNothing
	}
	return Evidence{Body: map[string]any{"open_incidents": out}, Summary: fmt.Sprintf("%d other open incident(s) on this service", len(out))}, nil
}
