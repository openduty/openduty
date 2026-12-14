package related

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/tenancy"
)

// ErrNotFound means an incident does not exist in this organization.
var ErrNotFound = errors.New("incident not found")

// ErrSame means a link was asked between an incident and itself.
var ErrSame = errors.New("an incident cannot be related to itself")

const (
	maxCandidates  = 100
	maxSuggestions = 10
)

// Item is another incident, and why it is shown.
type Item struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	ServiceID   string    `json:"service_id"`
	Service     string    `json:"service"`
	State       string    `json:"state"`
	TriggeredAt time.Time `json:"triggered_at"`
	Reasons     []Reason  `json:"reasons"`
}

// Result is what is known about an incident's relatives.
type Result struct {
	Linked      []Item `json:"linked"`      // a person said these belong together
	Suggestions []Item `json:"suggestions"` // nobody has decided
	MergedInto  *Item  `json:"merged_into"` // a person merged this incident under another: its escalation waits while that one is open
	Merged      []Item `json:"merged"`      // incidents a person merged under this one
}

func facts(ctx context.Context, tx tenancy.TenantTx, id string) (Facts, error) {
	var f Facts
	err := tx.QueryRow(ctx, `SELECT i.id::text, i.title, i.service_id::text, s.name, i.triggered_at
	    FROM incident i JOIN service s ON s.org_id = i.org_id AND s.id = i.service_id WHERE i.id = $1::uuid`, id).
		Scan(&f.ID, &f.Title, &f.ServiceID, &f.Service, &f.Triggered)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrNotFound
	}
	return f, err
}

func items(ctx context.Context, tx tenancy.TenantTx, ids []string) (map[string]Item, error) {
	out := map[string]Item{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT i.id::text, i.title, i.service_id::text, s.name, i.state, i.triggered_at
	    FROM incident i JOIN service s ON s.org_id = i.org_id AND s.id = i.service_id WHERE i.id = ANY($1::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.ID, &it.Title, &it.ServiceID, &it.Service, &it.State, &it.TriggeredAt); err != nil {
			return nil, err
		}
		it.Reasons = []Reason{}
		out[it.ID] = it
	}
	return out, rows.Err()
}

