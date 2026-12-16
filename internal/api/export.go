package api

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
)

// A full export of one organization's data, so nobody is locked in. Administrators and owners only (it contains
// member addresses and everything said on incidents); never an automation token.
//
// Two rules keep it safe to hand over:
//   - Every table is listed by name with the exact columns it exports. A column that is not listed is not exported, so
//     a secret added to a table tomorrow stays out until someone chooses otherwise; export_test.go fails when a table
//     or column appears that is neither exported nor deliberately withheld.
//   - Credentials never leave: token hashes, sealed secrets, session hashes and anything a recipient could use to act
//     as a person, a service, an agent or a status page. Heartbeat ping URLs and service tokens therefore cannot be
//     exported and are issued again when imported.
//
// The data is read in one read-only repeatable-read transaction, so it is a single consistent moment. It is written
// as it is read, so a large export does not sit in memory.

type exportSet struct {
	Name     string   // the key in JSON and the file name in the CSV archive
	Table    string   // "" when SQL is given
	Cols     []string // exactly what is exported, in order
	Withheld []string // columns of Table deliberately not exported (org_id is always left out: it is the same on every row)
	Order    string
	Where    string // may use $1, the organization id
	SQL      string // replaces the generated SELECT
}

func (e exportSet) sql() string {
	if e.SQL != "" {
		return e.SQL
	}
	q := "SELECT " + strings.Join(e.Cols, ", ") + " FROM " + e.Table
	if e.Where != "" {
		q += " WHERE " + e.Where
	}
	return q + " ORDER BY " + e.Order
}

func cols(s string) []string { return strings.Fields(strings.ReplaceAll(s, ",", " ")) }

