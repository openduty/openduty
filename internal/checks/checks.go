// Package checks is the server side of distributed checks: which agent runs
// which check, how results are accepted (and never allowed to page when they
// are old news), and when failures become incidents.
//
// It must not import the incident engine (internal/archtest); incidents are
// raised through core.Raiser.
package checks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/core"
	"github.com/openduty/openduty/internal/redact"
	"github.com/openduty/openduty/internal/tenancy"
)

// Spec is one check as sent to an agent.
type Spec struct {
	ID              string
	Kind, Target    string
	IntervalSeconds int
	TimeoutSeconds  int
	ConfigJSON      string
	Version         int64
}

// Reconcile materializes agent_assignment for the org from each check's label
// selector over agent labels. A single-agent install is the degenerate case:
// an empty selector matches every agent.
//
// A check is only assigned to an agent whose protocol minor is at least
// MinProtocol(kind): an older agent does not know newer kinds and would report
// them as failing.
func Reconcile(ctx context.Context, tx tenancy.TenantTx) error {
	if _, err := tx.Exec(ctx, `INSERT INTO agent_assignment (org_id, check_id, agent_id)
	    SELECT c.org_id, c.id, a.id FROM check_def c JOIN agent a ON a.org_id = c.org_id AND a.state = 'active' AND a.labels @> c.agent_selector_json AND c.kind <> 'external'
	       AND (NOT (a.labels ? 'hosted') OR c.agent_selector_json ?| array['hosted','hosted_location'])
	       AND a.protocol_minor >= `+minProtocolSQL+` AND `+customKindOK+`
	     WHERE c.enabled ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM agent_assignment x WHERE NOT EXISTS (
	    SELECT 1 FROM check_def c JOIN agent a ON a.id = x.agent_id AND a.org_id = c.org_id AND a.state = 'active'
	       AND (NOT (a.labels ? 'hosted') OR c.agent_selector_json ?| array['hosted','hosted_location'])
	       AND a.protocol_minor >= `+minProtocolSQL+` AND `+customKindOK+`
	     WHERE c.id = x.check_id AND c.enabled AND a.labels @> c.agent_selector_json)`)
	return err
}

// customKindOK (over check_def c and agent a) lets a custom check go only to an agent that declared its kind, and only
// while the organization allows custom kinds. Built-in kinds are unaffected.
const customKindOK = `(c.kind NOT LIKE 'custom:%' OR (
	    EXISTS (SELECT 1 FROM agent_kind k WHERE k.agent_id = a.id AND 'custom:' || k.name = c.kind)
	    AND (SELECT custom_kinds_enabled FROM org WHERE id = c.org_id)))`

// AssignmentsFor returns the full current set for an agent and a version
// fingerprint that changes whenever the set or any check in it changes.
func AssignmentsFor(ctx context.Context, tx tenancy.TenantTx, agentID string) ([]Spec, string, error) {
	return AssignmentsForBox(ctx, tx, agentID, nil)
}

// AssignmentsForBox is AssignmentsFor with check credentials decrypted and merged
// into each check's config: an agent needs them to probe. A check whose secrets
// cannot be opened is sent without them (it will fail visibly, e.g. with a 401)
// rather than failing the whole set.
func AssignmentsForBox(ctx context.Context, tx tenancy.TenantTx, agentID string, box *Box) ([]Spec, string, error) {
	rows, err := tx.Query(ctx, `SELECT c.id::text, c.kind, c.target, c.interval_seconds, c.timeout_seconds, c.config_json::text, c.version, c.secret_enc
	    FROM agent_assignment x JOIN check_def c ON c.id = x.check_id WHERE x.agent_id = $1::uuid AND c.enabled ORDER BY c.id`, agentID)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var out []Spec
	h := sha256.New()
	for rows.Next() {
		var s Spec
		var enc []byte
		if err := rows.Scan(&s.ID, &s.Kind, &s.Target, &s.IntervalSeconds, &s.TimeoutSeconds, &s.ConfigJSON, &s.Version, &enc); err != nil {
			return nil, "", err
		}
		if len(enc) > 0 {
			if sec, err := box.Open(s.ID, enc); err != nil {
				slog.Default().Error("check secrets could not be opened; sending the check without them", "check", s.ID, "err", err)
			} else {
				var cfg map[string]any
				if json.Unmarshal([]byte(s.ConfigJSON), &cfg) == nil {
					if b, err := json.Marshal(sec.Merge(cfg)); err == nil {
						s.ConfigJSON = string(b)
					}
				}
			}
		}
		fmt.Fprintf(h, "%s:%d;", s.ID, s.Version)
		out = append(out, s)
	}
	return out, hex.EncodeToString(h.Sum(nil))[:16], rows.Err()
}

