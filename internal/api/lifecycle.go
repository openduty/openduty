package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/tenancy"
)

// Undoing configuration. Every delete is refused with a 409 that says what still depends on the object, so
// nothing is removed from under something else, and every delete is audited (the request wrapper records the
// call; the entries here keep the name, which is gone afterwards).

func (s *Server) lifecycleRoutes(mux *routeMux) {
	mux.HandleFunc("DELETE /api/v1/checks/{id}", s.with(tenancy.ActionManage, s.deleteCheck))
	mux.HandleFunc("DELETE /api/v1/services/{id}", s.with(tenancy.ActionManage, s.deleteService))
	mux.HandleFunc("DELETE /api/v1/escalation-policies/{id}", s.with(tenancy.ActionManage, s.deletePolicy))
	mux.HandleFunc("DELETE /api/v1/schedules/{id}", s.with(tenancy.ActionManage, s.deleteSchedule))
}

// validID returns the id in lower case, or a 400.
func validID(r *http.Request, what string) (string, error) {
	id := strings.ToLower(r.PathValue("id"))
	if !uuidRE.MatchString(id) {
		return "", bad("not a valid " + what + " id")
	}
	return id, nil
}

// plural formats "3 checks" / "1 check".
func plural(n int, one string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", one)
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// blockers runs count queries and describes the non-zero ones, or returns "".
func blockers(ctx context.Context, tx tenancy.TenantTx, id string, q []struct{ noun, sql string }) (string, error) {
	var parts []string
	for _, x := range q {
		var n int
		if err := tx.QueryRow(ctx, x.sql, id).Scan(&n); err != nil {
			return "", err
		}
		if n > 0 {
			parts = append(parts, plural(n, x.noun))
		}
	}
	return strings.Join(parts, ", "), nil
}

// resolveOpen resolves the alert a check currently has open, which its state says: down is the outage alert, partial
// the warning. A check that is up or unknown has nothing open, and resolving anyway would write alert history
// for something that never happened.
func (s *Server) resolveOpen(ctx context.Context, tx tenancy.TenantTx, svc, id, state string) error {
	switch state {
	case "down":
		return s.Engine.Raiser().Resolve(ctx, tx, svc, "check:"+id, "check")
	case "partial":
		return s.Engine.Raiser().Resolve(ctx, tx, svc, "check:"+id+":partial", "check")
	}
	return nil
}

// setCheckEnabled pauses or resumes a check. Pausing resolves its open alerts (a paused check must not keep
// anyone paged), drops its agent assignments and forgets its state; resuming restarts the silence clock.
func (s *Server) setCheckEnabled(ctx context.Context, tx tenancy.TenantTx, id string, on bool) error {
	var svc, state string
	var was bool
	if err := tx.QueryRow(ctx, `SELECT service_id::text, enabled, state FROM check_def WHERE id = $1::uuid FOR UPDATE`, id).Scan(&svc, &was, &state); err != nil {
		return err
	}
	if was == on {
		return nil
	}
	if !on {
		if err := s.resolveOpen(ctx, tx, svc, id, state); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE check_def SET enabled = false, state = 'unknown', version = version + 1 WHERE id = $1::uuid`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM check_agent_state WHERE check_id = $1::uuid`, id); err != nil {
			return err
		}
	} else if _, err := tx.Exec(ctx, `UPDATE check_def SET enabled = true, resumed_at = now(), version = version + 1 WHERE id = $1::uuid`, id); err != nil {
		return err
	}
	return checks.Reconcile(ctx, tx)
}

