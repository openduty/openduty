package related

import (
	"context"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
)

// SignalCount is how people decided about suggestions that included one signal.
type SignalCount struct {
	Signal    string  `json:"signal"`
	Linked    int     `json:"linked"`
	Dismissed int     `json:"dismissed"`
	Accepted  float64 `json:"accepted"` // linked / (linked + dismissed); 0 when nothing was decided
}

// Report is the record of how well the suggestions did, taken from what people decided about them. Every link or
// dismissal stores the reasons the rules gave at that time, so the organization's own decisions are the evaluation.
type Report struct {
	Since time.Time `json:"since"`
	// Suggested pairs people decided about.
	Accepted  int `json:"accepted"`  // linked, and the rules had suggested it
	Dismissed int `json:"dismissed"` // marked not related, and the rules had suggested it
	// Pairs people linked that the rules had not suggested: what the rules miss.
	LinkedByHand int `json:"linked_by_hand"`
	// Share of decided suggestions that people accepted; 0 when none were decided.
	AcceptanceRate float64       `json:"acceptance_rate"`
	Signals        []SignalCount `json:"signals"`
	Merges         int           `json:"merges"`   // merges made, including ones that have since ended
	Unmerged       int           `json:"unmerged"` // merges a person undid (the rest ended when the primary resolved)
}

// Evaluate summarizes the decisions made since a time. It reads only this organization's rows.
func Evaluate(ctx context.Context, tx tenancy.TenantTx, since time.Time) (Report, error) {
	rep := Report{Since: since, Signals: []SignalCount{}}
	if err := tx.QueryRow(ctx, `SELECT
	      count(*) FILTER (WHERE state = 'linked'    AND jsonb_array_length(reasons) > 0),
	      count(*) FILTER (WHERE state = 'dismissed' AND jsonb_array_length(reasons) > 0),
	      count(*) FILTER (WHERE state = 'linked'    AND jsonb_array_length(reasons) = 0)
	    FROM incident_link WHERE decided_at >= $1`, since).Scan(&rep.Accepted, &rep.Dismissed, &rep.LinkedByHand); err != nil {
		return rep, err
	}
	if n := rep.Accepted + rep.Dismissed; n > 0 {
		rep.AcceptanceRate = float64(rep.Accepted) / float64(n)
	}
	rows, err := tx.Query(ctx, `SELECT r->>'signal', count(*) FILTER (WHERE l.state = 'linked'), count(*) FILTER (WHERE l.state = 'dismissed')
	    FROM incident_link l CROSS JOIN LATERAL jsonb_array_elements(l.reasons) r
	    WHERE l.decided_at >= $1 GROUP BY 1 ORDER BY 1`, since)
	if err != nil {
		return rep, err
	}
	defer rows.Close()
	for rows.Next() {
		var c SignalCount
		if err := rows.Scan(&c.Signal, &c.Linked, &c.Dismissed); err != nil {
			return rep, err
		}
		if n := c.Linked + c.Dismissed; n > 0 {
			c.Accepted = float64(c.Linked) / float64(n)
		}
		rep.Signals = append(rep.Signals, c)
	}
	if err := rows.Err(); err != nil {
		return rep, err
	}
	rows.Close()
	return rep, tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE kind = 'merged_into'), count(*) FILTER (WHERE kind = 'unmerged')
	    FROM incident_event WHERE kind IN ('merged_into','unmerged') AND ts >= $1`, since).Scan(&rep.Merges, &rep.Unmerged)
}
