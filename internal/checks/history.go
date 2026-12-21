package checks

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/tenancy"
)

// Range is a history window the UI can ask for.
type Range struct {
	Name   string
	Window time.Duration
	Bucket time.Duration // size of one point on the graph
}

var Ranges = map[string]Range{
	"24h": {"24h", 24 * time.Hour, 5 * time.Minute},
	"7d":  {"7d", 7 * 24 * time.Hour, 30 * time.Minute},
	"30d": {"30d", 30 * 24 * time.Hour, 2 * time.Hour},
}

// sample is what the three storage tiers (raw results, 1-minute rollups, hourly
// rollups) are reduced to: one agent's results over one stretch of time.
type sample struct {
	At      time.Time
	AgentID string
	Total   int
	Failed  int
	LatSum  int64
	LatMax  int
	Span    time.Duration // how much time this row covers: 1m or 1h
}

type Point struct {
	T       time.Time `json:"t"`
	Total   int       `json:"total"`
	Failed  int       `json:"failed"`
	AvgMS   int       `json:"avg_ms"`
	MaxMS   int       `json:"max_ms"`
	DownPct float64   `json:"down_pct"` // 0-100: share of this point the check counted as down
}

type Failure struct {
	TS    time.Time `json:"ts"`
	Agent string    `json:"agent"`
	Error string    `json:"error"`
	// Steps is the per-step timing of a journey, as the agent reported it (names, status, milliseconds, the first
	// failure). It never holds extracted values or secrets: the probe does not put them in a result.
	Steps json.RawMessage `json:"steps,omitempty"`
	// Screenshot is the id of the picture a browser journey took at the failed step, when it sent one.
	// It is fetched with GET /api/v1/checks/{id}/artifacts/{screenshot}, which needs the responder role.
	Screenshot string `json:"screenshot,omitempty"`
}

