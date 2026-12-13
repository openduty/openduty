package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/core"
	"github.com/openduty/openduty/internal/redact"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

// An external check is judged on what is posted to it. Its results are stored as an agent's would be, under a
// synthetic source id equal to the check id, so history, rollups and SLOs need no special case. It is never
// assigned to an agent.

const TimerExternal = "external_freshness"

// External statuses. ok maps to up, warning to a low-urgency partial state and critical to down.
const (
	ExtOK       = "ok"
	ExtWarning  = "warning"
	ExtCritical = "critical"
)

// ExternalResult is one posted result, already validated by the caller.
type ExternalResult struct {
	Status    string
	Message   string
	LatencyMS int
	Details   string // JSON object, already size-checked
	// Screenshot is a PNG the caller has already checked (magic bytes, size). It is kept as an artifact of
	// the check and the result's details point to it.
	Screenshot []byte
}

// MaxArtifactBytes is the largest screenshot kept; MaxArtifactsPerCheck how many a check keeps (the newest).
const (
	MaxArtifactBytes     = 512 * 1024
	MaxArtifactsPerCheck = 20
)

// ErrTooFast is returned when a result arrives within a second of the previous one.
var ErrTooFast = errors.New("results may be posted at most once a second per check")

// RecordExternal stores a posted result and applies it. It returns the check's state afterwards.
func RecordExternal(ctx context.Context, tx tenancy.TenantTx, rz core.Raiser, checkID string, r ExternalResult) (string, error) {
	var tooFast bool
	err := tx.QueryRow(ctx, `SELECT last_result_at > now() - interval '1 second' FROM check_agent_state WHERE check_id = $1::uuid AND agent_id = $1::uuid`, checkID).Scan(&tooFast)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if tooFast {
		return "", ErrTooFast
	}
	ok := r.Status == ExtOK
	msg := redact.Truncate(redact.String(r.Message), 500)
	detail := "{}"
	if r.Details != "" {
		detail = string(redact.JSON([]byte(r.Details)))
	}
	if len(r.Screenshot) > 0 {
		var aid string
		if err := tx.QueryRow(ctx, `INSERT INTO check_artifact (org_id, check_id, content_type, size_bytes, content) VALUES ($1::uuid, $2::uuid, 'image/png', $3, $4) RETURNING id::text`,
			tx.OrgID(), checkID, len(r.Screenshot), r.Screenshot).Scan(&aid); err != nil {
			return "", fmt.Errorf("store screenshot: %w", err)
		}
		// Only the newest few are kept, so a check that fails for days cannot fill the database.
		if _, err := tx.Exec(ctx, `DELETE FROM check_artifact WHERE check_id = $1::uuid AND id NOT IN
		    (SELECT id FROM check_artifact WHERE check_id = $1::uuid ORDER BY created_at DESC, id LIMIT $2)`, checkID, MaxArtifactsPerCheck); err != nil {
			return "", err
		}
		b, _ := json.Marshal(aid)
		var m map[string]json.RawMessage
		_ = json.Unmarshal([]byte(detail), &m)
		if m == nil {
			m = map[string]json.RawMessage{}
		}
		m["screenshot"] = b
		out, _ := json.Marshal(m)
		detail = string(out)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO check_result (org_id, check_id, agent_id, ts, received_at, ok, latency_ms, error, detail_json)
	    VALUES ($1::uuid, $2::uuid, $2::uuid, now(), now(), $3, $4, $5, jsonb_set($6::jsonb, '{status}', to_jsonb($7::text)))
	    ON CONFLICT DO NOTHING`, tx.OrgID(), checkID, ok, r.LatencyMS, errText(ok, msg), detail, r.Status); err != nil {
		return "", fmt.Errorf("store result: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO check_agent_state (org_id, check_id, agent_id, ok, changed_at, last_result_at, last_fail_at, last_ok_at)
	    VALUES ($1::uuid, $2::uuid, $2::uuid, $3, now(), now(), CASE WHEN NOT $3 THEN now() END, CASE WHEN $3 THEN now() END)
	    ON CONFLICT (check_id, agent_id) DO UPDATE SET ok = EXCLUDED.ok,
	      changed_at = CASE WHEN check_agent_state.ok <> EXCLUDED.ok THEN now() ELSE check_agent_state.changed_at END,
	      last_result_at = now(),
	      last_fail_at = CASE WHEN NOT EXCLUDED.ok THEN now() ELSE check_agent_state.last_fail_at END,
	      last_ok_at = CASE WHEN EXCLUDED.ok THEN now() ELSE check_agent_state.last_ok_at END`, tx.OrgID(), checkID, ok); err != nil {
		return "", fmt.Errorf("state: %w", err)
	}
	summary := ""
	switch r.Status {
	case ExtCritical:
		summary = "is critical"
	case ExtWarning:
		summary = "has a warning"
	}
	if msg != "" && summary != "" {
		summary += ": " + msg
	}
	return applyExternal(ctx, tx, rz, checkID, r.Status, summary, msg)
}