var exportSets = []exportSet{
	{Name: "organization", Table: "org", Cols: cols("id name slug created_at fallback_service_id evidence_retention_days change_retention_days custom_kinds_enabled"), Where: "id = $1::uuid", Order: "id"},
	{Name: "members", Cols: cols("id email name timezone role"),
		SQL: `SELECT u.id::text AS id, u.email, u.name, u.timezone, m.role FROM membership m JOIN app_user u ON u.id = m.user_id ORDER BY u.email`},
	{Name: "services", Table: "service", Cols: cols("id name slug escalation_policy_id auto_resolve auto_resolve_seconds hold_max_seconds runbook_url incident_room incident_room_urgency archived_at created_at"), Withheld: cols("email_address_hash"), Order: "created_at, id"},
	{Name: "service_dependencies", Table: "service_dependency", Cols: cols("service_id upstream_id created_at"), Order: "service_id, upstream_id"},
	{Name: "escalation_policies", Table: "escalation_policy", Cols: cols("id name repeat_count"), Order: "name, id"},
	{Name: "escalation_channels", Table: "escalation_channel", Withheld: cols("destination"), Cols: cols("id name"), Order: "name, id"},
	{Name: "escalation_steps", Table: "escalation_step", Cols: cols("policy_id step_index delay_seconds target_kind target_id additional_targets routing assignment_count"), Order: "policy_id, step_index"},
	{Name: "schedules", Table: "schedule", Cols: cols("id name timezone"), Order: "name, id"},
	{Name: "schedule_layers", Table: "schedule_layer", Cols: cols("id schedule_id layer_index rotation_kind shift_length_seconds handoff_at_utc users_json windows timezone"), Order: "schedule_id, layer_index"},
	{Name: "schedule_overrides", Table: "override", Cols: cols("id schedule_id user_id starts_at_utc ends_at_utc"), Order: "starts_at_utc, id"},
	{Name: "alert_rules", Table: "alert_rule", Cols: cols("id service_id name position enabled conditions_json action route_service_id set_urgency set_severity group_by_json group_window_seconds expires_at created_by created_at"), Order: "position, id"},
	{Name: "langfuse_hooks", Table: "langfuse_hook", Cols: cols("id service_id project_id"), Withheld: cols("secret_enc secret_hash"), Order: "id"},
	{Name: "langfuse_monitors", Table: "langfuse_monitor", Cols: cols("service_id project_id monitor_id observed_at recovered"), Order: "service_id, project_id, monitor_id"},
	{Name: "inbound_mappings", Table: "inbound_mapping", Cols: cols("id service_id name config_json created_at"), Order: "created_at, id"},
	{Name: "workflow_schedules", Table: "workflow_schedule", Cols: cols("id service_id name next_at"), Withheld: cols("config token_hash"), Order: "id"},
	{Name: "workflow_executions", Table: "workflow_execution", Cols: cols("id schedule_id due_at manual state attempts github_id started_at deadline finished_at"), Order: "due_at,id"},
	{Name: "github_routes", Table: "github_route", Cols: cols("id installation_id repo_pattern service_id created_at"), Order: "created_at, id"},
	{Name: "maintenance_windows", Table: "maintenance_window", Cols: cols("id service_id name starts_at ends_at recurrence repeat_until timezone public_note cancelled_at created_by created_at"), Order: "starts_at, id"},
	{Name: "checks", Table: "check_def", Cols: cols("id service_id name kind target interval_seconds timeout_seconds config_json agent_selector_json confirm_quorum confirm_window_seconds recovery_quorum recovery_window_seconds enabled state paused_by_archive created_at"),
		Withheld: cols("version secret_enc result_token_hash resumed_at"), Order: "created_at, id"},
	{Name: "monitor_import_runs", Table: "monitor_import_run", Cols: cols("id provider source_instance plan_digest accepted service_slug agent_selector created_by created_at rolled_back_at"), Order: "created_at, id"},
	{Name: "monitor_import_items", Table: "monitor_import_item", Cols: cols("provider source_instance team object_id run_id check_id source_name source_status source_paused created_digest rolled_back_at rollback_note"), Order: "run_id, object_id"},
	{Name: "check_hourly_rollups", Table: "check_rollup_1h", Cols: cols("check_id agent_id bucket total failed latency_sum_ms latency_max_ms"), Order: "bucket, check_id, agent_id"},
	{Name: "slos", Table: "slo", Cols: cols("id check_id name target window_days enabled state created_by created_at"), Order: "created_at, id"},
	{Name: "heartbeats", Table: "heartbeat", Cols: cols("id service_id name interval_seconds grace_seconds max_duration_seconds state last_ping_at paused_by_archive created_at"),
		Withheld: cols("ping_token_hash last_start_at last_status last_duration_ms expected_by overrun"), Order: "created_at, id"},
	{Name: "status_pages", Table: "status_page", Cols: cols("id slug title published subscribe_email subscribe_sms subscribe_webhook subscribe_slack audience created_at"), Order: "created_at, id"},
	{Name: "status_page_components", Table: "status_page_component", Cols: cols("page_id service_id display_name sort_order subscription_key"), Order: "page_id, sort_order, service_id"},
	{Name: "status_posts", Table: "status_post", Cols: cols("id page_id title body state started_at resolved_at components"),
		Withheld: cols("delivery_batch"), Order: "started_at, id"},
	{Name: "custom_domains", Table: "custom_domain", Cols: cols("hostname page_id cert_state"), Order: "hostname"},
	{Name: "incidents", Table: "incident", Cols: cols("id service_id title source severity state urgency priority commander_id responder_ids triggered_at acked_at acked_by ack_expires_at resolved_at resolved_by resolution_note escalation_policy_id current_step repeat_remaining held_by held_until"),
		Withheld: cols("fingerprint"), Order: "triggered_at, id"},
	{Name: "incident_events", Table: "incident_event", Cols: cols("id incident_id ts kind actor detail_json"), Order: "ts, id"},
	{Name: "incident_links", Table: "incident_link", Cols: cols("a_id b_id state reasons decided_by decided_at"), Order: "a_id, b_id"},
	{Name: "incident_reviews", Table: "incident_review", Cols: cols("incident_id body status created_by updated_by created_at updated_at"), Order: "incident_id"},
	{Name: "alerts", Table: "alert", Cols: cols("id service_id dedup_key source action severity summary payload_json received_at incident_id"), Withheld: cols("fingerprint"), Order: "received_at, id"},
	{Name: "evidence", Table: "evidence", Cols: cols("id incident_id investigator collected_at expires_at body_json redacted"), Order: "collected_at, id"},
	{Name: "changes", Table: "change_event", Cols: cols("id service_id ts kind title url actor external_id created_at created_by"), Order: "ts, id"},
	{Name: "audit_log", Table: "audit_log", Cols: cols("id ts actor action subject detail_json"), Order: "id"},
	{Name: "automation_agents", Table: "automation_agent", Cols: cols("id name role scopes token_hint expires_at revoked_at rate_per_minute created_by created_at last_used_at"), Withheld: cols("token_hash"), Order: "created_at, id"},
	{Name: "automation_policy", Table: "automation_policy", Cols: cols("require_approval updated_by updated_at"), Order: "updated_at"},
	{Name: "agents", Table: "agent", Cols: cols("id name labels state version last_seen_at created_at"),
		Withheld: cols("session_hash prev_session_hash prev_valid_until protocol_minor clock_skew_ms last_batch_seq"), Order: "created_at, id"},
	{Name: "agent_check_kinds", Table: "agent_kind", Cols: cols("agent_id name title target_label target_placeholder schema_json declared_at"), Withheld: cols("secrets"), Order: "agent_id, name"},
}

