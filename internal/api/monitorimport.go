package api

// Importing monitors (issue #129): plan against an organization, apply the approved checks disabled, enable chosen
// ones after review, and roll back. The provider adapters and the classification rules live in internal/importer and
// know nothing about a database; this file is the part that does.
//
// The guarantees, in the order a run meets them:
//
//   - A plan writes nothing. It reads the organization (the target service and its policy, the agents a selector
//     matches, the checks and earlier imports that could clash, the check quota) inside a transaction it rolls back.
//   - A plan has a digest over everything it decided. Apply recomputes the plan and refuses if the digest differs, so
//     a plan made before the source or the organization changed is never applied.
//   - Apply creates checks disabled, in one tenant transaction, and records a manifest. It never creates a check for a
//     source monitor that already has one, never changes an existing check, and never deletes anything.
//   - Enabling is a separate, explicit step per monitor, and a monitor that was paused in the source cannot be enabled
//     by it.
//   - Rollback disables the checks of a run that are still exactly as they were created, and flags the others for
//     review. It never deletes a check and never writes to the source.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/importer"
	"github.com/openduty/openduty/internal/tenancy"
)

// ImportMapping says where the imported monitors go.
type ImportMapping struct {
	Service string `json:"service"` // slug of an existing service; its escalation policy is the one that will route the checks
	// Selector picks the agents that run the checks. An empty selector matches every agent, so it is only accepted
	// together with AllAgents, which is the operator saying so.
	Selector  map[string]string `json:"agent_selector"`
	AllAgents bool              `json:"all_agents"`
}

// Plan item states.
const (
	PlanCreate      = "create"
	PlanUnchanged   = "unchanged"
	PlanConflict    = "conflict"
	PlanManual      = "manual"
	PlanUnsupported = "unsupported"
)

// PlannedItem is one monitor in a plan.
type PlannedItem struct {
	importer.Item
	Key      string   `json:"key"`
	State    string   `json:"state"`
	Conflict string   `json:"conflict,omitempty"`
	Diff     []string `json:"diff,omitempty"` // redacted, for a conflict caused by a changed source
	digest   string
}

