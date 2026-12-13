package reliability

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/tenancy"
)

const (
	// SelfClearWithin is how quickly an incident must resolve, with nobody touching it, to count as self-cleared.
	SelfClearWithin = 10 * time.Minute
	// RepeatAt is how many incidents with the same title on one service make a repeat.
	RepeatAt = 3
	// MinSample is the fewest paged incidents before a service is described as noisy: a share of two is not a trend.
	MinSample = 5

	maxRepeats  = 10
	maxLinks    = 5
	maxSLOLines = 50
)

// Totals are the counts that make up a period. Every share in the report is one of these over another, and
// the denominators are shown next to it.
type Totals struct {
	Alerts      int `json:"alerts"`
	Incidents   int `json:"incidents"`
	Paged       int `json:"paged"`
	HighUrgency int `json:"high_urgency"`
	SelfCleared int `json:"self_cleared"`
	AfterHours  int `json:"after_hours"`
	StillOpen   int `json:"still_open"`
	Resolved    int `json:"resolved"`
	// ResolvedPaged is how many paged incidents are resolved: the denominator of the median time to resolve.
	ResolvedPaged int      `json:"resolved_paged"`
	MTTRMedianSec *float64 `json:"mttr_median_seconds"`
	MTTAMedianSec *float64 `json:"mtta_median_seconds"`
	AckedPaged    int      `json:"acknowledged_paged"`
}

// ServiceLine is one service's share of the period.
type ServiceLine struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Archived    bool    `json:"archived,omitempty"`
	URL         string  `json:"url"`
	ShareOfPage float64 `json:"share_of_pages"` // paged incidents here over all paged incidents, 0 to 1
	Totals
	// Note is a plain statement of what the numbers show; it never says more than they do.
	Note string `json:"note,omitempty"`
}

// Repeat is the same title on the same service, three or more times in the period.
type Repeat struct {
	ServiceID   string    `json:"service_id"`
	Service     string    `json:"service"`
	Title       string    `json:"title"`
	Count       int       `json:"count"`
	Before      int       `json:"count_previous_period"`
	First       time.Time `json:"first"`
	Last        time.Time `json:"last"`
	IncidentIDs []string  `json:"incident_ids"` // newest first, at most five
	URLs        []string  `json:"urls"`
}

// SLOLine is one objective's standing at the end of the period.
type SLOLine struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Check           string   `json:"check"`
	URL             string   `json:"url"`
	Target          float64  `json:"target"`
	WindowDays      int      `json:"window_days"`
	Events          int64    `json:"events"`
	Failed          int64    `json:"failed"`
	SLI             *float64 `json:"sli"`
	BudgetRemaining *float64 `json:"budget_remaining"`
	Met             *bool    `json:"met"`
}

// Report is everything the weekly report says.
type Report struct {
	Period   Period        `json:"period"`
	Totals   Totals        `json:"totals"`
	Previous *Totals       `json:"previous,omitempty"`
	Services []ServiceLine `json:"services"`
	Repeats  []Repeat      `json:"repeats"`
	SLOs     []SLOLine     `json:"slos"`
	// Missing lists, in words, what the numbers do not cover, so a quiet week is not mistaken for a healthy one.
	Missing []string `json:"missing"`
	// Definitions state how each count is made; they travel with the report.
	Definitions []string `json:"definitions"`
}

type Period struct {
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	TimeZone string    `json:"time_zone"`
}

// Options say what to build. BaseURL, when set, makes the links absolute.
type Options struct {
	From, To time.Time
	TimeZone string // an IANA name the database knows
	BaseURL  string
}

const incidentCTE = `WITH inc AS (
  SELECT i.id, i.service_id, i.state, i.urgency, i.triggered_at, i.acked_at, i.resolved_at,
         (i.state <> 'suppressed' AND NOT EXISTS (SELECT 1 FROM incident_event e WHERE e.incident_id = i.id AND e.kind = 'held')) AS paged,
         (extract(hour FROM i.triggered_at AT TIME ZONE $3) >= 22 OR extract(hour FROM i.triggered_at AT TIME ZONE $3) < 8
           OR extract(isodow FROM i.triggered_at AT TIME ZONE $3) IN (6, 7)) AS after_hours,
         (i.resolved_at IS NOT NULL AND i.acked_at IS NULL AND i.resolved_at - i.triggered_at <= make_interval(secs => $4)
           AND NOT EXISTS (SELECT 1 FROM incident_event e WHERE e.incident_id = i.id AND e.actor LIKE 'user:%' AND e.kind IN ('acknowledged','resolved'))) AS self_cleared
    FROM incident i WHERE i.triggered_at >= $1 AND i.triggered_at < $2)`