// exportExempt names every other table that holds an organization's rows and why it is not exported. A new table must
// be added here or to exportSets: export_test.go fails until someone decides.
var exportExempt = map[string]string{
	"agent_assignment":         "which agent runs which check: runtime wiring, rebuilt when an agent enrols",
	"agent_enrolment":          "enrolment tokens: credentials",
	"agent_event":              "agent connection log: operational noise",
	"agent_event_floor":        "bookkeeping for the agent log",
	"agent_proposal":           "the queue of actions waiting for approval: transient",
	"check_agent_state":        "scheduler state",
	"check_artifact":           "screenshots and recordings: binary, large; fetch from the check's page",
	"check_gap":                "derived from check results",
	"check_rollup_1m":          "per-minute detail; the hourly rollups are exported",
	"hosted_domain":            "hosted-location settings: operator-managed",
	"hosted_enable":            "hosted-location settings: operator-managed",
	"ical_token":               "calendar feed tokens: credentials",
	"incident_merge":           "bookkeeping for merged incidents; the links are exported",
	"incident_room":            "references to chat rooms in another service",
	"incident_search":          "search index: derived",
	"incident_search_dirty":    "search index queue: derived",
	"membership":               "exported as members (joined to the person)",
	"notification":             "delivery queue",
	"notification_rule":        "personal paging preferences: they belong to each person and point at contact methods, which are not exported",
	"org_quota":                "limits set by whoever runs the installation, not part of an organization's own data",
	"reliability_report":       "generated reports: derived",
	"reliability_report_pref":  "per-person report preference",
	"service_token":            "credentials: services get a new token when imported",
	"shift":                    "derived from schedules",
	"shift_reminder_pref":      "per-person preference",
	"status_subscribe_attempt": "rate-limit bookkeeping",
	"broadcast_subscription":   "trusted issuer pins require independent approval at the destination",
	"broadcast_receipt":        "local replay protection bound to subscription history",
	"broadcast_key":            "sealed signing keys excluded; public history available via issuer discovery",
	"incident_broadcast":       "signed public history available via the public feed",
	"lifecycle_hook":           "outbound destinations contain secrets",
	"member_invite":            "temporary invitations contain credentials and personal addresses",
	"status_subscriber":        "other people's contact details, held for the status page; not the organization's data to hand over",
	"swap_request":             "transient",
	"timer":                    "scheduler queue",
}

// exportNotes is written into every export so a reader knows what is and is not there.
var exportNotes = []string{
	"Credentials are never exported: the stored form of every token and sign-in credential, sealed secrets and session data. Heartbeat ping URLs, service tokens, automation tokens and calendar feed links are issued again after an import.",
	"Contact methods (the addresses people are paged on) and personal notification rules belong to each person and are not exported. Status page subscribers are not exported.",
	"Raw check results and per-minute rollups are not exported; hourly rollups are.",
	"Empty cells in the CSV files can mean either an empty value or no value. The JSON export is the faithful one.",
}

var exportBusy sync.Map // organization id -> struct{}: one export at a time per organization

func (s *Server) exportRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/export", s.handleExport)
}

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(bearer(r), agentTokenPrefix) {
		httpErr(w, http.StatusForbidden, "this endpoint is not available to automation tokens")
		return
	}
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "csv" {
		httpErr(w, http.StatusBadRequest, "format must be json or csv")
		return
	}
	userID, orgID, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	var slug string
	if err := s.Store.InTenant(ctx, orgID, userID, func(tx tenancy.TenantTx) error {
		role, err := tx.RoleOf(ctx, userID)
		if err != nil {
			return err
		}
		if !tenancy.Can(role, tenancy.ActionManage) {
			return apiError{http.StatusForbidden, "forbidden"}
		}
		if err := tx.QueryRow(ctx, `SELECT slug FROM org WHERE id = $1::uuid`, orgID).Scan(&slug); err != nil {
			return err
		}
		// Written first and on its own, so an export that fails half way still leaves its record.
		return tx.Audit(ctx, "user:"+userID, "export.create", orgID, map[string]any{"format": format})
	}); err != nil {
		s.writeError(w, r, err)
		return
	}
	if _, busy := exportBusy.LoadOrStore(orgID, struct{}{}); busy {
		w.Header().Set("Retry-After", "30")
		httpErr(w, http.StatusTooManyRequests, "an export of this organization is already running")
		return
	}
	defer exportBusy.Delete(orgID)

	stamp := time.Now().UTC().Format("20060102-150405")
	name := "openduty-export-" + safeFileName(slug) + "-" + stamp
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if format == "json" {
		h.Set("Content-Type", "application/json")
		h.Set("Content-Disposition", `attachment; filename="`+name+`.json"`)
	} else {
		h.Set("Content-Type", "application/zip")
		h.Set("Content-Disposition", `attachment; filename="`+name+`.zip"`)
	}
	bw := bufio.NewWriterSize(w, 64<<10)
	err := s.Store.InTenantSnapshot(ctx, orgID, userID, func(tx tenancy.TenantTx) error {
		if format == "json" {
			return writeExportJSON(ctx, tx, bw)
		}
		return writeExportZip(ctx, tx, bw)
	})
	if err == nil {
		err = bw.Flush()
	}
	if err != nil {
		// Part of the file has gone. Cutting the connection makes the download fail; a half file must not look whole.
		s.log().Error("export failed", "err", err)
		panic(http.ErrAbortHandler)
	}
}

