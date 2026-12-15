package incident

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/core"
	"github.com/openduty/openduty/internal/schedule"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

// Timer kinds owned by the engine.
const (
	TimerEscalate  = "escalate"
	TimerAckExpire = "ack_expire"
	TimerEnrich    = "enrich"
)

var (
	ErrInvalidState = errors.New("incident: invalid state for this action")
	ErrNotFound     = errors.New("incident: not found")
)

// Engine holds tunables. The zero value is usable.
type Engine struct {
	AckTTL time.Duration // default 30m
	// AgentClaimTTL is how long an acknowledgement by an automation agent holds the page; default 10m.
	AgentClaimTTL time.Duration
	FlapMax       int           // opens within FlapWindow that mark a fingerprint flapping; default 5
	FlapWindow    time.Duration // default 1h
	// Enrich, if set, runs asynchronously after an incident opens (collecting
	// evidence). It is scheduled separately from escalation and can never delay
	// or block a page.
	Enrich timerq.Handler
	// UpstreamGrace is how long a failure held for an upstream outage waits after the upstream recovers before it is
	// re-checked: a dependent service usually recovers on its own moments later, and paging for it would be noise.
	// Default 2m.
	UpstreamGrace time.Duration
}

// All scheduling uses the database clock (now() in SQL), never the app's, so
// app/DB clock skew cannot delay or advance a page.
func (e *Engine) ackTTL() time.Duration {
	if e.AckTTL > 0 {
		return e.AckTTL
	}
	return 30 * time.Minute
}
func (e *Engine) agentClaimTTL() time.Duration {
	if e.AgentClaimTTL > 0 {
		return e.AgentClaimTTL
	}
	return 10 * time.Minute
}
func (e *Engine) flapMax() int {
	if e.FlapMax > 0 {
		return e.FlapMax
	}
	return 5
}
func (e *Engine) flapWindow() time.Duration {
	if e.FlapWindow > 0 {
		return e.FlapWindow
	}
	return time.Hour
}

// Handlers returns the timer handlers to register on the timer worker.
func (e *Engine) Handlers() map[string]timerq.Handler {
	h := map[string]timerq.Handler{
		TimerEscalate:           e.handleEscalate,
		TimerAckExpire:          e.handleAckExpire,
		schedule.RegenerateKind: schedule.RegenerateAllHandler,
		TimerMaintRelease:       e.handleMaintRelease,
		TimerUpstreamRelease:    e.handleUpstreamRelease,
	}
	if e.Enrich != nil {
		h[TimerEnrich] = e.Enrich
	}
	return h
}

// AlertIn is one inbound event from any producer.
type AlertIn struct {
	Action   string // trigger | acknowledge | resolve
	Source   string
	DedupKey string
	Severity string
	Title    string
	Summary  string
	Urgency  string // high (default) | low
	Payload  json.RawMessage
}

