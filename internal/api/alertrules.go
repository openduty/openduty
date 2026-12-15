package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/openduty/openduty/internal/alertrule"
	"github.com/openduty/openduty/internal/tenancy"
)

const maxRulesPerService = 50

func (s *Server) alertRuleRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/alert-rules", s.with(tenancy.ActionRead, s.listAlertRules))
	mux.HandleFunc("POST /api/v1/alert-rules", s.with(tenancy.ActionManage, s.createAlertRule))
	mux.HandleFunc("PATCH /api/v1/alert-rules/{id}", s.with(tenancy.ActionManage, s.updateAlertRule))
	mux.HandleFunc("DELETE /api/v1/alert-rules/{id}", s.with(tenancy.ActionManage, s.deleteAlertRule))
}

type ruleIn struct {
	ServiceID          *string                `json:"service_id"`
	Name               *string                `json:"name"`
	Enabled            *bool                  `json:"enabled"`
	Position           *int                   `json:"position"`
	Conditions         *[]alertrule.Condition `json:"conditions"`
	Action             *string                `json:"action"`
	RouteServiceID     *string                `json:"route_service_id"`
	SetUrgency         *string                `json:"set_urgency"`
	SetSeverity        *string                `json:"set_severity"`
	GroupWindowSeconds *int                   `json:"group_window_seconds"`
	GroupBy            *[]string              `json:"group_by"`
	ExpiresAt          *time.Time             `json:"expires_at"`
	NeverExpires       bool                   `json:"never_expires"` // PATCH: clear expires_at
}

const ruleCols = `id::text, service_id::text, name, position, enabled, conditions_json, action,
	coalesce(route_service_id::text,''), coalesce(set_urgency,''), coalesce(set_severity,''), group_by_json, group_window_seconds, expires_at`

type scanner interface{ Scan(dest ...any) error }

func scanRule(row scanner) (alertrule.Rule, error) {
	var r alertrule.Rule
	var cond, grp []byte
	if err := row.Scan(&r.ID, &r.ServiceID, &r.Name, &r.Position, &r.Enabled, &cond, &r.Action,
		&r.RouteServiceID, &r.SetUrgency, &r.SetSeverity, &grp, &r.GroupWindowSeconds, &r.ExpiresAt); err != nil {
		return r, err
	}
	_ = json.Unmarshal(cond, &r.Conditions)
	_ = json.Unmarshal(grp, &r.GroupBy)
	if r.Conditions == nil {
		r.Conditions = []alertrule.Condition{}
	}
	return r, nil
}

func (s *Server) listAlertRules(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	q := `SELECT ` + ruleCols + `, now() FROM alert_rule `
	args := []any{}
	if svc := r.URL.Query().Get("service_id"); svc != "" {
		q += `WHERE service_id = $1::uuid `
		args = append(args, svc)
	}
	rows, err := tx.Query(ctx, q+`ORDER BY service_id, position, created_at, id LIMIT 1000`, args...)
	if err != nil {
		return nil, 0, bad("service_id is not valid")
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var now time.Time
		var rl alertrule.Rule
		var cond, grp []byte
		if err := rows.Scan(&rl.ID, &rl.ServiceID, &rl.Name, &rl.Position, &rl.Enabled, &cond, &rl.Action,
			&rl.RouteServiceID, &rl.SetUrgency, &rl.SetSeverity, &grp, &rl.GroupWindowSeconds, &rl.ExpiresAt, &now); err != nil {
			return nil, 0, err
		}
		_ = json.Unmarshal(cond, &rl.Conditions)
		_ = json.Unmarshal(grp, &rl.GroupBy)
		if rl.Conditions == nil {
			rl.Conditions = []alertrule.Condition{}
		}
		if rl.GroupBy == nil {
			rl.GroupBy = []string{}
		}
		out = append(out, map[string]any{"id": rl.ID, "service_id": rl.ServiceID, "name": rl.Name, "position": rl.Position,
			"enabled": rl.Enabled, "conditions": rl.Conditions, "action": rl.Action, "route_service_id": rl.RouteServiceID,
			"set_urgency": rl.SetUrgency, "set_severity": rl.SetSeverity, "group_by": rl.GroupBy, "group_window_seconds": rl.GroupWindowSeconds, "expires_at": rl.ExpiresAt,
			"expired": rl.ExpiresAt != nil && !rl.ExpiresAt.After(now)})
	}
	return map[string]any{"alert_rules": out}, http.StatusOK, rows.Err()
}

