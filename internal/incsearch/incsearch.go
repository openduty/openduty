// Package incsearch finds past incidents that look like a given one, or that match some words, using Postgres
// full-text search and nothing else: no model, no extension, nothing leaves the database.
//
// Text is indexed only after credential-shaped strings are removed, and only lexemes are stored, so a secret that was
// pasted into a note is not searchable and cannot be read back from the index. Search is limited to the caller's
// organization by row-level security. Changed incidents are marked dirty by triggers and re-indexed on the next
// search, so results are not stale.
package incsearch

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/redact"
	"github.com/openduty/openduty/internal/tenancy"
)

const (
	batchSize = 500
	// maxCatchUp bounds how much one request re-indexes; the rest waits for the next one.
	maxCatchUp   = 2000
	maxReview    = 20000
	maxQueryTerm = 20
	// ExcerptChars is how much of a review is shown with a match.
	ExcerptChars = 400
)

// Reindex rebuilds the index entries of incidents marked dirty, up to limit, and returns how many it did.
func Reindex(ctx context.Context, tx tenancy.TenantTx, limit int) (int, error) {
	done := 0
	for done < limit {
		n := batchSize
		if limit-done < n {
			n = limit - done
		}
		got, err := reindexBatch(ctx, tx, n)
		if err != nil {
			return done, err
		}
		done += got
		if got < n {
			break
		}
	}
	return done, nil
}

// CatchUp is Reindex with the per-request bound.
func CatchUp(ctx context.Context, tx tenancy.TenantTx) (int, error) {
	return Reindex(ctx, tx, maxCatchUp)
}