// Result tells the caller what happened.
type Result struct {
	IncidentID string
	DedupKey   string // generated when the sender omitted one
	Status     string // triggered | deduped | held | suppressed | acknowledged | resolved | ignored
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func addEvent(ctx context.Context, tx tenancy.TenantTx, incidentID, kind, actor string, detail any) error {
	b, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	if detail == nil {
		b = []byte("{}")
	}
	_, err = tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, detail_json)
	                       VALUES ($1::uuid, $2::uuid, $3, $4, $5::jsonb)`, tx.OrgID(), incidentID, kind, actor, b)
	return err
}

type incidentRow struct {
	ID, State, PolicyID, Title, ServiceID string
	HeldBy                                string // why a held incident is held: "maintenance" | "upstream"
	AckDue                                bool
	CurrentStep, RepeatRemaining          int
	Urgency                               string
}

func lockIncident(ctx context.Context, tx tenancy.TenantTx, id string) (incidentRow, error) {
	var r incidentRow
	err := tx.QueryRow(ctx, `SELECT id::text, state, escalation_policy_id::text, title, service_id::text,
	                                coalesce(ack_expires_at <= now(), false), current_step, repeat_remaining, urgency, coalesce(held_by,'')
	                           FROM incident WHERE id = $1::uuid FOR UPDATE`, id).
		Scan(&r.ID, &r.State, &r.PolicyID, &r.Title, &r.ServiceID, &r.AckDue, &r.CurrentStep, &r.RepeatRemaining, &r.Urgency, &r.HeldBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

func findOpen(ctx context.Context, tx tenancy.TenantTx, fp []byte) (id string, ok bool, err error) {
	err = tx.QueryRow(ctx, `SELECT id::text FROM incident WHERE fingerprint = $1 AND state IN ('triggered','acknowledged','maintenance')
	                         FOR UPDATE`, fp).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

func (e *Engine) recordAlert(ctx context.Context, tx tenancy.TenantTx, serviceID string, fp []byte, a AlertIn, incidentID string) error {
	payload := a.Payload
	if len(payload) == 0 {
		payload = json.RawMessage("{}")
	}
	var inc any
	if incidentID != "" {
		inc = incidentID
	}
	_, err := tx.Exec(ctx, `INSERT INTO alert (org_id, service_id, fingerprint, dedup_key, source, action, severity, summary, payload_json, incident_id)
	                        VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6,$7,$8,$9::jsonb,$10::uuid)`,
		tx.OrgID(), serviceID, fp, a.DedupKey, a.Source, a.Action, a.Severity, a.Summary, []byte(payload), inc)
	return err
}

// Ingest is the single convergence point for every producer: third-party
// alerts, heartbeats, check results and GitHub failures all arrive here.
func (e *Engine) ingest(ctx context.Context, tx tenancy.TenantTx, serviceID string, a AlertIn, grouped bool, groupFP []byte) (Result, error) {
	if a.Source == "" {
		a.Source = "api"
	}
	switch a.Action {
	case "trigger", "acknowledge", "resolve":
	default:
		return Result{}, fmt.Errorf("incident: unknown action %q", a.Action)
	}
	// An archived service takes no alerts, from any source: nothing is recorded and nobody is paged. The caller that
	// has someone to tell (an alert API) reports it; a worker simply moves on.
	var archived bool
	if err := tx.QueryRow(ctx, `SELECT archived_at IS NOT NULL FROM service WHERE id = $1::uuid`, serviceID).Scan(&archived); err != nil {
		return Result{}, fmt.Errorf("service %s: %w", serviceID, err)
	}
	if archived {
		return Result{DedupKey: a.DedupKey, Status: StatusArchived}, nil
	}
	if a.DedupKey == "" {
		if a.Action != "trigger" {
			return Result{}, errors.New("incident: dedup_key is required for acknowledge/resolve")
		}
		a.DedupKey = randHex(16) // returned so the caller can ack/resolve later
	}
	fp := Fingerprint(serviceID, a.Source, a.DedupKey)
	if grouped {
		fp = groupFP
	}
	res := Result{DedupKey: a.DedupKey}

	id, open, err := findOpen(ctx, tx, fp)
	if err != nil {
		return res, err
	}
	switch a.Action {
	case "trigger":
		if open {
			if err := e.recordAlert(ctx, tx, serviceID, fp, a, id); err != nil {
				return res, err
			}
			res.IncidentID, res.Status = id, "deduped"
			return res, addEvent(ctx, tx, id, "alert_appended", a.Source, map[string]any{"summary": a.Summary})
		}
		return e.openIncident(ctx, tx, serviceID, fp, a, res)
	case "acknowledge":
		if !open {
			res.Status = "ignored"
			return res, e.recordAlert(ctx, tx, serviceID, fp, a, "")
		}
		if err := e.recordAlert(ctx, tx, serviceID, fp, a, id); err != nil {
			return res, err
		}
		res.IncidentID, res.Status = id, "acknowledged"
		if err := e.Ack(ctx, tx, id, "", "alert:"+a.Source); errors.Is(err, ErrInvalidState) {
			// Held for maintenance: nobody has been paged, so there is nothing to acknowledge.
			res.Status = "ignored"
			return res, nil
		} else if err != nil {
			return res, err
		}
		return res, nil
	default: // resolve
		if !open {
			res.Status = "ignored"
			return res, e.recordAlert(ctx, tx, serviceID, fp, a, "")
		}
		if err := e.recordAlert(ctx, tx, serviceID, fp, a, id); err != nil {
			return res, err
		}
		res.IncidentID = id
		var auto bool
		if err := tx.QueryRow(ctx, `SELECT auto_resolve FROM service WHERE id = $1::uuid`, serviceID).Scan(&auto); err != nil {
			return res, err
		}
		if !auto {
			res.Status = "ignored"
			return res, addEvent(ctx, tx, id, "resolve_received", a.Source, map[string]any{"note": "auto-resolve is off; resolve manually"})
		}
		if grouped {
			// Other alerts may still be firing in this group, so one of them clearing says nothing about the rest.
			res.Status = "ignored"
			return res, addEvent(ctx, tx, id, "resolve_received", a.Source, map[string]any{"note": "grouped incident; resolve manually", "summary": a.Summary})
		}
		res.Status = "resolved"
		return res, e.Resolve(ctx, tx, id, "", "alert:"+a.Source, "")
	}
}

func (e *Engine) openIncident(ctx context.Context, tx tenancy.TenantTx, serviceID string, fp []byte, a AlertIn, res Result) (Result, error) {
	var policyID, svcName string
	var repeat int
	err := tx.QueryRow(ctx, `SELECT s.escalation_policy_id::text, s.name, p.repeat_count
	                           FROM service s JOIN escalation_policy p ON p.id = s.escalation_policy_id AND p.org_id = s.org_id
	                          WHERE s.id = $1::uuid`, serviceID).Scan(&policyID, &svcName, &repeat)
	if err != nil {
		return res, fmt.Errorf("service %s: %w", serviceID, err)
	}
	urgency := a.Urgency
	if urgency == "" {
		urgency = "high"
	}
	title := cmp.Or(a.Title, a.Summary, a.DedupKey)
	severity := a.Severity
	if severity == "" {
		severity = "critical"
	}

	// Planned maintenance: record it, do not page. A promoted incident is paged
	// when the window ends if it is still open.
	if w, inWindow, err := windowFor(ctx, tx, serviceID); err != nil {
		return res, err
	} else if inWindow {
		return e.hold(ctx, tx, serviceID, fp, a, res, w, policyID, repeat, urgency, severity, title)
	}

	// A dependency of this service is failing and its owners are already being paged: record this, do not page.
	if hits, err := activeUpstreams(ctx, tx, serviceID); err != nil {
		return res, err
	} else if len(hits) > 0 {
		var maxHold int
		if err := tx.QueryRow(ctx, `SELECT hold_max_seconds FROM service WHERE id = $1::uuid`, serviceID).Scan(&maxHold); err != nil {
			return res, err
		}
		until := time.Now().Add(time.Duration(maxHold) * time.Second)
		var dbNow time.Time
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&dbNow); err == nil {
			until = dbNow.Add(time.Duration(maxHold) * time.Second) // the database clock, like every other timer
		}
		return e.holdIncident(ctx, tx, serviceID, fp, a, res, policyID, repeat, urgency, severity, title, holdSpec{
			by: "upstream", until: until, timer: TimerUpstreamRelease, timerKey: "upstream:",
			detail: upstreamDetail(hits, until)})
	}

	// Flap control: a fingerprint that keeps opening is parked as suppressed
	// and a single "flapping" incident is raised instead.
	var recent int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM incident WHERE fingerprint = $1
	                             AND triggered_at > now() - make_interval(secs => $2::float8)`,
		fp, e.flapWindow().Seconds()).Scan(&recent); err != nil {
		return res, err
	}
	if recent >= e.flapMax() {
		var sid string
		err := tx.QueryRow(ctx, `INSERT INTO incident (org_id, service_id, fingerprint, title, source, severity, state, urgency, escalation_policy_id)
		                         VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6,'suppressed',$7,$8::uuid) RETURNING id::text`,
			tx.OrgID(), serviceID, fp, title, a.Source, severity, urgency, policyID).Scan(&sid)
		if err != nil {
			return res, err
		}
		if err := e.recordAlert(ctx, tx, serviceID, fp, a, sid); err != nil {
			return res, err
		}
		if err := addEvent(ctx, tx, sid, "suppressed", "system", map[string]any{"reason": "flapping", "opens_in_window": recent}); err != nil {
			return res, err
		}
		_, err = e.Ingest(ctx, tx, serviceID, AlertIn{Action: "trigger", Source: "openduty-flap",
			DedupKey: "flap:" + hex.EncodeToString(fp), Urgency: urgency, Severity: severity,
			Summary: fmt.Sprintf("%s is flapping: %s", svcName, title)})
		res.IncidentID, res.Status = sid, "suppressed"
		return res, err
	}

	var id string
	err = tx.QueryRow(ctx, `INSERT INTO incident (org_id, service_id, fingerprint, title, source, severity, state, urgency, escalation_policy_id, repeat_remaining)
	                        VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6,'triggered',$7,$8::uuid,$9)
	                        ON CONFLICT (org_id, fingerprint) WHERE state IN ('triggered','acknowledged','maintenance') DO NOTHING
	                        RETURNING id::text`,
		tx.OrgID(), serviceID, fp, title, a.Source, severity, urgency, policyID, repeat).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// Lost a race with a concurrent trigger of the same fingerprint: join it.
		oid, ok, ferr := findOpen(ctx, tx, fp)
		if ferr != nil || !ok {
			return res, fmt.Errorf("incident: dedup race: %v", ferr)
		}
		if err := e.recordAlert(ctx, tx, serviceID, fp, a, oid); err != nil {
			return res, err
		}
		res.IncidentID, res.Status = oid, "deduped"
		return res, addEvent(ctx, tx, oid, "alert_appended", a.Source, map[string]any{"summary": a.Summary})
	}
	if err != nil {
		return res, err
	}
	if err := e.recordAlert(ctx, tx, serviceID, fp, a, id); err != nil {
		return res, err
	}
	if err := addEvent(ctx, tx, id, "triggered", a.Source, map[string]any{"summary": a.Summary, "dedup_key": a.DedupKey}); err != nil {
		return res, err
	}
	if err := noteNearbyChanges(ctx, tx, id, serviceID); err != nil {
		return res, err
	}
	if err := e.armFirstStep(ctx, tx, id, policyID, 0); err != nil {
		return res, err
	}
	if e.Enrich != nil {
		if _, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: TimerEnrich, SubjectID: id, Delay: time.Second,
			MaxAttempts: 2, DedupeKey: "enrich:" + id}); err != nil {
			return res, err
		}
	}
	res.IncidentID, res.Status = id, "triggered"
	return res, nil
}