// Find returns the incidents a person has linked to this one, and suggestions for ones that look related. Pairs a
// person dismissed are not suggested again.
func Find(ctx context.Context, tx tenancy.TenantTx, id string) (Result, error) {
	res := Result{Linked: []Item{}, Suggestions: []Item{}, Merged: []Item{}}
	x, err := facts(ctx, tx, id)
	if err != nil {
		return res, err
	}
	mrows, err := tx.Query(ctx, `SELECT CASE WHEN child_id = $1::uuid THEN primary_id ELSE child_id END::text, child_id = $1::uuid
	    FROM incident_merge WHERE child_id = $1::uuid OR primary_id = $1::uuid`, id)
	if err != nil {
		return res, err
	}
	var mergeIDs []string
	asChild := map[string]bool{}
	for mrows.Next() {
		var other string
		var child bool
		if err := mrows.Scan(&other, &child); err != nil {
			mrows.Close()
			return res, err
		}
		mergeIDs = append(mergeIDs, other)
		asChild[other] = child
	}
	mrows.Close()
	if err := mrows.Err(); err != nil {
		return res, err
	}
	merged, err := items(ctx, tx, mergeIDs)
	if err != nil {
		return res, err
	}
	for _, mid := range mergeIDs {
		it, ok := merged[mid]
		if !ok {
			continue
		}
		if asChild[mid] {
			c := it
			res.MergedInto = &c
		} else {
			res.Merged = append(res.Merged, it)
		}
	}
	// Decisions already made.
	rows, err := tx.Query(ctx, `SELECT CASE WHEN a_id = $1::uuid THEN b_id ELSE a_id END::text, state, reasons FROM incident_link
	    WHERE a_id = $1::uuid OR b_id = $1::uuid`, id)
	if err != nil {
		return res, err
	}
	decided := map[string]string{}
	saved := map[string][]Reason{}
	var linkedIDs []string
	for rows.Next() {
		var other, state string
		var raw []byte
		if err := rows.Scan(&other, &state, &raw); err != nil {
			rows.Close()
			return res, err
		}
		decided[other] = state
		if state == "linked" {
			linkedIDs = append(linkedIDs, other)
			var rs []Reason
			_ = json.Unmarshal(raw, &rs)
			saved[other] = rs
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	linked, err := items(ctx, tx, linkedIDs)
	if err != nil {
		return res, err
	}
	for _, lid := range linkedIDs {
		if it, ok := linked[lid]; ok {
			if saved[lid] != nil {
				it.Reasons = saved[lid]
			}
			res.Linked = append(res.Linked, it)
		}
	}
	sort.Slice(res.Linked, func(i, j int) bool { return res.Linked[i].TriggeredAt.Before(res.Linked[j].TriggeredAt) })

	// Candidates: incidents that began close to this one.
	crow, err := tx.Query(ctx, `SELECT i.id::text FROM incident i
	    WHERE i.id <> $1::uuid AND i.triggered_at BETWEEN $2 AND $3
	    ORDER BY abs(extract(epoch FROM i.triggered_at - $4::timestamptz)) LIMIT $5`,
		id, x.Triggered.Add(-Window), x.Triggered.Add(Window), x.Triggered, maxCandidates)
	if err != nil {
		return res, err
	}
	var candIDs []string
	for crow.Next() {
		var c string
		if err := crow.Scan(&c); err != nil {
			crow.Close()
			return res, err
		}
		if decided[c] == "" {
			candIDs = append(candIDs, c)
		}
	}
	crow.Close()
	if err := crow.Err(); err != nil || len(candIDs) == 0 {
		return res, err
	}
	cands, err := items(ctx, tx, candIDs)
	if err != nil {
		return res, err
	}
	all := append([]string{id}, candIDs...)
	// Labels from the alerts of every incident involved.
	lrows, err := tx.Query(ctx, `SELECT incident_id::text, payload_json FROM alert WHERE incident_id = ANY($1::uuid[]) AND action = 'trigger'
	    ORDER BY received_at LIMIT 5000`, all)
	if err != nil {
		return res, err
	}
	labels := map[string]Labels{}
	for lrows.Next() {
		var iid string
		var raw []byte
		if err := lrows.Scan(&iid, &raw); err != nil {
			lrows.Close()
			return res, err
		}
		labels[iid] = labels[iid].Merge(ParseLabels(raw))
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
		return res, err
	}
	x.Labels = labels[id]
	svcs := map[string]bool{x.ServiceID: true}
	for _, c := range cands {
		svcs[c.ServiceID] = true
	}
	svcIDs := make([]string, 0, len(svcs))
	for s := range svcs {
		svcIDs = append(svcIDs, s)
	}
	// Dependencies of every service involved, followed up to MaxHops through other services (bounded, cycle-safe).
	drows, err := tx.Query(ctx, `WITH RECURSIVE up(origin, upstream, hops) AS (
	      SELECT service_id, upstream_id, 1 FROM service_dependency WHERE service_id = ANY($1::uuid[])
	      UNION
	      SELECT up.origin, d.upstream_id, up.hops + 1 FROM service_dependency d JOIN up ON d.service_id = up.upstream WHERE up.hops < $2
	    )
	    SELECT origin::text, upstream::text, min(hops) FROM up WHERE origin <> upstream GROUP BY origin, upstream LIMIT 5000`, svcIDs, MaxHops)
	if err != nil {
		return res, err
	}
	var deps []Dep
	upstream := map[string]bool{}
	for drows.Next() {
		var d Dep
		if err := drows.Scan(&d.Service, &d.Upstream, &d.Hops); err != nil {
			drows.Close()
			return res, err
		}
		deps = append(deps, d)
		if d.Hops <= 1 {
			upstream[d.Upstream] = true
		}
	}
	drows.Close()
	if err := drows.Err(); err != nil {
		return res, err
	}
	for s := range upstream {
		svcs[s] = true
	}
	changeSvcs := make([]string, 0, len(svcs))
	for s := range svcs {
		changeSvcs = append(changeSvcs, s)
	}
	crows, err := tx.Query(ctx, `SELECT id::text, service_id::text, title, ts FROM change_event
	    WHERE service_id = ANY($1::uuid[]) AND ts BETWEEN $2 AND $3 ORDER BY ts DESC LIMIT 200`,
		changeSvcs, x.Triggered.Add(-Window-ChangeLookback), x.Triggered.Add(Window))
	if err != nil {
		return res, err
	}
	var changes []Change
	for crows.Next() {
		var c Change
		if err := crows.Scan(&c.ID, &c.ServiceID, &c.Title, &c.At); err != nil {
			crows.Close()
			return res, err
		}
		changes = append(changes, c)
	}
	crows.Close()
	if err := crows.Err(); err != nil {
		return res, err
	}
	for _, cid := range candIDs {
		it := cands[cid]
		y := Facts{ID: it.ID, Title: it.Title, ServiceID: it.ServiceID, Service: it.Service, Triggered: it.TriggeredAt, Labels: labels[cid]}
		if reasons := Compare(x, y, deps, changes); len(reasons) > 0 {
			it.Reasons = reasons
			res.Suggestions = append(res.Suggestions, it)
		}
	}
	strength := func(it Item) (n int) {
		for _, r := range it.Reasons {
			n += r.Strength
		}
		return
	}
	sort.SliceStable(res.Suggestions, func(i, j int) bool {
		if si, sj := strength(res.Suggestions[i]), strength(res.Suggestions[j]); si != sj {
			return si > sj
		}
		return abs(res.Suggestions[i].TriggeredAt.Sub(x.Triggered)) < abs(res.Suggestions[j].TriggeredAt.Sub(x.Triggered))
	})
	if len(res.Suggestions) > maxSuggestions {
		res.Suggestions = res.Suggestions[:maxSuggestions]
	}
	return res, nil
}

// Decide records a person's decision about a pair: "linked" or "dismissed". It replaces an earlier decision. Any two
// incidents of the organization can be linked by hand; the reasons the rules would give are kept with the link.
func Decide(ctx context.Context, tx tenancy.TenantTx, id, other, state, userID string) error {
	if id == other {
		return ErrSame
	}
	if _, err := facts(ctx, tx, id); err != nil {
		return err
	}
	if _, err := facts(ctx, tx, other); err != nil {
		return err
	}
	reasons := []Reason{}
	if res, err := Find(ctx, tx, id); err == nil {
		for _, s := range res.Suggestions {
			if s.ID == other {
				reasons = s.Reasons
			}
		}
	}
	if len(reasons) == 0 { // changing a decision keeps what the rules said when it was first made
		var raw []byte
		if tx.QueryRow(ctx, `SELECT reasons FROM incident_link WHERE a_id = LEAST($1::uuid, $2::uuid) AND b_id = GREATEST($1::uuid, $2::uuid)`, id, other).Scan(&raw) == nil {
			_ = json.Unmarshal(raw, &reasons)
		}
	}
	b, _ := json.Marshal(reasons)
	_, err := tx.Exec(ctx, `INSERT INTO incident_link (org_id, a_id, b_id, state, reasons, decided_by)
	    VALUES ($1::uuid, LEAST($2::uuid, $3::uuid), GREATEST($2::uuid, $3::uuid), $4, $5::jsonb, nullif($6,'')::uuid)
	    ON CONFLICT (org_id, a_id, b_id) DO UPDATE SET state = EXCLUDED.state, reasons = EXCLUDED.reasons, decided_by = EXCLUDED.decided_by, decided_at = now()`,
		tx.OrgID(), id, other, state, b, userID)
	return err
}

// Undo removes a decision, whichever it was. It reports whether there was one.
func Undo(ctx context.Context, tx tenancy.TenantTx, id, other string) (bool, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM incident_link WHERE a_id = LEAST($1::uuid, $2::uuid) AND b_id = GREATEST($1::uuid, $2::uuid)`, id, other)
	return tag.RowsAffected() > 0, err
}