func (s *Server) createAlertRule(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in ruleIn
	if err := decodeBody(r, &in); err != nil || in.ServiceID == nil || *in.ServiceID == "" || in.Name == nil || in.Action == nil {
		return nil, 0, bad("service_id, name and action are required")
	}
	rule := alertrule.Rule{ServiceID: *in.ServiceID, Name: *in.Name, Action: *in.Action, Enabled: true, Conditions: []alertrule.Condition{}}
	applyRuleIn(&rule, in)
	if err := rule.Validate(); err != nil {
		return nil, 0, bad(err.Error())
	}
	if in.ExpiresAt != nil && !in.ExpiresAt.After(time.Now()) {
		return nil, 0, bad("expires_at is in the past")
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM alert_rule WHERE service_id = $1::uuid`, rule.ServiceID).Scan(&n); err != nil {
		return nil, 0, bad("service_id is not valid")
	}
	if n >= maxRulesPerService {
		return nil, 0, bad("a service can have at most 50 rules")
	}
	if rule.Position == 0 {
		rule.Position = (n + 1) * 10 // appended; leaves room to insert between rules
	}
	id, err := insertRule(ctx, tx, rule, userID)
	if err != nil {
		return nil, 0, bad("could not create the rule (unknown service)")
	}
	return map[string]any{"id": id}, http.StatusCreated, nil
}

func applyRuleIn(rule *alertrule.Rule, in ruleIn) {
	if in.Name != nil {
		rule.Name = *in.Name
	}
	if in.Enabled != nil {
		rule.Enabled = *in.Enabled
	}
	if in.Position != nil {
		rule.Position = *in.Position
	}
	if in.Conditions != nil {
		rule.Conditions = *in.Conditions
	}
	if in.Action != nil {
		rule.Action = *in.Action
	}
	if in.RouteServiceID != nil {
		rule.RouteServiceID = *in.RouteServiceID
	}
	if in.SetUrgency != nil {
		rule.SetUrgency = *in.SetUrgency
	}
	if in.SetSeverity != nil {
		rule.SetSeverity = *in.SetSeverity
	}
	if in.GroupBy != nil {
		rule.GroupBy = *in.GroupBy
		if len(rule.GroupBy) == 0 {
			rule.GroupWindowSeconds = 0
		}
	}
	if in.GroupWindowSeconds != nil {
		rule.GroupWindowSeconds = *in.GroupWindowSeconds
	}
	if in.ExpiresAt != nil {
		rule.ExpiresAt = in.ExpiresAt
	}
	if in.NeverExpires {
		rule.ExpiresAt = nil
	}
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func insertRule(ctx context.Context, tx tenancy.TenantTx, rl alertrule.Rule, userID string) (string, error) {
	cond, _ := json.Marshal(rl.Conditions)
	grp, _ := json.Marshal(append([]string{}, rl.GroupBy...))
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO alert_rule (org_id, service_id, name, position, enabled, conditions_json, action,
	      route_service_id, set_urgency, set_severity, group_by_json, expires_at, created_by, group_window_seconds)
	    VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6::jsonb,$7,$8::uuid,$9,$10,$11::jsonb,$12,$13::uuid,$14) RETURNING id::text`,
		tx.OrgID(), rl.ServiceID, rl.Name, rl.Position, rl.Enabled, cond, rl.Action,
		nilIfEmpty(rl.RouteServiceID), nilIfEmpty(rl.SetUrgency), nilIfEmpty(rl.SetSeverity), grp, rl.ExpiresAt, nilIfEmpty(userID), rl.GroupWindowSeconds).Scan(&id)
	return id, err
}

// updateAlertRule changes a rule. The whole result is validated again, so a patch cannot leave a
// rule in a shape that creating it would have refused (for example a suppress rule with no condition).
func (s *Server) updateAlertRule(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	var in ruleIn
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("invalid body")
	}
	cur, err := scanRule(tx.QueryRow(ctx, `SELECT `+ruleCols+` FROM alert_rule WHERE id = $1::uuid FOR UPDATE`, id))
	if err != nil {
		return nil, 0, notFound("rule not found")
	}
	in.ServiceID = nil // a rule does not move between services
	applyRuleIn(&cur, in)
	if err := cur.Validate(); err != nil {
		return nil, 0, bad(err.Error())
	}
	if in.ExpiresAt != nil && !in.ExpiresAt.After(time.Now()) {
		return nil, 0, bad("expires_at is in the past")
	}
	cond, _ := json.Marshal(cur.Conditions)
	grp, _ := json.Marshal(append([]string{}, cur.GroupBy...))
	if _, err := tx.Exec(ctx, `UPDATE alert_rule SET name=$2, position=$3, enabled=$4, conditions_json=$5::jsonb, action=$6,
	      route_service_id=$7::uuid, set_urgency=$8, set_severity=$9, group_by_json=$10::jsonb, expires_at=$11, group_window_seconds=$12 WHERE id = $1::uuid`,
		id, cur.Name, cur.Position, cur.Enabled, cond, cur.Action, nilIfEmpty(cur.RouteServiceID),
		nilIfEmpty(cur.SetUrgency), nilIfEmpty(cur.SetSeverity), grp, cur.ExpiresAt, cur.GroupWindowSeconds); err != nil {
		return nil, 0, bad("could not update the rule (unknown service)")
	}
	return map[string]any{"status": "updated"}, http.StatusOK, nil
}

func (s *Server) deleteAlertRule(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM alert_rule WHERE id = $1::uuid`, r.PathValue("id"))
	if err != nil {
		return nil, 0, bad("rule id is not valid")
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("rule not found")
	}
	return map[string]any{"status": "deleted"}, http.StatusOK, nil
}