// MonitorPlan is what a dry run reports and what apply is checked against.
type MonitorPlan struct {
	Provider      string            `json:"provider"`
	Instance      string            `json:"instance"`
	Complete      bool              `json:"source_complete"`
	Service       string            `json:"service"`
	Policy        string            `json:"escalation_policy"`
	Selector      map[string]string `json:"agent_selector"`
	AllAgents     bool              `json:"all_agents"`
	MatchedAgents int               `json:"matched_agents"`
	Accepted      []string          `json:"accepted"`
	Items         []PlannedItem     `json:"items"`
	Counts        map[string]int    `json:"counts"`
	Capacity      struct {
		Existing int    `json:"existing_checks"`
		Limit    *int64 `json:"limit,omitempty"`
		New      int    `json:"new_checks"`
	} `json:"capacity"`
	// Blockers stop apply altogether, whatever is selected.
	Blockers []string `json:"blockers,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Digest   string   `json:"digest"`
}

func itemKey(m importer.Monitor) string {
	return strings.Join([]string{m.Provider, m.Instance, m.Team, m.ObjectID}, "\x1f")
}

// checkDigest identifies the content of a check as the database holds it.
func checkDigest(name, kind, target string, interval, timeout int, config, selector []byte) string {
	h := sha256.New()
	for _, p := range []string{name, kind, target, fmt.Sprint(interval), fmt.Sprint(timeout), string(config), string(selector)} {
		fmt.Fprintf(h, "%d:%s;", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func specDigest(it importer.Item, selector map[string]string) string {
	c := it.Check
	cfg, _ := json.Marshal(c.Config)
	sel, _ := json.Marshal(selector)
	return checkDigest(c.Name, c.Kind, c.Target, c.IntervalSeconds, c.TimeoutSeconds, canonicalJSON(cfg), canonicalJSON(sel))
}

// canonicalJSON re-encodes JSON with sorted keys, the way jsonb text sorts them, so a spec and a stored row compare.
func canonicalJSON(b []byte) []byte {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return b
	}
	out, _ := json.Marshal(v) // encoding/json sorts map keys
	return out
}

var reservedSelector = []string{"hosted", "hosted_location"}

// PlanMonitorImport reads the organization and classifies every monitor of src. It writes nothing.
func PlanMonitorImport(ctx context.Context, store *tenancy.Store, org string, src *importer.Source, mp ImportMapping, opt importer.Options) (*MonitorPlan, error) {
	var plan *MonitorPlan
	rollback := errors.New("plan is read-only")
	err := store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		p, err := planTx(ctx, tx, src, mp, opt)
		plan = p
		if err != nil {
			return err
		}
		return rollback
	})
	if err != nil && !errors.Is(err, rollback) {
		return nil, err
	}
	return plan, nil
}

func planTx(ctx context.Context, tx tenancy.TenantTx, src *importer.Source, mp ImportMapping, opt importer.Options) (*MonitorPlan, error) {
	p := &MonitorPlan{Provider: src.Provider, Instance: src.Instance, Complete: src.Complete, Service: mp.Service,
		Selector: mp.Selector, AllAgents: mp.AllAgents, Counts: map[string]int{}, Warnings: append([]string(nil), src.Warnings...)}
	if p.Selector == nil {
		p.Selector = map[string]string{}
	}
	for code := range opt.Accept {
		p.Accepted = append(p.Accepted, code)
	}
	sort.Strings(p.Accepted)
	block := func(f string, a ...any) { p.Blockers = append(p.Blockers, fmt.Sprintf(f, a...)) }

	if !src.Complete {
		block("the source read is incomplete (a page is missing or a read was interrupted): read it again before applying")
	}
	if src.Instance == "" || src.Provider == "" {
		block("the source has no provider or instance name")
	}
	// The target service and the policy that will route its checks.
	var serviceID string
	var archived bool
	err := tx.QueryRow(ctx, `SELECT s.id::text, s.archived_at IS NOT NULL, coalesce(p.name,'') FROM service s
	    LEFT JOIN escalation_policy p ON p.id = s.escalation_policy_id WHERE s.slug = $1`, mp.Service).Scan(&serviceID, &archived, &p.Policy)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		block("no service with slug %q: create it, with a policy that does not page anyone while you validate", mp.Service)
	case err != nil:
		return nil, err
	case archived:
		block("service %q is archived", mp.Service)
	}
	// The agent selector must be explicit.
	for _, k := range reservedSelector {
		if _, ok := p.Selector[k]; ok {
			block("agent selector %q is for hosted locations, which imports do not use", k)
		}
	}
	switch {
	case len(p.Selector) == 0 && !mp.AllAgents:
		block("no agent selector: name the agents that should run these checks (--agent-selector key=value), or pass --all-agents to run them on every agent")
	case len(p.Selector) > 0 && mp.AllAgents:
		block("choose either an agent selector or --all-agents, not both")
	}
	sel, _ := json.Marshal(p.Selector)
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent WHERE state = 'active' AND labels @> $1::jsonb`, sel).Scan(&p.MatchedAgents); err != nil {
		return nil, err
	}
	if p.MatchedAgents == 0 {
		p.Warnings = append(p.Warnings, "no active agent matches this selector: the checks would not run until one does")
	}
	if len(p.Selector) == 0 && mp.AllAgents {
		p.Warnings = append(p.Warnings, fmt.Sprintf("an empty selector matches every agent: %d active agent(s) would run each check", p.MatchedAgents))
	}

	// What is already there.
	existingChecks := map[string]bool{}
	rows, err := tx.Query(ctx, `SELECT name FROM check_def`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		existingChecks[n] = true
		p.Capacity.Existing++
	}
	rows.Close()
	type prior struct{ digest, run string }
	priors := map[string]prior{}
	rows, err = tx.Query(ctx, `SELECT provider, source_instance, team, object_id, created_digest, run_id::text FROM monitor_import_item`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var prov, inst, team, obj string
		var pr prior
		if err := rows.Scan(&prov, &inst, &team, &obj, &pr.digest, &pr.run); err != nil {
			rows.Close()
			return nil, err
		}
		priors[strings.Join([]string{prov, inst, team, obj}, "\x1f")] = pr
	}
	rows.Close()
	var limit int64
	switch err := tx.QueryRow(ctx, `SELECT limit_value FROM org_quota WHERE key = 'checks'`).Scan(&limit); {
	case err == nil:
		p.Capacity.Limit = &limit
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, err
	}

	// Duplicate names inside this import: none of them is created, so the outcome does not depend on order.
	names := map[string]int{}
	for _, m := range src.Monitors {
		names[strings.TrimSpace(m.Name)]++
	}
	seenKey := map[string]bool{}
	for _, m := range src.Monitors {
		key := itemKey(m)
		pi := PlannedItem{Item: importer.Classify(m, opt), Key: key}
		pi.Monitor.Target = pi.Monitor.Redacted() // in the plan, a target is only ever shown redacted
		switch pi.Item.Status {
		case importer.StatusManual:
			pi.State = PlanManual
		case importer.StatusUnsupported:
			pi.State = PlanUnsupported
		default:
			pi.State = PlanCreate
			pi.digest = specDigest(pi.Item, p.Selector)
		}
		if seenKey[key] {
			pi.State, pi.Conflict, pi.Check = PlanConflict, "this source monitor appears twice in the export", nil
		}
		seenKey[key] = true
		if pi.State == PlanCreate {
			switch pr, imported := priors[key]; {
			case imported && pr.digest == pi.digest:
				pi.State = PlanUnchanged
			case imported:
				pi.State, pi.Conflict = PlanConflict, "this monitor was imported earlier (run "+pr.run+") and its source settings have changed since: review the check by hand"
				pi.Diff = []string{"source settings differ from what was imported"}
			case names[strings.TrimSpace(m.Name)] > 1:
				pi.State, pi.Conflict = PlanConflict, fmt.Sprintf("%d monitors in this export are called %q: rename them in the source, or import them one at a time", names[strings.TrimSpace(m.Name)], m.Name)
			case existingChecks[strings.TrimSpace(m.Name)]:
				pi.State, pi.Conflict = PlanConflict, fmt.Sprintf("a check named %q already exists and was not created by this import", m.Name)
			}
			if pi.State == PlanConflict {
				pi.Check = nil
			}
		}
		if pi.State == PlanCreate {
			p.Capacity.New++
		}
		p.Counts[pi.State]++
		p.Items = append(p.Items, pi)
	}
	sort.SliceStable(p.Items, func(i, j int) bool { return p.Items[i].Key < p.Items[j].Key })
	if p.Capacity.Limit != nil && int64(p.Capacity.Existing+p.Capacity.New) > *p.Capacity.Limit {
		block("importing %d check(s) would exceed this organization's limit of %d checks (it has %d)", p.Capacity.New, *p.Capacity.Limit, p.Capacity.Existing)
	}
	p.Digest = planDigest(p, serviceID)
	return p, nil
}