func errText(ok bool, msg string) string {
	if ok {
		return ""
	}
	return msg
}

// applyExternal moves the check to the state its latest status implies and raises or resolves its alerts.
// summary is the text after the check's name in the alert title.
func applyExternal(ctx context.Context, tx tenancy.TenantTx, rz core.Raiser, checkID, status, summary, msg string) (string, error) {
	var name, state, serviceID string
	err := tx.QueryRow(ctx, `SELECT name, state, service_id::text FROM check_def WHERE id = $1::uuid FOR UPDATE`, checkID).Scan(&name, &state, &serviceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	downKey, partialKey := "check:"+checkID, "check:"+checkID+":partial"
	payload := fmt.Sprintf(`{"check":%q,"status":%q}`, name, status)
	set := func(s string) (string, error) {
		_, err := tx.Exec(ctx, `UPDATE check_def SET state = $2 WHERE id = $1::uuid`, checkID, s)
		return s, err
	}
	switch status {
	case ExtCritical:
		if state != "down" {
			if _, err := rz.Trigger(ctx, tx, core.Alert{ServiceID: serviceID, DedupKey: downKey, Source: "check", Severity: "critical", Urgency: "high",
				Summary: name + " " + summary, Payload: []byte(payload)}); err != nil {
				return state, err
			}
			if state == "partial" {
				if err := rz.Resolve(ctx, tx, serviceID, partialKey, "check"); err != nil {
					return state, err
				}
			}
			return set("down")
		}
	case ExtWarning:
		if state != "partial" {
			if state == "down" {
				if err := rz.Resolve(ctx, tx, serviceID, downKey, "check"); err != nil {
					return state, err
				}
			}
			if _, err := rz.Trigger(ctx, tx, core.Alert{ServiceID: serviceID, DedupKey: partialKey, Source: "check", Severity: "warning", Urgency: "low",
				Summary: name + " " + summary, Payload: []byte(payload)}); err != nil {
				return state, err
			}
			return set("partial")
		}
	case ExtOK:
		switch state {
		case "down":
			if err := rz.Resolve(ctx, tx, serviceID, downKey, "check"); err != nil {
				return state, err
			}
			return set("up")
		case "partial":
			if err := rz.Resolve(ctx, tx, serviceID, partialKey, "check"); err != nil {
				return state, err
			}
			return set("up")
		case "unknown":
			return set("up")
		}
	}
	return state, nil
}

// ExternalFreshnessHandler raises an alert for an external check that has gone quiet: nothing posted for twice
// its interval (an interval is at least 30 seconds, so never under a minute). The next ok result resolves it like any other recovery.
func ExternalFreshnessHandler(rz core.Raiser) timerq.Handler {
	return func(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
		rows, err := h.Tx.Query(ctx, `SELECT c.id::text, extract(epoch FROM now() - greatest(coalesce(s.last_result_at, c.created_at), coalesce(c.resumed_at, c.created_at)))::bigint
		    FROM check_def c LEFT JOIN check_agent_state s ON s.check_id = c.id AND s.agent_id = c.id
		   WHERE c.kind = 'external' AND c.enabled AND c.state <> 'down'
		     AND greatest(coalesce(s.last_result_at, c.created_at), coalesce(c.resumed_at, c.created_at)) < now() - make_interval(secs => 2 * c.interval_seconds)`)
		if err != nil {
			return timerq.Done, err
		}
		type quiet struct {
			id   string
			for_ int64
		}
		var q []quiet
		for rows.Next() {
			var x quiet
			if err := rows.Scan(&x.id, &x.for_); err != nil {
				rows.Close()
				return timerq.Done, err
			}
			q = append(q, x)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return timerq.Done, err
		}
		for _, x := range q {
			if _, err := applyExternal(ctx, h.Tx, rz, x.id, ExtCritical, fmt.Sprintf("has not reported for %s", (time.Duration(x.for_)*time.Second).Round(time.Minute)), ""); err != nil {
				return timerq.Done, err
			}
		}
		return timerq.RescheduleAfter(time.Minute), nil
	}
}

// EnsureExternalJob arms the per-org freshness job (idempotent).
func EnsureExternalJob(ctx context.Context, tx tenancy.TenantTx) error {
	_, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: TimerExternal, DedupeKey: TimerExternal, Delay: time.Minute})
	return err
}
