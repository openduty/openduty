package incident

import (
	"context"
	"encoding/json"
	"time"

	"github.com/openduty/openduty/internal/alertrule"
	"github.com/openduty/openduty/internal/tenancy"
)

// StatusArchived is returned when the service is archived: the alert was not recorded.
const StatusArchived = "archived"

// StatusFiltered is returned when a suppress rule dropped the alert.
const StatusFiltered = "filtered"

// LoadRules returns a service's rules in the order they are tried. Expiry is
// judged by the database clock, so an expired rule comes back disabled.
func LoadRules(ctx context.Context, tx tenancy.TenantTx, serviceID string) ([]alertrule.Rule, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, service_id::text, name, position, enabled, conditions_json, action,
	        coalesce(route_service_id::text,''), coalesce(set_urgency,''), coalesce(set_severity,''), group_by_json,
	        CASE WHEN expires_at IS NOT NULL AND expires_at <= now() THEN false ELSE enabled END, expires_at
	   FROM alert_rule WHERE service_id = $1::uuid ORDER BY position, created_at, id`, serviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []alertrule.Rule
	for rows.Next() {
		var r alertrule.Rule
		var cond, grp []byte
		var live bool
		if err := rows.Scan(&r.ID, &r.ServiceID, &r.Name, &r.Position, &r.Enabled, &cond, &r.Action,
			&r.RouteServiceID, &r.SetUrgency, &r.SetSeverity, &grp, &live, &r.ExpiresAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(cond, &r.Conditions)
		_ = json.Unmarshal(grp, &r.GroupBy)
		r.Enabled = live // already folds in expiry as the database sees it
		r.ExpiresAt = nil
		out = append(out, r)
	}
	return out, rows.Err()
}

// Ingest is the single convergence point for every producer: third-party
// alerts, heartbeats, check results and GitHub failures all arrive here.
// The service's alert rules run first: the first matching rule can drop the
// alert, route it to another service, change its urgency or severity, or group
// it with related alerts into one incident. Rules are not applied again to the
// service an alert was routed to, so they cannot loop.
func (e *Engine) Ingest(ctx context.Context, tx tenancy.TenantTx, serviceID string, a AlertIn) (Result, error) {
	rules, err := LoadRules(ctx, tx, serviceID)
	if err != nil {
		return Result{}, err
	}
	if len(rules) == 0 {
		return e.ingest(ctx, tx, serviceID, a, false, nil)
	}
	if a.DedupKey == "" && a.Action == "trigger" {
		a.DedupKey = randHex(16) // decided once, so the rule and the incident agree on it
	}
	var doc any
	if len(a.Payload) > 0 {
		_ = json.Unmarshal(a.Payload, &doc)
	}
	view := alertrule.Alert{Source: a.Source, Severity: a.Severity, Summary: a.Summary, Urgency: a.Urgency, DedupKey: a.DedupKey, Payload: doc}
	rule := alertrule.FirstMatch(rules, view, time.Time{})
	if rule == nil {
		return e.ingest(ctx, tx, serviceID, a, false, nil)
	}
	if rule.Action == alertrule.ActionSuppress {
		if a.Action != "trigger" {
			// A rule that drops new alerts must not strand an incident that was opened before it existed.
			return e.ingest(ctx, tx, serviceID, a, false, nil)
		}
		fp := Fingerprint(serviceID, a.Source, a.DedupKey)
		return Result{DedupKey: a.DedupKey, Status: StatusFiltered}, e.recordAlert(ctx, tx, serviceID, fp, a, "")
	}
	if rule.SetUrgency != "" {
		a.Urgency = rule.SetUrgency
	}
	if rule.SetSeverity != "" {
		a.Severity = rule.SetSeverity
	}
	target := serviceID
	if rule.RouteServiceID != "" {
		target = rule.RouteServiceID
	}
	var gfp []byte
	if len(rule.GroupBy) > 0 {
		gfp = Fingerprint(target, "group:"+rule.ID, rule.GroupKey(view))
	}
	res, err := e.ingest(ctx, tx, target, a, gfp != nil, gfp)
	if err == nil && res.IncidentID != "" && res.Status == "triggered" {
		err = addEvent(ctx, tx, res.IncidentID, "rule_applied", "system", map[string]any{
			"rule_id": rule.ID, "rule": rule.Name, "routed_from": routedFrom(serviceID, target),
			"urgency": rule.SetUrgency, "severity": rule.SetSeverity, "grouped": gfp != nil})
	}
	return res, err
}

func routedFrom(from, to string) any {
	if from == to {
		return nil
	}
	return from
}