// armFirstStep schedules the policy's first step (delay measured from now).
func (e *Engine) armFirstStep(ctx context.Context, tx tenancy.TenantTx, incidentID, policyID string, round int) error {
	var idx, delay int
	err := tx.QueryRow(ctx, `SELECT step_index, delay_seconds FROM escalation_step WHERE policy_id = $1::uuid
	                          ORDER BY step_index LIMIT 1`, policyID).Scan(&idx, &delay)
	if errors.Is(err, pgx.ErrNoRows) {
		return addEvent(ctx, tx, incidentID, "no_escalation_steps", "system", nil)
	}
	if err != nil {
		return err
	}
	return e.scheduleStep(ctx, tx, incidentID, idx, round, time.Duration(delay)*time.Second)
}

type stepPayload struct {
	Step      int  `json:"step"`
	Round     int  `json:"round"`
	Exhausted bool `json:"exhausted,omitempty"`
}

func (e *Engine) scheduleStep(ctx context.Context, tx tenancy.TenantTx, incidentID string, step, round int, delay time.Duration) error {
	_, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: TimerEscalate, SubjectID: incidentID,
		Payload: stepPayload{Step: step, Round: round}, Delay: delay,
		DedupeKey: fmt.Sprintf("esc:%s:%d:%d", incidentID, round, step)})
	return err
}