const ackSecs = `greatest(0, extract(epoch FROM acked_at - triggered_at))::float8`
const resSecs = `greatest(0, extract(epoch FROM resolved_at - triggered_at))::float8`

// perService reads one period grouped by service. Incidents held for maintenance or parked as flapping are in
// "incidents" but not "paged": nobody was told, so they are not load and not a response time.
func perService(ctx context.Context, tx tenancy.TenantTx, from, to time.Time, tz string) (map[string]*Totals, error) {
	rows, err := tx.Query(ctx, incidentCTE+` SELECT service_id::text, count(*), count(*) FILTER (WHERE paged),
	    count(*) FILTER (WHERE paged AND urgency = 'high'), count(*) FILTER (WHERE paged AND self_cleared),
	    count(*) FILTER (WHERE paged AND after_hours), count(*) FILTER (WHERE state IN ('triggered','acknowledged','maintenance')),
	    count(*) FILTER (WHERE state = 'resolved'),
	    count(*) FILTER (WHERE paged AND resolved_at IS NOT NULL),
	    percentile_cont(0.5) WITHIN GROUP (ORDER BY `+resSecs+`) FILTER (WHERE paged AND resolved_at IS NOT NULL),
	    count(*) FILTER (WHERE paged AND acked_at IS NOT NULL),
	    percentile_cont(0.5) WITHIN GROUP (ORDER BY `+ackSecs+`) FILTER (WHERE paged AND acked_at IS NOT NULL)
	  FROM inc GROUP BY service_id`, from, to, tz, SelfClearWithin.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*Totals{}
	for rows.Next() {
		var id string
		t := &Totals{}
		if err := rows.Scan(&id, &t.Incidents, &t.Paged, &t.HighUrgency, &t.SelfCleared, &t.AfterHours, &t.StillOpen, &t.Resolved,
			&t.ResolvedPaged, &t.MTTRMedianSec, &t.AckedPaged, &t.MTTAMedianSec); err != nil {
			return nil, err
		}
		out[id] = t
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	arows, err := tx.Query(ctx, `SELECT service_id::text, count(*) FROM alert WHERE action = 'trigger' AND received_at >= $1 AND received_at < $2 GROUP BY 1`, from, to)
	if err != nil {
		return nil, err
	}
	defer arows.Close()
	for arows.Next() {
		var id string
		var n int
		if err := arows.Scan(&id, &n); err != nil {
			return nil, err
		}
		if out[id] == nil {
			out[id] = &Totals{}
		}
		out[id].Alerts = n
	}
	return out, arows.Err()
}

// sum adds counts. The medians cannot be added, so the total's are read separately by overall().
func sum(all map[string]*Totals) Totals {
	var t Totals
	for _, s := range all {
		t.Alerts += s.Alerts
		t.Incidents += s.Incidents
		t.Paged += s.Paged
		t.HighUrgency += s.HighUrgency
		t.SelfCleared += s.SelfCleared
		t.AfterHours += s.AfterHours
		t.StillOpen += s.StillOpen
		t.Resolved += s.Resolved
		t.ResolvedPaged += s.ResolvedPaged
		t.AckedPaged += s.AckedPaged
	}
	return t
}

func overallMedians(ctx context.Context, tx tenancy.TenantTx, from, to time.Time, tz string, t *Totals) error {
	return tx.QueryRow(ctx, incidentCTE+` SELECT
	    percentile_cont(0.5) WITHIN GROUP (ORDER BY `+resSecs+`) FILTER (WHERE paged AND resolved_at IS NOT NULL),
	    percentile_cont(0.5) WITHIN GROUP (ORDER BY `+ackSecs+`) FILTER (WHERE paged AND acked_at IS NOT NULL) FROM inc`,
		from, to, tz, SelfClearWithin.Seconds()).Scan(&t.MTTRMedianSec, &t.MTTAMedianSec)
}

// Share is a over b, or zero when there is nothing to divide by.
func Share(a, b int) float64 {
	if b <= 0 {
		return 0
	}
	return float64(a) / float64(b)
}

// Note says what a service's numbers show, and no more. Volume alone is not noise: a service that pages a lot
// because it is failing a lot is a reliability problem, not a noisy one. Only incidents that cleared themselves
// without anyone acting are called likely noise, and "likely" stays because OpenDuty has no way to confirm it.
func Note(t Totals, share float64) string {
	var parts []string
	if t.Paged >= MinSample && Share(t.SelfCleared, t.Paged) >= 0.5 {
		parts = append(parts, fmt.Sprintf("%d of %d pages cleared on their own within %d minutes with nobody acting: likely noise (not confirmed)", t.SelfCleared, t.Paged, int(SelfClearWithin.Minutes())))
	}
	if t.Paged >= MinSample && share >= 0.3 {
		parts = append(parts, fmt.Sprintf("%.0f%% of all pages this period", share*100))
	}
	if t.Paged >= MinSample && Share(t.AfterHours, t.Paged) >= 0.5 {
		parts = append(parts, fmt.Sprintf("%d of %d pages fell outside working hours", t.AfterHours, t.Paged))
	}
	return strings.Join(parts, "; ")
}

// Build computes the report for a period inside a tenant transaction.
func Build(ctx context.Context, tx tenancy.TenantTx, o Options) (*Report, error) {
	rep := &Report{Period: Period{From: o.From.UTC(), To: o.To.UTC(), TimeZone: o.TimeZone}, Services: []ServiceLine{}, Repeats: []Repeat{}, SLOs: []SLOLine{}, Missing: []string{}}
	rep.Definitions = []string{
		"A paged incident is one that told someone when it started. Incidents held for planned maintenance or parked as flapping are counted as incidents but not as pages, and are left out of response times.",
		fmt.Sprintf("After hours means a page that started between 22:00 and 08:00, or on a Saturday or Sunday, in %s.", o.TimeZone),
		fmt.Sprintf("Self-cleared means resolved within %d minutes, never acknowledged, with no person acknowledging or resolving it. It is a hint of noise, not a finding: OpenDuty cannot confirm that a page was noise.", int(SelfClearWithin.Minutes())),
		fmt.Sprintf("A repeat is the same title on the same service at least %d times in the period.", RepeatAt),
		"Response times are medians over paged incidents that were acknowledged or resolved; an incident still open is in neither.",
	}
	cur, err := perService(ctx, tx, o.From, o.To, o.TimeZone)
	if err != nil {
		return nil, err
	}
	rep.Totals = sum(cur)
	if err := overallMedians(ctx, tx, o.From, o.To, o.TimeZone, &rep.Totals); err != nil {
		return nil, err
	}
	pf, pt := Previous(o.From, o.To)
	prev, err := perService(ctx, tx, pf, pt, o.TimeZone)
	if err != nil {
		return nil, err
	}
	pt2 := sum(prev)
	rep.Previous = &pt2

	type svc struct {
		name     string
		archived bool
	}
	names := map[string]svc{}
	nrows, err := tx.Query(ctx, `SELECT id::text, name, archived_at IS NOT NULL FROM service`)
	if err != nil {
		return nil, err
	}
	for nrows.Next() {
		var id string
		var s svc
		if err := nrows.Scan(&id, &s.name, &s.archived); err != nil {
			nrows.Close()
			return nil, err
		}
		names[id] = s
	}
	nrows.Close()
	if err := nrows.Err(); err != nil {
		return nil, err
	}
	link := func(path string) string { return strings.TrimRight(o.BaseURL, "/") + path }
	for id, t := range cur {
		share := Share(t.Paged, rep.Totals.Paged)
		n := names[id]
		if n.name == "" {
			n.name = "Deleted service"
		}
		rep.Services = append(rep.Services, ServiceLine{ID: id, Name: n.name, Archived: n.archived, URL: link("/app/services/"), ShareOfPage: share, Totals: *t, Note: Note(*t, share)})
	}
	sort.Slice(rep.Services, func(i, j int) bool {
		a, b := rep.Services[i], rep.Services[j]
		if a.Paged != b.Paged {
			return a.Paged > b.Paged
		}
		if a.Alerts != b.Alerts {
			return a.Alerts > b.Alerts
		}
		return a.Name < b.Name
	})

	// Repeats: the same title on the same service.
	rrows, err := tx.Query(ctx, `WITH cur AS (
	    SELECT service_id, lower(btrim(title)) AS k, min(title) AS title, count(*) AS n, min(triggered_at) AS first, max(triggered_at) AS last,
	           (array_agg(id::text ORDER BY triggered_at DESC))[1:$3] AS ids
	      FROM incident WHERE triggered_at >= $1 AND triggered_at < $2 GROUP BY service_id, lower(btrim(title)) HAVING count(*) >= $4)
	  SELECT c.service_id::text, c.title, c.n, c.first, c.last, c.ids,
	         (SELECT count(*) FROM incident p WHERE p.service_id = c.service_id AND lower(btrim(p.title)) = c.k AND p.triggered_at >= $5 AND p.triggered_at < $1)
	    FROM cur c ORDER BY c.n DESC, c.title LIMIT $6`, o.From, o.To, maxLinks, RepeatAt, pf, maxRepeats)
	if err != nil {
		return nil, err
	}
	for rrows.Next() {
		var r Repeat
		if err := rrows.Scan(&r.ServiceID, &r.Title, &r.Count, &r.First, &r.Last, &r.IncidentIDs, &r.Before); err != nil {
			rrows.Close()
			return nil, err
		}
		r.Service = names[r.ServiceID].name
		for _, id := range r.IncidentIDs {
			r.URLs = append(r.URLs, link("/app/incidents/detail/?id="+id))
		}
		rep.Repeats = append(rep.Repeats, r)
	}
	rrows.Close()
	if err := rrows.Err(); err != nil {
		return nil, err
	}

	// Objectives, at the end of the period.
	srows, err := tx.Query(ctx, `SELECT s.id::text, s.check_id::text, s.name, c.name, s.target::float8, s.window_days
	    FROM slo s JOIN check_def c ON c.org_id = s.org_id AND c.id = s.check_id WHERE s.enabled ORDER BY s.name, s.id LIMIT $1`, maxSLOLines)
	if err != nil {
		return nil, err
	}
	type sloRow struct {
		SLOLine
		checkID string
	}
	var slos []sloRow
	for srows.Next() {
		var r sloRow
		if err := srows.Scan(&r.ID, &r.checkID, &r.Name, &r.Check, &r.Target, &r.WindowDays); err != nil {
			srows.Close()
			return nil, err
		}
		slos = append(slos, r)
	}
	srows.Close()
	if err := srows.Err(); err != nil {
		return nil, err
	}
	for _, r := range slos {
		c, err := checks.SLOCounts(ctx, tx, r.checkID, r.WindowDays, o.To)
		if err != nil {
			return nil, err
		}
		st := checks.Status(c, r.Target, r.WindowDays, "ok")
		r.Events, r.Failed, r.SLI, r.BudgetRemaining, r.Met = st.Events, st.Failed, st.SLI, st.BudgetRemaining, st.Met
		r.URL = link("/app/slos/")
		if st.Events == 0 {
			rep.Missing = append(rep.Missing, fmt.Sprintf("Objective %q has no check results in its %d-day window, so its budget is unknown.", r.Name, r.WindowDays))
		}
		rep.SLOs = append(rep.SLOs, r.SLOLine)
	}
	// The ones in trouble first: least budget left.
	sort.SliceStable(rep.SLOs, func(i, j int) bool {
		a, b := rep.SLOs[i].BudgetRemaining, rep.SLOs[j].BudgetRemaining
		switch {
		case a == nil && b == nil:
			return false
		case a == nil:
			return false
		case b == nil:
			return true
		}
		return *a < *b
	})

	// What the numbers do not cover.
	if n := rep.Totals.Incidents - rep.Totals.Paged; n > 0 {
		rep.Missing = append(rep.Missing, fmt.Sprintf("%d of %d incidents were held for maintenance or parked as flapping, so they are not counted as pages.", n, rep.Totals.Incidents))
	}
	if rep.Totals.StillOpen > 0 {
		rep.Missing = append(rep.Missing, fmt.Sprintf("%d incidents are still open and are not in the response times yet.", rep.Totals.StillOpen))
	}
	if len(slos) == 0 {
		rep.Missing = append(rep.Missing, "No service level objectives are set up, so there is no error-budget section.")
	}
	if rep.Totals.Incidents == 0 && rep.Totals.Alerts == 0 {
		rep.Missing = append(rep.Missing, "Nothing was received in this period. If that is not expected, check that alert sources are still sending.")
	}
	rep.Missing = append(rep.Missing, "Corrective actions and reviewed recurrence links are not part of this report yet.")
	return rep, nil
}