func (s *Server) deleteCheck(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	id, err := validID(r, "check")
	if err != nil {
		return nil, 0, err
	}
	var name, svc, state string
	if err := tx.QueryRow(ctx, `SELECT name, service_id::text, state FROM check_def WHERE id = $1::uuid FOR UPDATE`, id).Scan(&name, &svc, &state); err != nil {
		return nil, 0, notFound("check not found")
	}
	why, err := blockers(ctx, tx, id, []struct{ noun, sql string }{{"SLO", `SELECT count(*) FROM slo WHERE check_id = $1::uuid`}})
	if err != nil {
		return nil, 0, err
	}
	if why != "" {
		return nil, 0, conflict("this check has " + why + "; remove them first")
	}
	if err := s.resolveOpen(ctx, tx, svc, id, state); err != nil {
		return nil, 0, err
	}
	// Its measurements go with it: they belong to the check, and nothing refers to them.
	for _, t := range []string{"check_result", "check_rollup_1m", "check_rollup_1h"} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+t+` WHERE check_id = $1::uuid`, id); err != nil {
			return nil, 0, err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM check_def WHERE id = $1::uuid`, id); err != nil {
		return nil, 0, err
	}
	if err := tx.Audit(ctx, "user:"+userID, "check.delete", id, map[string]any{"name": name}); err != nil {
		return nil, 0, err
	}
	return map[string]any{"deleted": true, "name": name}, http.StatusOK, checks.Reconcile(ctx, tx)
}

func (s *Server) deleteService(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	id, err := validID(r, "service")
	if err != nil {
		return nil, 0, err
	}
	var name string
	var fallback bool
	if err := tx.QueryRow(ctx, `SELECT name, EXISTS (SELECT 1 FROM org WHERE fallback_service_id = $1::uuid) FROM service WHERE id = $1::uuid FOR UPDATE`, id).Scan(&name, &fallback); err != nil {
		return nil, 0, notFound("service not found")
	}
	if fallback {
		return nil, 0, conflict("this is the organization's fallback service, which receives alerts that have nowhere else to go")
	}
	// History is kept: incidents and alerts refer to the service for good.
	hist, err := blockers(ctx, tx, id, []struct{ noun, sql string }{
		{"incident", `SELECT count(*) FROM incident WHERE service_id = $1::uuid`},
		{"alert", `SELECT count(*) FROM alert WHERE service_id = $1::uuid`},
	})
	if err != nil {
		return nil, 0, err
	}
	if hist != "" {
		return nil, 0, conflict("this service has " + hist + ", which are kept as history, so it cannot be deleted")
	}
	deps, err := blockers(ctx, tx, id, []struct{ noun, sql string }{
		{"check", `SELECT count(*) FROM check_def WHERE service_id = $1::uuid`},
		{"heartbeat", `SELECT count(*) FROM heartbeat WHERE service_id = $1::uuid`},
		{"alert rule", `SELECT count(*) FROM alert_rule WHERE service_id = $1::uuid OR route_service_id = $1::uuid`},
		{"inbound mapping", `SELECT count(*) FROM inbound_mapping WHERE service_id = $1::uuid`},
		{"maintenance window", `SELECT count(*) FROM maintenance_window WHERE service_id = $1::uuid`},
		{"status page component", `SELECT count(*) FROM status_page_component WHERE service_id = $1::uuid`},
		{"broadcast subscription", `SELECT count(*) FROM broadcast_subscription WHERE active_service_id = $1::uuid`},
		{"GitHub route", `SELECT count(*) FROM github_route WHERE service_id = $1::uuid`},
	})
	if err != nil {
		return nil, 0, err
	}
	if deps != "" {
		return nil, 0, conflict("this service still has " + deps + "; remove them first")
	}
	if _, err := tx.Exec(ctx, `DELETE FROM service WHERE id = $1::uuid`, id); err != nil {
		return nil, 0, err
	}
	return map[string]any{"deleted": true, "name": name}, http.StatusOK, tx.Audit(ctx, "user:"+userID, "service.delete", id, map[string]any{"name": name})
}

func (s *Server) deletePolicy(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	id, err := validID(r, "escalation policy")
	if err != nil {
		return nil, 0, err
	}
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM escalation_policy WHERE id = $1::uuid FOR UPDATE`, id).Scan(&name); err != nil {
		return nil, 0, notFound("escalation policy not found")
	}
	why, err := blockers(ctx, tx, id, []struct{ noun, sql string }{
		{"service", `SELECT count(*) FROM service WHERE escalation_policy_id = $1::uuid`},
		{"incident", `SELECT count(*) FROM incident WHERE escalation_policy_id = $1::uuid`},
	})
	if err != nil {
		return nil, 0, err
	}
	if why != "" {
		return nil, 0, conflict("this policy is used by " + why + " (incidents keep the policy they were paged with); it cannot be deleted")
	}
	if _, err := tx.Exec(ctx, `DELETE FROM escalation_policy WHERE id = $1::uuid`, id); err != nil {
		return nil, 0, err
	}
	return map[string]any{"deleted": true, "name": name}, http.StatusOK, tx.Audit(ctx, "user:"+userID, "escalation_policy.delete", id, map[string]any{"name": name})
}

func (s *Server) deleteSchedule(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	id, err := validID(r, "schedule")
	if err != nil {
		return nil, 0, err
	}
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM schedule WHERE id = $1::uuid FOR UPDATE`, id).Scan(&name); err != nil {
		return nil, 0, notFound("schedule not found")
	}
	why, err := blockers(ctx, tx, id, []struct{ noun, sql string }{
		{"escalation policy step", `SELECT count(*) FROM escalation_step WHERE (target_kind = 'schedule' AND target_id = $1::uuid) OR additional_targets @> jsonb_build_array(jsonb_build_object('target_kind','schedule','target_id',$1::uuid))`},
	})
	if err != nil {
		return nil, 0, err
	}
	if why != "" {
		return nil, 0, conflict("this schedule is targeted by " + why + "; change the policy first")
	}
	if _, err := tx.Exec(ctx, `DELETE FROM schedule WHERE id = $1::uuid`, id); err != nil {
		return nil, 0, err
	}
	return map[string]any{"deleted": true, "name": name}, http.StatusOK, tx.Audit(ctx, "user:"+userID, "schedule.delete", id, map[string]any{"name": name})
}