func (e *Engine) cancelPending(ctx context.Context, tx tenancy.TenantTx, incidentID string) (int64, error) {
	tag, err := tx.Exec(ctx, `UPDATE notification SET state = 'cancelled' WHERE incident_id = $1::uuid AND state = 'pending'`, incidentID)
	return tag.RowsAffected(), err
}

// Ack acknowledges an incident for the configured TTL. It cancels pending
// notifications in the same transaction so delayed SMS/voice never fire after
// a responder has acknowledged. userID may be empty (alert-driven ack).
func (e *Engine) Ack(ctx context.Context, tx tenancy.TenantTx, incidentID, userID, actor string) error {
	ttl := e.ackTTL()
	if strings.HasPrefix(actor, "agent:") { // an agent holds the page only briefly: a stalled one must not delay a person
		ttl = e.agentClaimTTL()
	}
	return e.ackFor(ctx, tx, incidentID, userID, actor, ttl, "acknowledged")
}

// Snooze keeps the incident acknowledged for d (e.g. 1h or 2h), re-arming the
// ack TTL, so responders mitigating a long incident are not re-paged and are
// not tempted to resolve prematurely.
func (e *Engine) Snooze(ctx context.Context, tx tenancy.TenantTx, incidentID, userID, actor string, d time.Duration) error {
	return e.ackFor(ctx, tx, incidentID, userID, actor, d, "snoozed")
}