// Result is one check outcome as reported by an agent.
type Result struct {
	CheckID    string
	TS         time.Time // agent clock
	OK         bool
	LatencyMS  int
	Error      string
	DetailJSON string
}

type Gap struct {
	From, To time.Time
	Dropped  int
}

type Batch struct {
	Seq      int64
	Replayed bool
	Results  []Result
	Gaps     []Gap
}

// AgentInfo is what core knows about the sender, from its session, never from
// the message.
type AgentInfo struct {
	ID     string
	SkewMS int64 // server_now - agent_now, measured at Hello
}

// Limits for implausible timestamps.
const (
	maxFuture    = 5 * time.Second
	maxAge       = 8 * 24 * time.Hour
	minLiveAge   = 90 * time.Second // results older than this are never live
	maxLatencyMS = 10 * 60 * 1000
)

// IngestStats says what happened to a batch.
type IngestStats struct {
	Live, Historical, Rejected int
	Duplicate                  bool
	Evaluate                   []string // check ids that need a quorum evaluation
}

var llmHTTPStatus = regexp.MustCompile(`^AI provider HTTP [1-5][0-9]{2}$`)

func llmResultError(r Result) string {
	if r.OK {
		return ""
	}
	switch r.Error {
	case "timeout", "completion did not contain expected text", "invalid or oversized AI provider response",
		"missing AI API key", "AI provider request failed":
		return r.Error
	}
	if llmHTTPStatus.MatchString(r.Error) {
		return r.Error
	}
	return "completion failed"
}

