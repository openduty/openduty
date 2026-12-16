package tenancy

import (
	"context"
	"sort"
	"testing"
)

// The tenant isolation harness. Every table in the public schema must be
// either registered here (with a probe for "rows belonging to the other org")
// or explicitly exempt. A table that is neither fails CI, so adding a table
// without thinking about tenancy is impossible to merge silently.
//
// As new access paths appear (timer, notify worker, agent ingest,
// investigator, status page) add them to accessPaths; each is exercised for
// every registered table.

// otherOrgPredicate selects rows that belong to "the other" tenant. $1 is the
// other org's id, except where noted in the entry's arg selector.
type probe struct {
	predicate string
	arg       func(f fixture) string // which fixture value to pass as $1 when running as org A
}

var registry = map[string]probe{
	"org":                    {`id = $1`, func(f fixture) string { return f.orgB }},
	"member_invite":          {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"escalation_channel":     {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"broadcast_subscription": {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"broadcast_receipt":      {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"broadcast_key":          {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"incident_broadcast":     {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"lifecycle_hook":         {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"membership":             {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"org_quota":              {`org_id = $1`, func(f fixture) string { return f.orgB }},
	// Secrets: RLS deny-all; only reachable through SECURITY DEFINER functions.
	"app_user_credential":      {`user_id = $1`, func(f fixture) string { return f.userB }},
	"session":                  {`user_id = $1`, func(f fixture) string { return f.userB }},
	"user_totp":                {`user_id = $1`, func(f fixture) string { return f.userB }},
	"recovery_code":            {`user_id = $1`, func(f fixture) string { return f.userB }},
	"login_challenge":          {`user_id = $1`, func(f fixture) string { return f.userB }},
	"oidc_identity":            {`user_id = $1`, func(f fixture) string { return f.userB }},
	"sso_ticket":               {`user_id = $1`, func(f fixture) string { return f.userB }},
	"escalation_policy":        {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"service":                  {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"service_token":            {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"schedule":                 {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"schedule_layer":           {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"override":                 {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"shift":                    {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"escalation_step":          {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"incident":                 {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"alert":                    {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"incident_event":           {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"notification":             {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"evidence":                 {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"incident_room":            {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"check_artifact":           {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"automation_agent":         {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"automation_policy":        {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"agent_proposal":           {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"incident_search":          {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"incident_link":            {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"incident_merge":           {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"agent_event":              {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"agent_event_floor":        {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"incident_search_dirty":    {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"reliability_report":       {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"reliability_report_pref":  {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"heartbeat":                {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"audit_log":                {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"status_page":              {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"status_page_component":    {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"status_post":              {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"custom_domain":            {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"agent":                    {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"agent_enrolment":          {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"check_def":                {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"langfuse_hook":            {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"langfuse_monitor":         {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"inbound_mapping":          {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"maintenance_window":       {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"alert_rule":               {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"slo":                      {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"hosted_enable":            {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"hosted_domain":            {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"change_event":             {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"incident_review":          {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"swap_request":             {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"ical_token":               {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"shift_reminder_pref":      {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"status_subscriber":        {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"status_subscribe_attempt": {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"agent_assignment":         {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"agent_kind":               {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"check_agent_state":        {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"check_result":             {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"check_rollup_1m":          {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"check_rollup_1h":          {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"check_gap":                {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"github_route":             {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"workflow_schedule":        {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"workflow_execution":       {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"timer":                    {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"notification_rule":        {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"service_dependency":       {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"slack_link":               {`user_id = $1`, func(f fixture) string { return f.userB }},
	"slack_link_code":          {`team_id = $1`, func(f fixture) string { return "T1" }},
	"telegram_link":            {`user_id = $1`, func(f fixture) string { return f.userB }},
	"telegram_link_code":       {`tg_user = $1::bigint`, func(f fixture) string { return "1" }},
	"telegram_link_invite":     {`user_id = $1`, func(f fixture) string { return f.userB }},
	"monitor_import_run":       {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"monitor_import_item":      {`org_id = $1`, func(f fixture) string { return f.orgB }},
	"slack_request":            {`seen_at IS NOT NULL AND $1::text <> ''`, func(f fixture) string { return "x" }},
	// Global identity: userB belongs only to org B, so org A must not see them.
	"app_user": {`id = $1`, func(f fixture) string { return f.userB }},
	// Follows the human; never readable in tenant context at all.
	"contact_method": {`user_id = $1`, func(f fixture) string { return f.userB }},
}

// Tables that intentionally have no tenant policy.
var exempt = map[string]string{
	"schema_migration":  "migration bookkeeping, owner-only",
	"instance_setting":  "installation-wide settings, not tenant data; the app role has no grant and reaches it only through definer functions",
	"request_budget":    "global traffic counters keyed by digest, only accessible via spend_budget",
	"notify_capability": "installation-wide adapter names and worker timestamps, no tenant data",
	"ping_pressure":     "global write-latency signal, no tenant data, app role only calls functions",
	"signup_attempt":    "installation-wide sign-up rate limit counters keyed by a hash, not tenant data; the app role has no grant and reaches it only through signup_allow",
}

type accessPath struct {
	name string
	run  func(ctx context.Context, s *Store, org string, fn func(q queryer) error) error
}

type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) rowScanner
}
type rowScanner interface{ Scan(dest ...any) error }

type tenantQueryer struct{ tx TenantTx }

func (q tenantQueryer) QueryRow(ctx context.Context, sql string, args ...any) rowScanner {
	return q.tx.QueryRow(ctx, sql, args...)
}

var accessPaths = []accessPath{
	{"api (tenant tx)", func(ctx context.Context, s *Store, org string, fn func(queryer) error) error {
		return s.InTenant(ctx, org, "", func(tx TenantTx) error { return fn(tenantQueryer{tx}) })
	}},
	// TODO: timer claim path, notify worker, agent ingest, investigator, status page.
}

func TestEveryTableHasRLSAndIsRegistered(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	type tbl struct {
		name     string
		rls      bool
		policies int
		hasOrgID bool
	}
	var tables []tbl
	err := s.InUser(ctx, "00000000-0000-0000-0000-000000000001", func(tx UserTx) error {
		rows, err := tx.Query(ctx, `
			SELECT c.relname, c.relrowsecurity,
			       (SELECT count(*) FROM pg_policy p WHERE p.polrelid = c.oid),
			       EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'org_id' AND NOT a.attisdropped)
			  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			 WHERE n.nspname = 'public' AND c.relkind IN ('r','p') AND NOT c.relispartition
			 ORDER BY 1`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x tbl
			if err := rows.Scan(&x.name, &x.rls, &x.policies, &x.hasOrgID); err != nil {
				return err
			}
			tables = append(tables, x)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, x := range tables {
		names = append(names, x.name)
		if _, ok := exempt[x.name]; ok {
			continue
		}
		if _, ok := registry[x.name]; !ok {
			t.Errorf("table %q is not in the isolation harness registry (add a probe, or exempt it with a reason)", x.name)
		}
		if !x.rls || x.policies == 0 {
			t.Errorf("table %q lacks row-level security (rls=%v policies=%d)", x.name, x.rls, x.policies)
		}
	}
	// Registry must not reference tables that no longer exist.
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	var stale []string
	for n := range registry {
		if !have[n] {
			stale = append(stale, n)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Errorf("registry lists unknown tables: %v", stale)
	}
}

func TestMutualInvisibilityForEveryTableAndPath(t *testing.T) {
	s := setup(t)
	f := newFixture(t, s)
	ctx := context.Background()

	if err := s.InTenant(ctx, f.orgB, "", func(tx TenantTx) error {
		if _, err := tx.Exec(ctx, `WITH policy AS (
 INSERT INTO escalation_policy(org_id,name) VALUES($1,'alerts') RETURNING id),
 svc AS (INSERT INTO service(org_id,name,slug,escalation_policy_id)
 SELECT $1,'AI','ai',id FROM policy RETURNING id),
 hook AS (INSERT INTO langfuse_hook(org_id,service_id,project_id,secret_enc,secret_hash)
 SELECT $1,id,'project','sealed',gen_random_uuid()::text::bytea FROM svc RETURNING service_id,project_id)
 INSERT INTO langfuse_monitor(org_id,service_id,project_id,monitor_id,observed_at,recovered)
 SELECT $1,service_id,project_id,'latency',now(),false FROM hook`, f.orgB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `WITH pin AS (
 INSERT INTO broadcast_subscription(org_id,issuer,network,service_id,key_id,scheme,cosmos_prefix,public_key,revoked_at)
 VALUES($1,'https://example.org','eip155:1',gen_random_uuid(),gen_random_uuid(),'eip712','',repeat('x',33)::bytea,now())
 RETURNING org_id,issuer,key_id,service_id)
 INSERT INTO broadcast_receipt(org_id,issuer,key_id,event_id,incident_id,sequence,service_id,payload)
 SELECT org_id,issuer,key_id,gen_random_uuid(),gen_random_uuid(),1,service_id,'{}' FROM pin`, f.orgB); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `WITH k AS (INSERT INTO broadcast_key(id,org_id,issuer,scheme,cosmos_prefix,public_key,sealed_key)
 VALUES(gen_random_uuid(),$1,'https://example.org','eip712','',repeat('x',33)::bytea,'sealed') RETURNING id)
 INSERT INTO incident_broadcast(org_id,position,event_id,incident_id,sequence,payload,key_id,signature)
 SELECT $1,1,gen_random_uuid(),gen_random_uuid(),1,'{}',id,'sig' FROM k`, f.orgB); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `WITH ch AS (INSERT INTO escalation_channel(org_id,name,destination) VALUES($1,'ops','sealed')) INSERT INTO lifecycle_hook(id,org_id,destination) VALUES(gen_random_uuid(),$1,'sealed')`, f.orgB)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Give org B some data in the tables where rows are user-owned.
	err := s.InUser(ctx, f.userB, func(tx UserTx) error {
		var cm string
		if err := tx.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address)
			VALUES ($1,'sms','+15550001111') RETURNING id::text`, f.userB).Scan(&cm); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO notification_rule (user_id, org_id, delay_seconds, contact_method_id)
			VALUES ($1, $2, 0, $3)`, f.userB, f.orgB, cm)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	for table, p := range registry {
		for _, path := range accessPaths {
			table, p, path := table, p, path
			t.Run(table+"/"+path.name, func(t *testing.T) {
				err := path.run(ctx, s, f.orgA, func(q queryer) error {
					var n int
					if err := q.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE `+p.predicate, p.arg(f)).Scan(&n); err != nil {
						return err
					}
					if n != 0 {
						t.Errorf("org A can see %d of org B's rows in %s via %s", n, table, path.name)
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