func (e *Engine) ackFor(ctx context.Context, tx tenancy.TenantTx, incidentID, userID, actor string, ttl time.Duration, kind string) error {
	r, err := lockIncident(ctx, tx, incidentID)
	if err != nil {
		return err
	}
	if r.State != "triggered" && r.State != "acknowledged" {
		return fmt.Errorf("%w: %s", ErrInvalidState, r.State)
	}
	var by any
	if userID != "" {
		by = userID
	}
	var exp time.Time
	if err := tx.QueryRow(ctx, `UPDATE incident SET state = 'acknowledged', acked_at = coalesce(acked_at, now()),
	                             acked_by = coalesce($2::uuid, acked_by),
	                             ack_expires_at = now() + make_interval(secs => $3::float8) WHERE id = $1::uuid
	                             RETURNING ack_expires_at`, incidentID, by, ttl.Seconds()).Scan(&exp); err != nil {
		return err
	}
	n, err := e.cancelPending(ctx, tx, incidentID)
	if err != nil {
		return err
	}
	if _, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: TimerAckExpire, SubjectID: incidentID, Delay: ttl,
		DedupeKey: fmt.Sprintf("ack:%s:%d", incidentID, exp.UnixNano())}); err != nil {
		return err
	}
	return addEvent(ctx, tx, incidentID, kind, actor, map[string]any{"expires_at": exp, "cancelled_notifications": n})
}

// Resolve closes the incident and cancels pending notifications and timers.
func (e *Engine) Resolve(ctx context.Context, tx tenancy.TenantTx, incidentID, userID, actor, note string) error {
	r, err := lockIncident(ctx, tx, incidentID)
	if err != nil {
		return err
	}
	if r.State == "resolved" {
		return nil
	}
	if r.State == "suppressed" {
		return fmt.Errorf("%w: %s", ErrInvalidState, r.State)
	}
	var by any
	if userID != "" {
		by = userID
	}
	if _, err := tx.Exec(ctx, `UPDATE incident SET state = 'resolved', resolved_at = now(), resolved_by = $2::uuid,
	                             resolution_note = nullif($3,''), ack_expires_at = NULL WHERE id = $1::uuid`,
		incidentID, by, note); err != nil {
		return err
	}
	n, err := e.cancelPending(ctx, tx, incidentID)
	if err != nil {
		return err
	}
	// Drop timers nobody is working on; in-flight ones no-op on their own.
	if _, err := tx.Exec(ctx, `DELETE FROM timer WHERE subject_id = $1::uuid AND kind IN ('escalate','ack_expire')
	                            AND (claimed_until IS NULL OR claimed_until < now())`, incidentID); err != nil {
		return err
	}
	if err := addEvent(ctx, tx, incidentID, "resolved", actor, map[string]any{"note": note, "cancelled_notifications": n}); err != nil {
		return err
	}
	if err := e.releaseMerged(ctx, tx, incidentID); err != nil {
		return err
	}
	// If this service is something others depend on, failures held for it may now be re-checked.
	return e.upstreamMayHaveRecovered(ctx, tx)
}