func reindexBatch(ctx context.Context, tx tenancy.TenantTx, n int) (int, error) {
	rows, err := tx.Query(ctx, `SELECT incident_id::text, marked_at FROM incident_search_dirty ORDER BY marked_at LIMIT $1`, n)
	if err != nil {
		return 0, err
	}
	var ids []string
	var marked []time.Time
	for rows.Next() {
		var id string
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			rows.Close()
			return 0, err
		}
		ids, marked = append(ids, id), append(marked, at)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return 0, err
	}
	docs, err := tx.Query(ctx, `SELECT i.id::text, i.title, coalesce(i.resolution_note,''), coalesce(r.body,''),
	    coalesce((SELECT string_agg(left(n.t, 2000), E'\n') FROM (SELECT e.detail_json->>'text' AS t FROM incident_event e
	               WHERE e.incident_id = i.id AND e.kind = 'note' ORDER BY e.ts DESC LIMIT 50) n WHERE n.t IS NOT NULL), ''),
	    coalesce((SELECT string_agg(x.s, E'\n') FROM (SELECT DISTINCT left(a.summary, 500) AS s FROM alert a
	               WHERE a.incident_id = i.id AND a.summary IS NOT NULL LIMIT 20) x), '')
	  FROM incident i LEFT JOIN incident_review r ON r.org_id = i.org_id AND r.incident_id = i.id
	 WHERE i.id = ANY($1::uuid[])`, ids)
	if err != nil {
		return 0, err
	}
	var (
		oid                                    []string
		title, resolution, review, notes, alrt []string
	)
	for docs.Next() {
		var id, t, res, rev, nt, al string
		if err := docs.Scan(&id, &t, &res, &rev, &nt, &al); err != nil {
			docs.Close()
			return 0, err
		}
		if r := []rune(rev); len(r) > maxReview {
			rev = string(r[:maxReview])
		}
		oid = append(oid, id)
		title, resolution, review = append(title, redact.String(t)), append(resolution, redact.String(res)), append(review, redact.String(rev))
		notes, alrt = append(notes, redact.String(nt)), append(alrt, redact.String(al))
	}
	docs.Close()
	if err := docs.Err(); err != nil {
		return 0, err
	}
	if len(oid) > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO incident_search (org_id, incident_id, doc)
		    SELECT $1::uuid, u.id,
		           setweight(to_tsvector('english', u.t), 'A') || setweight(to_tsvector('english', u.res), 'B') ||
		           setweight(to_tsvector('english', u.rev), 'B') || setweight(to_tsvector('english', u.nt), 'C') ||
		           setweight(to_tsvector('english', u.al), 'D')
		      FROM unnest($2::uuid[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[]) AS u(id, t, res, rev, nt, al)
		    ON CONFLICT (org_id, incident_id) DO UPDATE SET doc = EXCLUDED.doc, indexed_at = now()`,
			tx.OrgID(), oid, title, resolution, review, notes, alrt); err != nil {
			return 0, err
		}
	}
	// Only entries not marked again since they were read are cleared.
	if _, err := tx.Exec(ctx, `DELETE FROM incident_search_dirty d USING unnest($1::uuid[], $2::timestamptz[]) AS u(id, at)
	    WHERE d.incident_id = u.id AND d.marked_at <= u.at`, ids, marked); err != nil {
		return 0, err
	}
	return len(ids), nil
}

// Match is one past incident and why it matched.
type Match struct {
	ID            string     `json:"id"`
	Title         string     `json:"title"`
	Urgency       string     `json:"urgency"`
	Priority      string     `json:"priority,omitempty"`
	ServiceID     string     `json:"service_id"`
	Service       string     `json:"service"`
	State         string     `json:"state"`
	TriggeredAt   time.Time  `json:"triggered_at"`
	ResolvedAt    *time.Time `json:"resolved_at"`
	SecondsToFix  *int       `json:"seconds_to_resolve,omitempty"`
	Score         float64    `json:"score"`
	SameService   bool       `json:"same_service"`
	MatchedTerms  []string   `json:"matched_terms,omitempty"`
	Resolution    string     `json:"resolution_note,omitempty"`
	ReviewExcerpt string     `json:"review_excerpt,omitempty"`
	RunbookURL    string     `json:"runbook_url,omitempty"`
}

type Filters struct {
	State, ServiceID, Urgency string
	Offset                    int
}

// Options bound a search.
type Options struct {
	Filters
	Limit  int           // default 5, at most 20
	Within time.Duration // how far back, default 180 days, at most 730
}

func (o Options) limit() int {
	if o.Limit < 1 {
		return 5
	}
	if o.Limit > 20 {
		return 20
	}
	return o.Limit
}

func (o Options) within() time.Duration {
	switch {
	case o.Within <= 0:
		return 180 * 24 * time.Hour
	case o.Within > 730*24*time.Hour:
		return 730 * 24 * time.Hour
	}
	return o.Within
}

const matchCols = `i.id::text, i.title, i.service_id::text, s.name, i.state, i.urgency, coalesce(i.priority,''), i.triggered_at, i.resolved_at,
	coalesce(i.resolution_note,''), coalesce(left(r.body, 2000),''), coalesce(s.runbook_url,'')`

func scanMatch(row pgx.Rows, m *Match, extra ...any) error {
	var rev string
	dest := append([]any{&m.ID, &m.Title, &m.ServiceID, &m.Service, &m.State, &m.Urgency, &m.Priority, &m.TriggeredAt, &m.ResolvedAt, &m.Resolution, &rev, &m.RunbookURL}, extra...)
	if err := row.Scan(dest...); err != nil {
		return err
	}
	m.Resolution = redact.String(m.Resolution)
	m.ReviewExcerpt = excerpt(redact.String(rev))
	if m.ResolvedAt != nil {
		n := int(m.ResolvedAt.Sub(m.TriggeredAt).Seconds())
		m.SecondsToFix = &n
	}
	return nil
}

func excerpt(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > ExcerptChars {
		return string(r[:ExcerptChars]) + "…"
	}
	return s
}

// Similar finds resolved incidents that began before this one and share its words. A match must share at least two
// distinct words with it (or the one it has), and an incident on the same service ranks higher.
func Similar(ctx context.Context, tx tenancy.TenantTx, incidentID string, o Options) ([]Match, error) {
	if _, err := CatchUp(ctx, tx); err != nil {
		return nil, err
	}
	var title, service string
	var triggered time.Time
	var alerts string
	if err := tx.QueryRow(ctx, `SELECT i.title, i.service_id::text, i.triggered_at,
	    coalesce((SELECT string_agg(x.s, E'\n') FROM (SELECT DISTINCT left(a.summary, 500) AS s FROM alert a WHERE a.incident_id = i.id AND a.summary IS NOT NULL LIMIT 20) x), '')
	  FROM incident i WHERE i.id = $1::uuid`, incidentID).Scan(&title, &service, &triggered, &alerts); err != nil {
		return nil, err
	}
	var query string
	var terms []string
	if err := tx.QueryRow(ctx, `SELECT coalesce(string_agg(quote_literal(lexeme), ' | '), ''), coalesce(array_agg(lexeme), '{}')
	    FROM (SELECT lexeme FROM unnest(to_tsvector('english', $1)) LIMIT $2) t`, redact.String(title+"\n"+alerts), maxQueryTerm).Scan(&query, &terms); err != nil {
		return nil, err
	}
	if query == "" {
		return []Match{}, nil
	}
	need := 2
	if len(terms) < 2 {
		need = len(terms)
	}
	rows, err := tx.Query(ctx, `SELECT `+matchCols+`,
	           ts_rank_cd(x.doc, to_tsquery('simple', $1), 1 | 32) * CASE WHEN i.service_id = $2::uuid THEN 1.5 ELSE 1 END AS score,
	           i.service_id = $2::uuid AS same
	      FROM incident_search x
	      JOIN incident i ON i.org_id = x.org_id AND i.id = x.incident_id
	      JOIN service s ON s.org_id = i.org_id AND s.id = i.service_id
	      LEFT JOIN incident_review r ON r.org_id = i.org_id AND r.incident_id = i.id
	     WHERE x.doc @@ to_tsquery('simple', $1) AND i.state = 'resolved' AND i.id <> $3::uuid
	       AND i.triggered_at < $4 AND i.triggered_at > $4 - make_interval(secs => $5::float8)
	     ORDER BY score DESC, i.triggered_at DESC LIMIT 60`, query, service, incidentID, triggered, o.within().Seconds())
	if err != nil {
		return nil, err
	}
	var cands []Match
	for rows.Next() {
		var m Match
		if err := scanMatch(rows, &m, &m.Score, &m.SameService); err != nil {
			rows.Close()
			return nil, err
		}
		cands = append(cands, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(cands) == 0 {
		return []Match{}, err
	}
	// Which of the words each candidate shares, worked out for these few only.
	ids := make([]string, len(cands))
	for i, m := range cands {
		ids[i] = m.ID
	}
	mrows, err := tx.Query(ctx, `SELECT incident_id::text, ARRAY(SELECT l FROM unnest($1::text[]) l WHERE doc @@ to_tsquery('simple', quote_literal(l)) ORDER BY l)
	    FROM incident_search WHERE incident_id = ANY($2::uuid[])`, terms, ids)
	if err != nil {
		return nil, err
	}
	matched := map[string][]string{}
	for mrows.Next() {
		var id string
		var l []string
		if err := mrows.Scan(&id, &l); err != nil {
			mrows.Close()
			return nil, err
		}
		matched[id] = l
	}
	mrows.Close()
	if err := mrows.Err(); err != nil {
		return nil, err
	}
	out := []Match{}
	for _, m := range cands {
		if len(matched[m.ID]) < need {
			continue
		}
		m.MatchedTerms = matched[m.ID]
		out = append(out, m)
		if len(out) == o.limit() {
			break
		}
	}
	return out, nil
}

// Search finds incidents whose title, notes, resolution or review contain the words asked for. The syntax is the
// one web search boxes use: words are all required, "or" between them makes either do, quotes keep a phrase together
// and a leading minus excludes a word.
func Search(ctx context.Context, tx tenancy.TenantTx, text string, o Options) ([]Match, error) {
	if _, err := CatchUp(ctx, tx); err != nil {
		return nil, err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return []Match{}, nil
	}
	rows, err := tx.Query(ctx, `SELECT `+matchCols+`, ts_rank_cd(x.doc, q.tq, 1 | 32) AS score
	    FROM (SELECT websearch_to_tsquery('english', $1) AS tq) q, incident_search x
	    JOIN incident i ON i.org_id = x.org_id AND i.id = x.incident_id
	    JOIN service s ON s.org_id = i.org_id AND s.id = i.service_id
	    LEFT JOIN incident_review r ON r.org_id = i.org_id AND r.incident_id = i.id
	   WHERE x.doc @@ q.tq AND i.triggered_at > now() - make_interval(secs => $2::float8)
	     AND ($4 = '' OR i.state = $4)
	     AND ($5 = '' OR i.service_id = NULLIF($5, '')::uuid)
	     AND ($6 = '' OR i.urgency = $6)
	   ORDER BY score DESC, i.triggered_at DESC, i.id DESC LIMIT $3 OFFSET $7`,
		text, o.within().Seconds(), o.limit(), o.State, o.ServiceID, o.Urgency, o.Offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Match{}
	for rows.Next() {
		var m Match
		if err := scanMatch(rows, &m, &m.Score); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