// planDigest covers every decision in the plan and the facts of the organization it rests on.
func planDigest(p *MonitorPlan, serviceID string) string {
	h := sha256.New()
	w := func(parts ...string) {
		for _, s := range parts {
			fmt.Fprintf(h, "%d:%s;", len(s), s)
		}
	}
	sel, _ := json.Marshal(p.Selector)
	w(p.Provider, p.Instance, fmt.Sprint(p.Complete), p.Service, serviceID, p.Policy, string(sel), fmt.Sprint(p.AllAgents), fmt.Sprint(p.MatchedAgents),
		strings.Join(p.Accepted, ","), fmt.Sprint(p.Capacity.Existing), fmt.Sprint(p.Capacity.New), strings.Join(p.Blockers, "|"))
	for _, it := range p.Items {
		w(it.Key, it.State, it.digest, strings.Join(it.Reasons, "|"), fmt.Sprint(it.Monitor.Paused))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ImportSelection says which creatable items to apply. A partial import is only done when asked for explicitly.
type ImportSelection struct {
	All     bool     // every item in the plan that can be created
	IDs     []string // or these source object ids
	Partial bool     // the operator knows that manual, unsupported and conflicting items will be left out
}

// ImportRun is what apply did.
type ImportRun struct {
	ID      string   `json:"run_id"`
	Created []string `json:"created"` // source object ids
	Left    []string `json:"left_out"`
}

// ApplyMonitorImport applies a plan. wantDigest must be the digest of a dry run made with the same inputs: if the
// source, the mapping or the organization has changed since, the digest differs and nothing is written.
func (s *Server) ApplyMonitorImport(ctx context.Context, org string, src *importer.Source, mp ImportMapping, opt importer.Options, sel ImportSelection, wantDigest, actor string) (*ImportRun, error) {
	var run *ImportRun
	err := s.Store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		p, err := planTx(ctx, tx, src, mp, opt)
		if err != nil {
			return err
		}
		if wantDigest == "" || p.Digest != wantDigest {
			return errors.New("the plan is stale: the source, the options or this organization changed since the dry run. Run the dry run again and apply that plan")
		}
		if len(p.Blockers) > 0 {
			return fmt.Errorf("cannot apply: %s", strings.Join(p.Blockers, "; "))
		}
		chosen := map[string]bool{}
		for _, id := range sel.IDs {
			chosen[id] = true
		}
		if !sel.All && len(chosen) == 0 {
			return errors.New("select what to import: --select all, or --select with source object ids")
		}
		var leftOver int
		for _, it := range p.Items {
			if it.State != PlanCreate && it.State != PlanUnchanged {
				leftOver++
			}
		}
		if sel.All && leftOver > 0 && !sel.Partial {
			return fmt.Errorf("%d item(s) are manual, unsupported or in conflict and would be left out: this is a partial import, so say so with --partial (or select ids)", leftOver)
		}
		for id := range chosen {
			found := false
			for _, it := range p.Items {
				if it.Monitor.ObjectID == id {
					found = true
					if it.State == PlanUnchanged {
						return fmt.Errorf("monitor %s was already imported with these settings", id)
					}
					if it.State != PlanCreate {
						return fmt.Errorf("monitor %s cannot be created (%s): %s", id, it.State, strings.Join(append(it.Reasons, it.Conflict), "; "))
					}
				}
			}
			if !found {
				return fmt.Errorf("monitor %s is not in the source", id)
			}
		}
		var serviceID string
		if err := tx.QueryRow(ctx, `SELECT id::text FROM service WHERE slug=$1`, mp.Service).Scan(&serviceID); err != nil {
			return err
		}
		accepted := append([]string{}, p.Accepted...)
		var runID string
		selJSON, _ := json.Marshal(p.Selector)
		if err := tx.QueryRow(ctx, `INSERT INTO monitor_import_run (org_id, provider, source_instance, plan_digest, accepted, service_slug, agent_selector, created_by)
		    VALUES ($1::uuid,$2,$3,$4,$5::text[],$6,$7::jsonb,$8) RETURNING id::text`,
			tx.OrgID(), p.Provider, p.Instance, p.Digest, accepted, mp.Service, selJSON, actor).Scan(&runID); err != nil {
			return err
		}
		run = &ImportRun{ID: runID, Created: []string{}, Left: []string{}}
		for _, it := range p.Items {
			if it.State != PlanCreate || (!sel.All && !chosen[it.Monitor.ObjectID]) {
				if it.State != PlanUnchanged {
					run.Left = append(run.Left, it.Monitor.ObjectID)
				}
				continue
			}
			in := checkIn{ServiceID: serviceID, Name: it.Check.Name, Kind: it.Check.Kind, Target: it.Check.Target,
				IntervalSeconds: it.Check.IntervalSeconds, TimeoutSeconds: it.Check.TimeoutSeconds, Config: it.Check.Config, AgentSelector: p.Selector}
			res, status, err := s.saveCheck(ctx, tx, in, "")
			if err != nil {
				return fmt.Errorf("monitor %s (%s): %w", it.Monitor.ObjectID, it.Check.Name, err)
			}
			if status != 201 {
				return fmt.Errorf("monitor %s: the check was not created", it.Monitor.ObjectID)
			}
			checkID := res.(map[string]any)["id"].(string)
			// Disabled from the first moment it exists: it can run nowhere and page no one until someone enables it.
			if _, err := tx.Exec(ctx, `UPDATE check_def SET enabled = false WHERE id = $1::uuid`, checkID); err != nil {
				return err
			}
			digest, err := storedDigest(ctx, tx, checkID)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO monitor_import_item (org_id, provider, source_instance, team, object_id, run_id, check_id, source_name, source_status, source_paused, created_digest)
			    VALUES ($1::uuid,$2,$3,$4,$5,$6::uuid,$7::uuid,$8,$9,$10,$11)`,
				tx.OrgID(), it.Monitor.Provider, it.Monitor.Instance, it.Monitor.Team, it.Monitor.ObjectID, runID, checkID, it.Monitor.Name, it.Monitor.SourceStatus, it.Monitor.Paused, digest); err != nil {
				return fmt.Errorf("monitor %s: %w", it.Monitor.ObjectID, err)
			}
			run.Created = append(run.Created, it.Monitor.ObjectID)
		}
		if len(run.Created) == 0 {
			return errors.New("nothing to create in the selection")
		}
		return checks.Reconcile(ctx, tx)
	})
	if err != nil {
		return nil, err
	}
	return run, nil
}

func storedDigest(ctx context.Context, tx tenancy.TenantTx, checkID string) (string, error) {
	var name, kind, target string
	var interval, timeout int
	var cfg, sel string
	if err := tx.QueryRow(ctx, `SELECT name, kind, target, interval_seconds, timeout_seconds, config_json::text, agent_selector_json::text FROM check_def WHERE id = $1::uuid`, checkID).
		Scan(&name, &kind, &target, &interval, &timeout, &cfg, &sel); err != nil {
		return "", err
	}
	return checkDigest(name, kind, target, interval, timeout, canonicalJSON([]byte(cfg)), canonicalJSON([]byte(sel))), nil
}

// EnableImported turns on chosen imported checks. Each has to be named: there is no "all". A monitor that was paused
// in the source is refused, and so is one from a rolled-back run.
func (s *Server) EnableImported(ctx context.Context, org, runID string, objectIDs []string) ([]string, error) {
	if len(objectIDs) == 0 {
		return nil, errors.New("name the monitors to enable (source object ids): there is no enable-all, so each one is a decision")
	}
	var enabled []string
	err := s.Store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		var rolled *time.Time
		if err := tx.QueryRow(ctx, `SELECT rolled_back_at FROM monitor_import_run WHERE id = $1::uuid`, runID).Scan(&rolled); err != nil {
			return errors.New("no such import run")
		}
		if rolled != nil {
			return errors.New("this run was rolled back")
		}
		for _, obj := range objectIDs {
			var checkID, name string
			var paused bool
			var itemRolled *time.Time
			if err := tx.QueryRow(ctx, `SELECT check_id::text, source_name, source_paused, rolled_back_at FROM monitor_import_item WHERE run_id = $1::uuid AND object_id = $2`, runID, obj).
				Scan(&checkID, &name, &paused, &itemRolled); err != nil {
				return fmt.Errorf("monitor %s is not in this run", obj)
			}
			switch {
			case paused:
				return fmt.Errorf("monitor %s (%s) is paused in the source: an import never enables a paused monitor; enable the check by hand if you want it", obj, name)
			case itemRolled != nil:
				return fmt.Errorf("monitor %s was rolled back", obj)
			}
			if err := requireActiveServiceOfCheck(ctx, tx, checkID); err != nil {
				return err
			}
			if err := s.setCheckEnabled(ctx, tx, checkID, true); err != nil {
				return err
			}
			enabled = append(enabled, obj)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return enabled, nil
}

func requireActiveServiceOfCheck(ctx context.Context, tx tenancy.TenantTx, checkID string) error {
	var svc string
	if err := tx.QueryRow(ctx, `SELECT service_id::text FROM check_def WHERE id = $1::uuid`, checkID).Scan(&svc); err != nil {
		return err
	}
	return requireActiveService(ctx, tx, svc)
}

// RollbackReport says what a rollback did to each monitor of a run.
type RollbackReport struct {
	Disabled []string `json:"disabled"`
	Review   []string `json:"needs_review"` // edited since import: left exactly as they are
	Already  []string `json:"already_rolled_back,omitempty"`
}

// RollbackImport undoes a run's effect on routing: it disables the run's checks that are still exactly as they were
// created. A check that someone edited since is left alone and flagged for review, because disabling or reverting it
// could undo work. Nothing is deleted, and the source is never touched, so it stays available throughout.
func (s *Server) RollbackImport(ctx context.Context, org, runID string) (*RollbackReport, error) {
	rep := &RollbackReport{Disabled: []string{}, Review: []string{}}
	err := s.Store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		if err := tx.QueryRow(ctx, `SELECT id::text FROM monitor_import_run WHERE id = $1::uuid FOR UPDATE`, runID).Scan(&runID); err != nil {
			return errors.New("no such import run")
		}
		rows, err := tx.Query(ctx, `SELECT object_id, check_id::text, created_digest, rolled_back_at IS NOT NULL FROM monitor_import_item WHERE run_id = $1::uuid ORDER BY object_id`, runID)
		if err != nil {
			return err
		}
		type item struct {
			obj, check, digest string
			done               bool
		}
		var items []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.obj, &it.check, &it.digest, &it.done); err != nil {
				rows.Close()
				return err
			}
			items = append(items, it)
		}
		rows.Close()
		for _, it := range items {
			if it.done {
				rep.Already = append(rep.Already, it.obj)
				continue
			}
			now, err := storedDigest(ctx, tx, it.check)
			if err != nil {
				return err
			}
			if now != it.digest {
				rep.Review = append(rep.Review, it.obj)
				if _, err := tx.Exec(ctx, `UPDATE monitor_import_item SET rollback_note = 'edited since import: left as it is, review it' WHERE run_id = $1::uuid AND object_id = $2`, runID, it.obj); err != nil {
					return err
				}
				continue
			}
			if err := s.setCheckEnabled(ctx, tx, it.check, false); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE monitor_import_item SET rolled_back_at = now(), rollback_note = 'disabled' WHERE run_id = $1::uuid AND object_id = $2`, runID, it.obj); err != nil {
				return err
			}
			rep.Disabled = append(rep.Disabled, it.obj)
		}
		_, err = tx.Exec(ctx, `UPDATE monitor_import_run SET rolled_back_at = coalesce(rolled_back_at, now()) WHERE id = $1::uuid`, runID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return rep, nil
}

// VerifyRow compares what the imported check has observed with what the source said about the monitor.
type VerifyRow struct {
	Object   string `json:"object_id"`
	Name     string `json:"name"`
	Source   string `json:"source_status"`
	Observed string `json:"observed_state"`
	Enabled  bool   `json:"enabled"`
	Verdict  string `json:"verdict"`
}

// VerifyImport lists, for the enabled checks of a run, whether the state OpenDuty observes agrees with the source's
// last status. It reads only: it is the evidence to look at before enabling production routing.
func (s *Server) VerifyImport(ctx context.Context, org, runID string) ([]VerifyRow, error) {
	var out []VerifyRow
	err := s.Store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT i.object_id, i.source_name, i.source_status, c.state, c.enabled FROM monitor_import_item i
		    JOIN check_def c ON c.org_id = i.org_id AND c.id = i.check_id WHERE i.run_id = $1::uuid ORDER BY i.object_id`, runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r VerifyRow
			if err := rows.Scan(&r.Object, &r.Name, &r.Source, &r.Observed, &r.Enabled); err != nil {
				return err
			}
			switch {
			case !r.Enabled:
				r.Verdict = "not enabled yet"
			case r.Observed == "unknown":
				r.Verdict = "no result yet"
			case (r.Source == "up" && r.Observed == "up") || ((r.Source == "down" || r.Source == "seems down") && r.Observed == "down"):
				r.Verdict = "agrees with the source"
			case r.Source == "" || r.Source == "not checked" || r.Source == "paused":
				r.Verdict = "the source has no comparable status"
			default:
				r.Verdict = "DIFFERS from the source: look before routing"
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}