func (e *Engine) handleAckExpire(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
	r, err := lockIncident(ctx, h.Tx, h.Timer.SubjectID)
	if errors.Is(err, ErrNotFound) {
		return timerq.Done, nil
	}
	if err != nil {
		return timerq.Done, err
	}
	// A snooze or re-ack moved the deadline later: that has its own timer.
	if r.State != "acknowledged" || !r.AckDue {
		return timerq.Done, nil
	}
	var repeat int
	if err := h.Tx.QueryRow(ctx, `SELECT repeat_count FROM escalation_policy WHERE id = $1::uuid`, r.PolicyID).Scan(&repeat); err != nil {
		return timerq.Done, err
	}
	if _, err := h.Tx.Exec(ctx, `UPDATE incident SET state = 'triggered', ack_expires_at = NULL, current_step = -1,
	                               repeat_remaining = $2 WHERE id = $1::uuid`, r.ID, repeat); err != nil {
		return timerq.Done, err
	}
	if err := addEvent(ctx, h.Tx, r.ID, "ack_expired", "system", nil); err != nil {
		return timerq.Done, err
	}
	// A fresh round number keeps the re-page's idempotency keys distinct.
	return timerq.Done, e.armFirstStep(ctx, h.Tx, r.ID, r.PolicyID, int(time.Now().Unix()))
}

// Raiser adapts the engine to core.Raiser for packages that may not import it.
func (e *Engine) Raiser() core.Raiser { return engineRaiser{e} }

type engineRaiser struct{ e *Engine }

func (r engineRaiser) Trigger(ctx context.Context, tx tenancy.TenantTx, a core.Alert) (string, error) {
	res, err := r.e.Ingest(ctx, tx, a.ServiceID, AlertIn{Action: "trigger", Source: a.Source, DedupKey: a.DedupKey,
		Severity: a.Severity, Summary: a.Summary, Urgency: a.Urgency, Payload: a.Payload})
	return res.IncidentID, err
}

func (r engineRaiser) Resolve(ctx context.Context, tx tenancy.TenantTx, serviceID, dedupKey, source string) error {
	_, err := r.e.Ingest(ctx, tx, serviceID, AlertIn{Action: "resolve", Source: source, DedupKey: dedupKey})
	return err
}

// ChangeWindow is how far back a change counts as "near" an incident.
const ChangeWindow = 2 * time.Hour

// noteNearbyChanges puts the latest changes to the service on the incident's timeline as it opens, so the
// first person to look sees "deployed 4 minutes before" without having to go and ask.
func noteNearbyChanges(ctx context.Context, tx tenancy.TenantTx, incidentID, serviceID string) error {
	rows, err := tx.Query(ctx, `SELECT id::text, ts, kind, title, url, actor,
	                                   floor(extract(epoch FROM (now() - ts)) / 60)::int
	                              FROM change_event
	                             WHERE service_id = $1::uuid AND ts >= now() - make_interval(secs => $2::float8) AND ts <= now()
	                             ORDER BY ts DESC LIMIT 3`, serviceID, ChangeWindow.Seconds())
	if err != nil {
		return err
	}
	defer rows.Close()
	var list []map[string]any
	for rows.Next() {
		var id, kind, title, link, actor string
		var ts time.Time
		var mins int
		if err := rows.Scan(&id, &ts, &kind, &title, &link, &actor, &mins); err != nil {
			return err
		}
		list = append(list, map[string]any{"id": id, "time": ts, "kind": kind, "title": title, "url": link, "actor": actor, "minutes_before": mins})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if len(list) == 0 {
		return nil
	}
	return addEvent(ctx, tx, incidentID, "changes_nearby", "system", map[string]any{"changes": list})
}