// IngestBatch stores a batch. Whether a result may drive paging is decided
// here, from the server's receive time and the skew-corrected timestamp, and
// not from anything the agent claims: a replayed or stale result is stored for
// history and rollups only.
func IngestBatch(ctx context.Context, tx tenancy.TenantTx, ag AgentInfo, b Batch) (IngestStats, error) {
	var st IngestStats
	var last int64
	var now, rawFrom time.Time
	// Raw partitions exist from yesterday (UTC) onwards; older history goes to rollups only.
	if err := tx.QueryRow(ctx, `SELECT last_batch_seq, now(), date_trunc('day', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' - interval '1 day'
	                              FROM agent WHERE id = $1::uuid FOR UPDATE`, ag.ID).Scan(&last, &now, &rawFrom); err != nil {
		return st, err
	}
	if b.Seq != 0 && b.Seq <= last {
		st.Duplicate = true // already stored; the agent just did not see our ack
		return st, nil
	}
	// Only checks assigned to this agent are accepted.
	rows, err := tx.Query(ctx, `SELECT c.id::text, c.interval_seconds, c.kind FROM agent_assignment x JOIN check_def c ON c.id = x.check_id WHERE x.agent_id = $1::uuid`, ag.ID)
	if err != nil {
		return st, err
	}
	kinds := map[string]string{}
	interval := map[string]int{}
	for rows.Next() {
		var id, kind string
		var iv int
		if err := rows.Scan(&id, &iv, &kind); err != nil {
			rows.Close()
			return st, err
		}
		kinds[id] = kind
		interval[id] = iv
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return st, err
	}

	skew := time.Duration(ag.SkewMS) * time.Millisecond
	type row struct {
		check                 string
		ts                    time.Time
		replayed, ok, unknown bool
		latency               int
		errText, detail       string
	}
	var ins, rollOnly []row
	evalSet := map[string]bool{}
	for _, r := range b.Results {
		iv, assigned := interval[r.CheckID]
		if !assigned {
			st.Rejected++
			continue
		}
		ts := r.TS.Add(skew) // correct the agent's clock
		historical := b.Replayed
		if ts.After(now.Add(maxFuture)) {
			ts = now // implausible future timestamp: clamp, never trust
		}
		if ts.Before(now.Add(-maxAge)) {
			ts, historical = now.Add(-maxAge), true
		}
		window := time.Duration(2*iv) * time.Second
		if window < minLiveAge {
			window = minLiveAge
		}
		if now.Sub(ts) > window {
			historical = true
		}
		lat := r.LatencyMS
		if lat < 0 {
			lat = 0
		}
		if lat > maxLatencyMS {
			lat = maxLatencyMS
		}
		if kinds[r.CheckID] == "llm" {
			r.DetailJSON = ""
			r.Error = llmResultError(r)
		}
		detail := "{}"
		if r.DetailJSON != "" && len(r.DetailJSON) <= 4096 && json.Valid([]byte(r.DetailJSON)) {
			detail = string(redact.JSON([]byte(r.DetailJSON)))
		}
		unknown := observationError(kinds[r.CheckID], detail, r.Error)
		rw := row{r.CheckID, ts, historical, r.OK, unknown, lat, redact.Truncate(redact.String(r.Error), 500), detail}
		if ts.Before(rawFrom) { // older than any raw partition: rollup only
			if !unknown {
				rollOnly = append(rollOnly, rw)
			}
		} else {
			ins = append(ins, rw)
		}
		if historical {
			st.Historical++
		} else {
			st.Live++
		}
	}
	if len(ins) > 0 {
		n := len(ins)
		unknown := make([]bool, n)
		checkIDs, tss, repl, oks, lats, errs, details := make([]string, n), make([]time.Time, n), make([]bool, n), make([]bool, n), make([]int32, n), make([]string, n), make([]string, n)
		for i, r := range ins {
			unknown[i] = r.unknown
			checkIDs[i], tss[i], repl[i], oks[i], lats[i], errs[i], details[i] = r.check, r.ts, r.replayed, r.ok, int32(r.latency), r.errText, r.detail
		}
		// One statement per batch. Duplicates (an unacked batch re-sent) are ignored.
		if _, err := tx.Exec(ctx, `INSERT INTO check_result (org_id, check_id, agent_id, ts, received_at, replayed, ok, latency_ms, error, detail_json, observation_error)
		    SELECT $1::uuid, c, $2::uuid, t, now(), r, o, l, e, d::jsonb, obs FROM unnest($3::uuid[], $4::timestamptz[], $5::bool[], $6::bool[], $7::int[], $8::text[], $9::text[], $10::bool[]) AS u(c,t,r,o,l,e,d,obs)
		    ON CONFLICT DO NOTHING`, tx.OrgID(), ag.ID, checkIDs, tss, repl, oks, lats, errs, details, unknown); err != nil {
			return st, fmt.Errorf("insert results: %w", err)
		}
		// Per-agent state moves only on LIVE results, and only when something changed
		// or the last write is coarse-old, to keep this hot table quiet.
		newest := map[string]row{}
		for _, r := range ins {
			if r.replayed || r.unknown {
				continue
			}
			// A broken feed belongs in history but must never hold downstream pages.
			if kinds[r.check] == "status_feed" && !r.ok {
				var status struct {
					Incident bool `json:"vendor_incident"`
				}
				if json.Unmarshal([]byte(r.detail), &status) != nil || !status.Incident {
					continue
				}
			}
			if cur, ok := newest[r.check]; !ok || r.ts.After(cur.ts) {
				newest[r.check] = r
			}
		}
		for id, r := range newest {
			var flipped bool
			err := tx.QueryRow(ctx, `WITH prev AS (SELECT ok FROM check_agent_state WHERE check_id = $1::uuid AND agent_id = $2::uuid),
			   up AS (
			     INSERT INTO check_agent_state (org_id, check_id, agent_id, ok, changed_at, last_result_at, last_fail_at, last_ok_at)
			     VALUES ($3::uuid, $1::uuid, $2::uuid, $4, now(), now(), CASE WHEN NOT $4 THEN now() END, CASE WHEN $4 THEN now() END)
			     ON CONFLICT (check_id, agent_id) DO UPDATE SET
			        ok = EXCLUDED.ok,
			        changed_at = CASE WHEN check_agent_state.ok <> EXCLUDED.ok THEN now() ELSE check_agent_state.changed_at END,
			        last_result_at = now(),
			        last_fail_at = CASE WHEN NOT EXCLUDED.ok THEN now() ELSE check_agent_state.last_fail_at END,
			        last_ok_at = CASE WHEN EXCLUDED.ok THEN now() ELSE check_agent_state.last_ok_at END
			     WHERE check_agent_state.ok <> EXCLUDED.ok OR NOT EXCLUDED.ok OR check_agent_state.last_result_at < now() - interval '30 seconds'
			     RETURNING 1)
			   SELECT coalesce((SELECT ok <> $4 FROM prev), true)`, id, ag.ID, tx.OrgID(), r.ok).Scan(&flipped)
			if err != nil {
				return st, fmt.Errorf("agent state: %w", err)
			}
			if !r.ok || flipped {
				evalSet[id] = true // evaluate only on failures and transitions
			}
		}
	}
	// Old history merges straight into the 1-minute rollup (additively).
	for _, r := range rollOnly {
		if _, err := tx.Exec(ctx, `INSERT INTO check_rollup_1m (org_id, check_id, agent_id, bucket, total, failed, latency_sum_ms, latency_max_ms)
		    VALUES ($1::uuid,$2::uuid,$3::uuid,date_trunc('minute',$4::timestamptz),1,$5::int,$6::bigint,$6::int)
		    ON CONFLICT (check_id, agent_id, bucket) DO UPDATE SET total = check_rollup_1m.total + 1, failed = check_rollup_1m.failed + EXCLUDED.failed,
		      latency_sum_ms = check_rollup_1m.latency_sum_ms + EXCLUDED.latency_sum_ms, latency_max_ms = greatest(check_rollup_1m.latency_max_ms, EXCLUDED.latency_max_ms)`,
			tx.OrgID(), r.check, ag.ID, r.ts, boolInt(!r.ok), r.latency); err != nil {
			return st, fmt.Errorf("rollup-only insert: %w", err)
		}
	}
	for _, g := range b.Gaps {
		if _, err := tx.Exec(ctx, `INSERT INTO check_gap (org_id, agent_id, from_ts, to_ts, dropped) VALUES ($1::uuid,$2::uuid,$3,$4,$5)`,
			tx.OrgID(), ag.ID, g.From.Add(skew), g.To.Add(skew), g.Dropped); err != nil {
			return st, err
		}
	}
	if b.Seq != 0 {
		if _, err := tx.Exec(ctx, `UPDATE agent SET last_batch_seq = $2 WHERE id = $1::uuid`, ag.ID, b.Seq); err != nil {
			return st, err
		}
	}
	for id := range evalSet {
		st.Evaluate = append(st.Evaluate, id)
	}
	sort.Strings(st.Evaluate)
	return st, nil
}

