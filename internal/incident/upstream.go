package incident

import (
	"context"
	"errors"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

// TimerUpstreamRelease fires when a failure held for an upstream outage should be re-checked: shortly after the
// upstream recovers, or at the maximum hold time, whichever comes first.
const TimerUpstreamRelease = "upstream_release"

const maxDependencyDepth = 8

// Upstream names a service that is failing and that another service depends on.
type Upstream struct {
	ID, Name, IncidentID string
}

func (e *Engine) upstreamGrace() time.Duration {
	if e.UpstreamGrace > 0 {
		return e.UpstreamGrace
	}
	return 2 * time.Minute
}

// activeUpstreams returns the services a service depends on, directly or through other services, that have an
// incident someone is being paged for (triggered or acknowledged), or that is itself held back for an outage further
// up and will be paged if that outage ends with it still failing. Counting the second kind makes the result
// independent of the order in which two linked held failures are re-checked. A failure held for planned maintenance
// does not count: nobody is being paged for it. Cycles cannot be created through the API, but the walk is bounded
// and cycle-safe regardless.
func activeUpstreams(ctx context.Context, tx tenancy.TenantTx, serviceID string) ([]Upstream, error) {
	rows, err := tx.Query(ctx, `
	  WITH RECURSIVE up(id, depth) AS (
	    SELECT upstream_id, 1 FROM service_dependency WHERE service_id = $1::uuid
	    UNION
	    SELECT d.upstream_id, up.depth + 1 FROM service_dependency d JOIN up ON d.service_id = up.id WHERE up.depth < $2
	  )
	  SELECT DISTINCT ON (s.id) s.id::text, s.name, i.id::text
	    FROM up JOIN service s ON s.id = up.id
	    JOIN incident i ON i.service_id = s.id
	      AND (i.state IN ('triggered','acknowledged') OR (i.state = 'maintenance' AND i.held_by = 'upstream'))
	   WHERE s.id <> $1::uuid
	   ORDER BY s.id, i.triggered_at`, serviceID, maxDependencyDepth)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Upstream
	for rows.Next() {
		var u Upstream
		if err := rows.Scan(&u.ID, &u.Name, &u.IncidentID); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func upstreamDetail(hits []Upstream, until time.Time) map[string]any {
	ups := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		ups = append(ups, map[string]any{"service": h.Name, "service_id": h.ID, "incident_id": h.IncidentID})
	}
	return map[string]any{"reason": "upstream", "upstream": ups, "until": until}
}

// holdForUpstream moves an already-held incident (its maintenance window just ended) to being held for an upstream
// outage instead of paging it now.
func (e *Engine) holdForUpstream(ctx context.Context, tx tenancy.TenantTx, r incidentRow, hits []Upstream, why string) error {
	var until time.Time
	if err := tx.QueryRow(ctx, `SELECT now() + make_interval(secs => hold_max_seconds) FROM service WHERE id = $1::uuid`, r.ServiceID).Scan(&until); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE incident SET held_by = 'upstream', held_until = $2 WHERE id = $1::uuid AND state = 'maintenance'`, r.ID, until); err != nil {
		return err
	}
	d := upstreamDetail(hits, until)
	d["after"] = why
	if err := addEvent(ctx, tx, r.ID, "held", "system", d); err != nil {
		return err
	}
	_, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: TimerUpstreamRelease, SubjectID: r.ID, DueAt: until, MaxAttempts: 5,
		DedupeKey: "upstream:" + r.ID})
	return err
}

// handleUpstreamRelease re-evaluates a failure held for an upstream outage. It pages (once: the transition from held
// to triggered happens under the incident's row lock) when the upstream has recovered or the hold has run out and the
// failure is still open. A failure that recovered meanwhile was already resolved by its own recovery alert.
func (e *Engine) handleUpstreamRelease(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
	r, err := lockIncident(ctx, h.Tx, h.Timer.SubjectID)
	if errors.Is(err, ErrNotFound) {
		return timerq.Done, nil
	}
	if err != nil {
		return timerq.Done, err
	}
	if r.State != "maintenance" || r.HeldBy != "upstream" {
		return timerq.Done, nil
	}
	var now, until time.Time
	if err := h.Tx.QueryRow(ctx, `SELECT now(), held_until FROM incident WHERE id = $1::uuid`, r.ID).Scan(&now, &until); err != nil {
		return timerq.Done, err
	}
	hits, err := activeUpstreams(ctx, h.Tx, r.ServiceID)
	if err != nil {
		return timerq.Done, err
	}
	switch {
	case len(hits) == 0:
		return timerq.Done, e.promote(ctx, h.Tx, r, "upstream recovered and this service is still failing")
	case !until.After(now):
		return timerq.Done, e.promote(ctx, h.Tx, r, "maximum hold time reached while upstream is still failing")
	default:
		return timerq.RescheduleAt(until), nil
	}
}

// upstreamMayHaveRecovered is called when an incident resolves. Failures held for an upstream outage whose upstreams
// are all clear are re-checked after a short grace period, which gives a dependent service time to recover by itself.
func (e *Engine) upstreamMayHaveRecovered(ctx context.Context, tx tenancy.TenantTx) error {
	rows, err := tx.Query(ctx, `SELECT id::text, service_id::text FROM incident WHERE state = 'maintenance' AND held_by = 'upstream'`)
	if err != nil {
		return err
	}
	type held struct{ id, svc string }
	var hs []held
	for rows.Next() {
		var x held
		if err := rows.Scan(&x.id, &x.svc); err != nil {
			rows.Close()
			return err
		}
		hs = append(hs, x)
	}
	rows.Close()
	for _, x := range hs {
		hits, err := activeUpstreams(ctx, tx, x.svc)
		if err != nil {
			return err
		}
		if len(hits) > 0 {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE timer SET due_at = least(due_at, now() + make_interval(secs => $3::float8))
		                            WHERE kind = $1 AND subject_id = $2::uuid AND (claimed_until IS NULL OR claimed_until < now())`,
			TimerUpstreamRelease, x.id, e.upstreamGrace().Seconds()); err != nil {
			return err
		}
	}
	return nil
}