type HistoryGap struct {
	Agent   string    `json:"agent"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Dropped int       `json:"dropped"`
}

type LocationResult struct {
	HTTPStatus       *int            `json:"-"`
	ObservationError bool            `json:"-"`
	Celestia         json.RawMessage `json:"celestia,omitempty"`
	Slug             string          `json:"slug"`
	Name             string          `json:"name"`
	At               *time.Time      `json:"at"`
	OK               *bool           `json:"ok"`
	LatencyMS        *int            `json:"latency_ms"`
	Error            *string         `json:"error"`
}

type History struct {
	Locations []LocationResult   `json:"locations,omitempty"`
	Range     string             `json:"range"`
	Quorum    int                `json:"confirm_quorum"`
	Uptime    map[string]*Uptime `json:"uptime"`
	Series    []Point            `json:"series"`
	Failures  []Failure          `json:"recent_failures"`
	Gaps      []HistoryGap       `json:"gaps"`
}

// Uptime is quorum-aware: a stretch counts as down only when at least
// confirm_quorum agents were failing in it, which is the same rule that pages.
// Time nobody reported is excluded rather than counted either way, and Coverage
// says how much of the window that was.
type Uptime struct {
	Percent  *float64 `json:"percent"`  // nil when nothing was observed
	Coverage float64  `json:"coverage"` // 0-1: share of the window with data
}

// downFraction is the share of one stretch counted as down: the quorum-th
// highest per-agent failure ratio. With quorum 2, a single agent failing
// contributes nothing; with fewer agents than the quorum nothing can be down.
func downFraction(perAgent []sample, quorum int) float64 {
	if quorum < 1 {
		quorum = 1
	}
	ratios := make([]float64, 0, len(perAgent))
	for _, s := range perAgent {
		if s.Total > 0 {
			ratios = append(ratios, float64(s.Failed)/float64(s.Total))
		}
	}
	if len(ratios) < quorum {
		return 0
	}
	sort.Sort(sort.Reverse(sort.Float64Slice(ratios)))
	return ratios[quorum-1]
}

type stretch struct {
	at   time.Time
	span time.Duration
	rows []sample
}

// group merges samples that cover the same stretch (same start and span).
func group(samples []sample) []stretch {
	idx := map[[2]int64]int{}
	var out []stretch
	for _, s := range samples {
		k := [2]int64{s.At.Unix(), int64(s.Span)}
		i, ok := idx[k]
		if !ok {
			i = len(out)
			idx[k] = i
			out = append(out, stretch{at: s.At, span: s.Span})
		}
		out[i].rows = append(out[i].rows, s)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].at.Before(out[b].at) })
	return out
}

func uptimeOver(st []stretch, from, to time.Time, quorum int) *Uptime {
	var down, seen time.Duration
	for _, s := range st {
		if s.at.Before(from) || !s.at.Before(to) {
			continue
		}
		seen += s.span
		down += time.Duration(downFraction(s.rows, quorum) * float64(s.span))
	}
	u := &Uptime{Coverage: min(1, float64(seen)/float64(to.Sub(from)))}
	if seen > 0 {
		p := 100 * (1 - float64(down)/float64(seen))
		u.Percent = &p
	}
	return u
}

// compute is the pure part: given samples for the last 30 days, build the answer.
func compute(samples []sample, quorum int, rng Range, now time.Time) History {
	st := group(samples)
	h := History{Range: rng.Name, Quorum: quorum, Uptime: map[string]*Uptime{}}
	for name, r := range Ranges {
		h.Uptime[name] = uptimeOver(st, now.Add(-r.Window), now, quorum)
	}
	from := now.Add(-rng.Window).Truncate(rng.Bucket)
	n := int(now.Sub(from)/rng.Bucket) + 1
	pts := make([]Point, n)
	downSum := make([]time.Duration, n)
	seenSum := make([]time.Duration, n)
	latTotal := make([]int64, n)
	for i := range pts {
		pts[i].T = from.Add(time.Duration(i) * rng.Bucket)
	}
	for _, s := range st {
		i := int(s.at.Sub(from) / rng.Bucket)
		if s.at.Before(from) || i < 0 || i >= n {
			continue
		}
		seenSum[i] += s.span
		downSum[i] += time.Duration(downFraction(s.rows, quorum) * float64(s.span))
		for _, r := range s.rows {
			pts[i].Total += r.Total
			pts[i].Failed += r.Failed
			latTotal[i] += r.LatSum
			pts[i].MaxMS = max(pts[i].MaxMS, r.LatMax)
		}
	}
	for i := range pts {
		if pts[i].Total > 0 {
			pts[i].AvgMS = int(latTotal[i] / int64(pts[i].Total))
		}
		if seenSum[i] > 0 {
			pts[i].DownPct = 100 * float64(downSum[i]) / float64(seenSum[i])
		}
	}
	h.Series = pts
	return h
}

// CheckHistory reads the three tiers and builds the history for one check.
func CheckHistory(ctx context.Context, tx tenancy.TenantTx, checkID, rangeName string, now time.Time) (History, error) {
	rng, ok := Ranges[rangeName]
	if !ok {
		return History{}, errors.New("range must be 24h, 7d or 30d")
	}
	var quorum int
	if err := tx.QueryRow(ctx, `SELECT confirm_quorum FROM check_def WHERE id = $1::uuid`, checkID).Scan(&quorum); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return History{}, ErrNotFound
		}
		return History{}, err
	}
	since := now.Add(-30 * 24 * time.Hour)
	rows, err := tx.Query(ctx, `
	  SELECT date_trunc('minute', ts), agent_id::text, count(*)::int, (count(*) FILTER (WHERE NOT ok))::int,
	         coalesce(sum(latency_ms),0)::bigint, coalesce(max(latency_ms),0)::int, 60
	    FROM check_result WHERE check_id = $1::uuid AND ts >= $2 AND ts <= $3 AND NOT observation_error GROUP BY 1,2
	  UNION ALL
	  SELECT bucket, agent_id::text, total, failed, latency_sum_ms, latency_max_ms, 60
	    FROM check_rollup_1m WHERE check_id = $1::uuid AND bucket >= $2
	  UNION ALL
	  SELECT bucket, agent_id::text, total, failed, latency_sum_ms, latency_max_ms, 3600
	    FROM check_rollup_1h WHERE check_id = $1::uuid AND bucket >= $2`, checkID, since, now)
	if err != nil {
		return History{}, err
	}
	var samples []sample
	for rows.Next() {
		var s sample
		var span int
		if err := rows.Scan(&s.At, &s.AgentID, &s.Total, &s.Failed, &s.LatSum, &s.LatMax, &span); err != nil {
			rows.Close()
			return History{}, err
		}
		s.Span = time.Duration(span) * time.Second
		samples = append(samples, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return History{}, err
	}
	h := compute(samples, quorum, rng, now)
	loc, err := tx.Query(ctx, `SELECT coalesce(a.labels->>'hosted_location',CASE WHEN a.labels->>'public_reporter'='true' THEN a.labels->>'region' END,a.id::text),a.name,r.ts,r.ok,r.latency_ms,r.error,
 CASE WHEN c.kind='http' AND r.detail_json->>'status' ~ '^[1-5][0-9]{2}$' THEN (r.detail_json->>'status')::int END,
 coalesce(r.observation_error,false),
 CASE WHEN c.kind IN ('celestia_validator','celestia_node','cosmos_validator') AND r.ts IS NOT NULL THEN
 (SELECT jsonb_object_agg(key,value) FROM jsonb_each(CASE WHEN jsonb_typeof(r.detail_json)='object' THEN r.detail_json ELSE '{}'::jsonb END)
 WHERE (key IN ('network_height','height','lag','age_seconds','peers','last_signed','missed','signed','window_missed','window_size','missed_blocks','reference_failures') AND jsonb_typeof(value)='number')
 OR (key IN ('catching_up','observation_error','jailed','missing','stale') AND jsonb_typeof(value)='boolean') OR (key='chain' AND value::text IN ('"celestia"','"cosmoshub-4"')) OR (key='votes' AND value::text ~ '^"[SMNI]{1,100}"$')) END
 FROM agent_assignment x JOIN agent a ON a.id=x.agent_id JOIN check_def c ON c.id=x.check_id
 LEFT JOIN LATERAL (
   SELECT ts, ok, latency_ms, error, observation_error, CASE WHEN observation_error THEN detail_json || '{"observation_error":true}'::jsonb ELSE detail_json END AS detail_json FROM check_result
   WHERE check_id=x.check_id AND agent_id=x.agent_id AND NOT replayed AND ts >= $2 AND ts <= $3
   ORDER BY ts DESC LIMIT 1
 ) r ON true
 WHERE x.check_id=$1::uuid AND a.state='active' AND (a.labels ? 'hosted_location'
 OR (c.kind='http' AND a.labels->>'public_reporter'='true' AND a.labels->>'region' ~ '^[a-z0-9][a-z0-9-]{0,62}$')
 OR c.kind IN ('celestia_validator','celestia_node','cosmos_validator'))
 ORDER BY 1`, checkID, now.Add(-24*time.Hour), now)
	if err != nil {
		return History{}, err
	}
	for loc.Next() {
		var l LocationResult
		if err := loc.Scan(&l.Slug, &l.Name, &l.At, &l.OK, &l.LatencyMS, &l.Error, &l.HTTPStatus, &l.ObservationError, &l.Celestia); err != nil {
			loc.Close()
			return History{}, err
		}
		h.Locations = append(h.Locations, l)
	}
	loc.Close()
	if err := loc.Err(); err != nil {
		return History{}, err
	}

	fr, err := tx.Query(ctx, `SELECT r.ts, coalesce(a.name, 'external'), r.error, r.detail_json->'steps', coalesce(r.detail_json->>'screenshot', '') FROM check_result r LEFT JOIN agent a ON a.id = r.agent_id
	    WHERE r.check_id = $1::uuid AND NOT r.ok AND NOT r.observation_error AND r.ts >= $2 ORDER BY r.ts DESC LIMIT 20`, checkID, now.Add(-rng.Window))
	if err != nil {
		return History{}, err
	}
	h.Failures = []Failure{}
	for fr.Next() {
		var f Failure
		if err := fr.Scan(&f.TS, &f.Agent, &f.Error, &f.Steps, &f.Screenshot); err != nil {
			fr.Close()
			return History{}, err
		}
		h.Failures = append(h.Failures, f)
	}
	fr.Close()

	gr, err := tx.Query(ctx, `SELECT a.name, g.from_ts, g.to_ts, g.dropped FROM check_gap g JOIN agent a ON a.id = g.agent_id
	    WHERE g.to_ts >= $2 AND g.agent_id IN (SELECT agent_id FROM agent_assignment WHERE check_id = $1::uuid)
	    ORDER BY g.from_ts DESC LIMIT 50`, checkID, now.Add(-rng.Window))
	if err != nil {
		return History{}, err
	}
	defer gr.Close()
	h.Gaps = []HistoryGap{}
	for gr.Next() {
		var g HistoryGap
		if err := gr.Scan(&g.Agent, &g.From, &g.To, &g.Dropped); err != nil {
			return History{}, err
		}
		h.Gaps = append(h.Gaps, g)
	}
	return h, gr.Err()
}

var ErrNotFound = errors.New("check not found")