var unsafeName = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func safeFileName(s string) string {
	s = strings.Trim(unsafeName.ReplaceAllString(s, "-"), "-.")
	if s == "" {
		return "org"
	}
	return s
}

func exportArgs(e exportSet, tx tenancy.TenantTx) []any {
	if strings.Contains(e.Where, "$1") {
		return []any{tx.OrgID()}
	}
	return nil
}

func writeExportJSON(ctx context.Context, tx tenancy.TenantTx, w *bufio.Writer) error {
	meta, _ := json.Marshal(map[string]any{"format": "openduty-export", "version": 1, "exported_at": time.Now().UTC().Format(time.RFC3339), "notes": exportNotes})
	w.Write(meta[:len(meta)-1]) // drop the closing brace: the tables follow in the same object
	counts := map[string]int{}
	for _, e := range exportSets {
		rows, err := tx.Query(ctx, "SELECT to_jsonb(r) FROM ("+e.sql()+") r", exportArgs(e, tx)...)
		if err != nil {
			return fmt.Errorf("%s: %w", e.Name, err)
		}
		key, _ := json.Marshal(e.Name)
		w.WriteString(",")
		w.Write(key)
		w.WriteString(":[")
		n := 0
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				rows.Close()
				return fmt.Errorf("%s: %w", e.Name, err)
			}
			if n > 0 {
				w.WriteString(",")
			}
			w.Write(raw)
			n++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("%s: %w", e.Name, err)
		}
		w.WriteString("]")
		counts[e.Name] = n
	}
	c, _ := json.Marshal(counts)
	w.WriteString(`,"counts":`)
	w.Write(c)
	_, err := w.WriteString("}\n")
	return err
}

// csvSafe stops a spreadsheet from running a cell as a formula: text that starts with = + - @ or a control
// character gets a leading apostrophe, unless it is a plain number. (The JSON export is the faithful copy.)
var plainNumber = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)

func csvSafe(v string) string {
	if v == "" {
		return v
	}
	switch v[0] {
	case '=', '+', '-', '@', '\t', '\r', '\n':
		if !plainNumber.MatchString(v) {
			return "'" + v
		}
	}
	return v
}

func writeExportZip(ctx context.Context, tx tenancy.TenantTx, w io.Writer) error {
	zw := zip.NewWriter(w)
	counts := map[string]int{}
	for _, e := range exportSets {
		var sel []string
		for _, c := range e.Cols {
			sel = append(sel, "r."+c+"::text")
		}
		rows, err := tx.Query(ctx, "SELECT "+strings.Join(sel, ", ")+" FROM ("+e.sql()+") r", exportArgs(e, tx)...)
		if err != nil {
			return fmt.Errorf("%s: %w", e.Name, err)
		}
		f, err := zw.Create(e.Name + ".csv")
		if err != nil {
			rows.Close()
			return err
		}
		cw := csv.NewWriter(f)
		_ = cw.Write(e.Cols)
		n := 0
		vals := make([]*string, len(e.Cols))
		ptrs := make([]any, len(vals))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return fmt.Errorf("%s: %w", e.Name, err)
			}
			rec := make([]string, len(vals))
			for i, v := range vals {
				if v != nil {
					rec[i] = csvSafe(*v)
				}
			}
			_ = cw.Write(rec)
			n++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("%s: %w", e.Name, err)
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			return err
		}
		counts[e.Name] = n
	}
	f, err := zw.Create("manifest.json")
	if err != nil {
		return err
	}
	m, _ := json.MarshalIndent(map[string]any{"format": "openduty-export", "version": 1, "exported_at": time.Now().UTC().Format(time.RFC3339), "files": counts, "notes": exportNotes}, "", "  ")
	if _, err := f.Write(append(m, '\n')); err != nil {
		return err
	}
	return zw.Close()
}