// Evaluate applies quorum rules for one check and raises or resolves incidents.
// A check is Down when confirm_quorum agents have failed within
// confirm_window_seconds; a lower-urgency "partial" incident opens when some but
// not enough agents fail; recovery needs recovery_quorum agents passing within
// recovery_window_seconds. Agents that have gone quiet count as neither.
func Evaluate(ctx context.Context, tx tenancy.TenantTx, rz core.Raiser, checkID string) (string, error) {
	var name, state, serviceID string
	var cq, cw, rq, rw int
	err := tx.QueryRow(ctx, `SELECT name, state, service_id::text, confirm_quorum, confirm_window_seconds, recovery_quorum, recovery_window_seconds
	                           FROM check_def WHERE id = $1::uuid FOR UPDATE`, checkID).Scan(&name, &state, &serviceID, &cq, &cw, &rq, &rw)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var assigned, failing, passing int
	var failNames []string
	rows, err := tx.Query(ctx, `SELECT a.name, s.ok, extract(epoch FROM now() - s.last_result_at)::float8
	      FROM check_agent_state s JOIN agent a ON a.id = s.agent_id JOIN agent_assignment x ON x.agent_id = s.agent_id AND x.check_id = s.check_id
	     WHERE s.check_id = $1::uuid`, checkID)
	if err != nil {
		return state, err
	}
	for rows.Next() {
		var an string
		var ok bool
		var age float64
		if err := rows.Scan(&an, &ok, &age); err != nil {
			rows.Close()
			return state, err
		}
		// Quiet agents count as neither: failures within confirm_window, passes
		// within recovery_window.
		switch {
		case !ok && age <= float64(cw):
			failing++
			failNames = append(failNames, an)
		case ok && age <= float64(rw):
			passing++
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return state, err
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent_assignment WHERE check_id = $1::uuid`, checkID).Scan(&assigned); err != nil {
		return state, err
	}
	sort.Strings(failNames)
	downKey, partialKey := "check:"+checkID, "check:"+checkID+":partial"
	payload, _ := json.Marshal(map[string]any{"check": name, "failing_agents": failNames, "assigned": assigned})
	setState := func(s string) error {
		_, err := tx.Exec(ctx, `UPDATE check_def SET state = $2 WHERE id = $1::uuid`, checkID, s)
		state = s
		return err
	}
	switch {
	case failing >= cq:
		if state != "down" {
			if _, err := rz.Trigger(ctx, tx, core.Alert{ServiceID: serviceID, DedupKey: downKey, Source: "check", Severity: "critical", Urgency: "high",
				Summary: fmt.Sprintf("%s is down (%d of %d agents failing)", name, failing, assigned), Payload: payload}); err != nil {
				return state, err
			}
			if state == "partial" {
				if err := rz.Resolve(ctx, tx, serviceID, partialKey, "check"); err != nil {
					return state, err
				}
			}
			return state, setState("down")
		}
	case failing > 0 && assigned >= 2:
		if state == "up" || state == "unknown" {
			if _, err := rz.Trigger(ctx, tx, core.Alert{ServiceID: serviceID, DedupKey: partialKey, Source: "check", Severity: "warning", Urgency: "low",
				Summary: fmt.Sprintf("%s fails from some locations: %s", name, strings.Join(failNames, ", ")), Payload: payload}); err != nil {
				return state, err
			}
			return state, setState("partial")
		}
		if state == "down" && passing >= rq {
			if err := rz.Resolve(ctx, tx, serviceID, downKey, "check"); err != nil {
				return state, err
			}
			if _, err := rz.Trigger(ctx, tx, core.Alert{ServiceID: serviceID, DedupKey: partialKey, Source: "check", Severity: "warning", Urgency: "low",
				Summary: fmt.Sprintf("%s fails from some locations: %s", name, strings.Join(failNames, ", ")), Payload: payload}); err != nil {
				return state, err
			}
			return state, setState("partial")
		}
	case failing == 0 && passing >= rq && (state == "down" || state == "partial"):
		key := downKey
		if state == "partial" {
			key = partialKey
		}
		if err := rz.Resolve(ctx, tx, serviceID, key, "check"); err != nil {
			return state, err
		}
		return state, setState("up")
	case failing == 0 && passing >= 1 && state == "unknown":
		return state, setState("up")
	}
	return state, nil
}

func observationError(kind, detail, msg string) bool {
	switch kind {
	case "celestia_validator", "cosmos_validator", "celestia_node":
		var d struct {
			Unknown bool `json:"observation_error"`
		}
		if json.Unmarshal([]byte(detail), &d) == nil && d.Unknown {
			return true
		}
		// Protocol 8 agents only sent the error text.
		return strings.HasPrefix(msg, "Celestia reference:") || strings.HasPrefix(msg, "Celestia network or reference stalled") || strings.HasPrefix(msg, "Celestia signing observation:") || msg == "invalid Celestia reference RPC configuration" || msg == "Celestia signing info unavailable"
	}
	return false
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
