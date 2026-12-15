package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/importer"
)

func (e *env) slugOf(serviceID string) (slug string) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		if err := c.QueryRow(context.Background(), `SELECT slug FROM service WHERE id=$1`, serviceID).Scan(&slug); err != nil {
			e.t.Fatal(err)
		}
	})
	return
}

func (e *env) sql(q string, args ...any) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), q, args...); err != nil {
			e.t.Fatal(err)
		}
	})
}

func importSource(complete bool, mons ...importer.Monitor) *importer.Source {
	return &importer.Source{Provider: importer.ProviderUptimeKuma, Instance: "kuma.example.org", Complete: complete, Monitors: mons}
}

func mon(id, name string) importer.Monitor {
	zero := 10
	return importer.Monitor{Provider: importer.ProviderUptimeKuma, Instance: "kuma.example.org", ObjectID: id, Name: name, Kind: "http",
		Target: "https://" + strings.ToLower(strings.ReplaceAll(name, " ", "-")) + ".example.com/", Interval: time.Minute, Timeout: 20 * time.Second,
		Statuses: []importer.StatusRange{{From: 200, To: 399}}, Redirects: &zero, SourceStatus: "up"}
}

type importFixture struct {
	e       *env
	mapping ImportMapping
}

func newImportFixture(t *testing.T) *importFixture {
	e := newEnv(t)
	svc, _ := e.newService("Imported")
	e.enrolAgent(map[string]string{"region": "eu"})
	e.enrolAgent(map[string]string{"region": "eu"})
	return &importFixture{e: e, mapping: ImportMapping{Service: e.slugOf(svc), Selector: map[string]string{"region": "eu"}}}
}

func (f *importFixture) plan(src *importer.Source, opt importer.Options) *MonitorPlan {
	f.e.t.Helper()
	p, err := PlanMonitorImport(context.Background(), f.e.store, f.e.org, src, f.mapping, opt)
	if err != nil {
		f.e.t.Fatal(err)
	}
	return p
}

func (f *importFixture) apply(src *importer.Source, opt importer.Options, sel ImportSelection) (*ImportRun, error) {
	f.e.t.Helper()
	p := f.plan(src, opt)
	return f.e.s.ApplyMonitorImport(context.Background(), f.e.org, src, f.mapping, opt, sel, p.Digest, "test")
}

func (f *importFixture) mustApply(src *importer.Source, opt importer.Options, sel ImportSelection) *ImportRun {
	f.e.t.Helper()
	run, err := f.apply(src, opt, sel)
	if err != nil {
		f.e.t.Fatal(err)
	}
	return run
}

func (f *importFixture) checks() int {
	return f.e.count(`SELECT count(*) FROM check_def WHERE org_id=$1`, f.e.org)
}

func TestMonitorPlanWritesNothingAndSaysWhatWouldHappen(t *testing.T) {
	f := newImportFixture(t)
	bad := mon("3", "Credentialed")
	bad.Target = "https://u:hunter2@c.example.com/"
	src := importSource(true, mon("1", "Shop"), mon("2", "Blog"), bad)
	before := f.checks()
	p := f.plan(src, importer.Options{})
	if p.Counts[PlanCreate] != 2 || p.Counts[PlanManual] != 1 || p.MatchedAgents != 2 || p.Policy == "" || len(p.Blockers) != 0 || p.Digest == "" {
		t.Fatalf("%+v", p)
	}
	if f.checks() != before || f.e.count(`SELECT count(*) FROM monitor_import_run WHERE org_id=$1`, f.e.org) != 0 || f.e.count(`SELECT count(*) FROM monitor_import_item WHERE org_id=$1`, f.e.org) != 0 {
		t.Fatal("a plan wrote something")
	}
	raw, _ := json.Marshal(p)
	if strings.Contains(string(raw), "hunter2") {
		t.Fatal("the plan carries the credential")
	}
	// Same inputs, same digest; any change moves it.
	if f.plan(src, importer.Options{}).Digest != p.Digest {
		t.Fatal("digest is not stable")
	}
}

func TestApplyCreatesDisabledChecksOnceAndKeepsAManifest(t *testing.T) {
	f := newImportFixture(t)
	src := importSource(true, mon("1", "Shop"), mon("2", "Blog"))
	run := f.mustApply(src, importer.Options{}, ImportSelection{All: true})
	if len(run.Created) != 2 || f.checks() != 2 {
		t.Fatalf("%+v", run)
	}
	if n := f.e.count(`SELECT count(*) FROM check_def WHERE org_id=$1 AND enabled`, f.e.org); n != 0 {
		t.Fatalf("%d imported checks are enabled", n)
	}
	if n := f.e.count(`SELECT count(*) FROM agent_assignment WHERE org_id=$1`, f.e.org); n != 0 {
		t.Fatalf("a disabled check was assigned to %d agents", n)
	}
	if f.e.count(`SELECT count(*) FROM monitor_import_item WHERE run_id=$1 AND provider='uptime-kuma' AND source_instance='kuma.example.org'`, run.ID) != 2 {
		t.Fatal("no manifest")
	}
	// Repeating the plan: nothing to create, no duplicates, and apply says so.
	p := f.plan(src, importer.Options{})
	if p.Counts[PlanUnchanged] != 2 || p.Counts[PlanCreate] != 0 {
		t.Fatalf("%+v", p.Counts)
	}
	if _, err := f.apply(src, importer.Options{}, ImportSelection{All: true}); err == nil {
		t.Fatal("applying an already applied plan succeeded")
	}
	if f.checks() != 2 {
		t.Fatalf("%d checks", f.checks())
	}
}

func TestTwoOrganizationsWithTheSameSourceIDsDoNotCollide(t *testing.T) {
	a, b := newImportFixture(t), newImportFixture(t)
	src := importSource(true, mon("1", "Shop"))
	a.mustApply(src, importer.Options{}, ImportSelection{All: true})
	b.mustApply(src, importer.Options{}, ImportSelection{All: true})
	if a.checks() != 1 || b.checks() != 1 {
		t.Fatal("each organization should have its own check")
	}
	// And one organization, two source instances, the same object id.
	other := importSource(true, mon("1", "Shop two"))
	other.Instance = "second.example.org"
	other.Monitors[0].Instance = "second.example.org"
	a.mustApply(other, importer.Options{}, ImportSelection{All: true})
	if a.checks() != 2 {
		t.Fatal("a second instance's monitor 1 was treated as the first's")
	}
}

func TestStaleAndIncompletePlansAreRefused(t *testing.T) {
	f := newImportFixture(t)
	src := importSource(true, mon("1", "Shop"))
	p := f.plan(src, importer.Options{})
	// The source changed after the dry run.
	changed := importSource(true, mon("1", "Shop"))
	changed.Monitors[0].Interval = 2 * time.Minute
	if _, err := f.e.s.ApplyMonitorImport(context.Background(), f.e.org, changed, f.mapping, importer.Options{}, ImportSelection{All: true}, p.Digest, "t"); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("%v", err)
	}
	// So did the organization: a check with the same name appears.
	f.e.sql(`INSERT INTO check_def (org_id, service_id, name, kind, target, interval_seconds, timeout_seconds) SELECT $1, id, 'Shop', 'tcp', 'x.example.com:1', 60, 10 FROM service WHERE org_id=$1 LIMIT 1`, f.e.org)
	if _, err := f.e.s.ApplyMonitorImport(context.Background(), f.e.org, src, f.mapping, importer.Options{}, ImportSelection{All: true}, p.Digest, "t"); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("%v", err)
	}
	// No digest at all.
	if _, err := f.e.s.ApplyMonitorImport(context.Background(), f.e.org, src, f.mapping, importer.Options{}, ImportSelection{All: true}, "", "t"); err == nil {
		t.Fatal("applied without a plan digest")
	}
	// An incomplete read blocks apply entirely.
	g := newImportFixture(t)
	incomplete := importSource(false, mon("1", "Shop"))
	if p := g.plan(incomplete, importer.Options{}); len(p.Blockers) == 0 || !strings.Contains(p.Blockers[0], "incomplete") {
		t.Fatalf("%+v", p.Blockers)
	}
	if _, err := g.apply(incomplete, importer.Options{}, ImportSelection{All: true}); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("%v", err)
	}
	if g.checks() != 0 {
		t.Fatal("an incomplete read created checks")
	}
}

func TestPartialImportsNeedExplicitSelection(t *testing.T) {
	f := newImportFixture(t)
	manual := mon("9", "Manual")
	manual.HasHeaders = true
	src := importSource(true, mon("1", "Shop"), mon("2", "Blog"), manual)
	if _, err := f.apply(src, importer.Options{}, ImportSelection{}); err == nil || !strings.Contains(err.Error(), "select what to import") {
		t.Fatalf("%v", err)
	}
	if _, err := f.apply(src, importer.Options{}, ImportSelection{All: true}); err == nil || !strings.Contains(err.Error(), "partial") {
		t.Fatalf("%v", err)
	}
	if _, err := f.apply(src, importer.Options{}, ImportSelection{IDs: []string{"9"}}); err == nil || !strings.Contains(err.Error(), "cannot be created") {
		t.Fatalf("%v", err)
	}
	if _, err := f.apply(src, importer.Options{}, ImportSelection{IDs: []string{"404"}}); err == nil || !strings.Contains(err.Error(), "not in the source") {
		t.Fatalf("%v", err)
	}
	if f.checks() != 0 {
		t.Fatal("a refused selection created checks")
	}
	run := f.mustApply(src, importer.Options{}, ImportSelection{IDs: []string{"2"}})
	if len(run.Created) != 1 || run.Created[0] != "2" || f.checks() != 1 || len(run.Left) != 2 {
		t.Fatalf("%+v", run)
	}
	run = f.mustApply(src, importer.Options{}, ImportSelection{All: true, Partial: true})
	if len(run.Created) != 1 || run.Created[0] != "1" || f.checks() != 2 {
		t.Fatalf("%+v", run)
	}
}

func TestTheAgentSelectorMustBeExplicit(t *testing.T) {
	f := newImportFixture(t)
	src := importSource(true, mon("1", "Shop"))
	f.mapping.Selector = nil
	p := f.plan(src, importer.Options{})
	if len(p.Blockers) == 0 || !strings.Contains(strings.Join(p.Blockers, " "), "no agent selector") {
		t.Fatalf("%+v", p.Blockers)
	}
	f.mapping.AllAgents = true
	p = f.plan(src, importer.Options{})
	if len(p.Blockers) != 0 || p.MatchedAgents < 2 || !strings.Contains(strings.Join(p.Warnings, " "), "matches every agent") {
		t.Fatalf("%+v", p)
	}
	f.mapping.Selector = map[string]string{"region": "eu"}
	if p := f.plan(src, importer.Options{}); len(p.Blockers) == 0 {
		t.Fatal("a selector together with all-agents was accepted")
	}
	f.mapping.AllAgents = false
	f.mapping.Selector = map[string]string{"hosted": "fra"}
	if p := f.plan(src, importer.Options{}); !strings.Contains(strings.Join(p.Blockers, " "), "hosted") {
		t.Fatalf("%+v", p.Blockers)
	}
	f.mapping.Selector = map[string]string{"region": "nowhere"}
	if p := f.plan(src, importer.Options{}); p.MatchedAgents != 0 || len(p.Warnings) == 0 {
		t.Fatalf("%+v", p)
	}
	f.mapping.Selector = map[string]string{"region": "eu"}
	f.mapping.Service = "no-such-service"
	if p := f.plan(src, importer.Options{}); !strings.Contains(strings.Join(p.Blockers, " "), "no service") {
		t.Fatalf("%+v", p.Blockers)
	}
}

func TestDuplicateNamesAndExistingChecksAreConflictsNotRenames(t *testing.T) {
	f := newImportFixture(t)
	src := importSource(true, mon("1", "Shop"), mon("2", "Shop"), mon("3", "Blog"))
	src.Monitors[1].Team = "Other group"
	p := f.plan(src, importer.Options{})
	if p.Counts[PlanConflict] != 2 || p.Counts[PlanCreate] != 1 {
		t.Fatalf("%+v", p.Counts)
	}
	f.mustApply(src, importer.Options{}, ImportSelection{All: true, Partial: true})
	if f.checks() != 1 {
		t.Fatal("a duplicate name was created")
	}
	// A hand-made check with the same name is protected too.
	f.e.sql(`INSERT INTO check_def (org_id, service_id, name, kind, target, interval_seconds, timeout_seconds) SELECT $1, id, 'Hand made', 'tcp', 'x.example.com:1', 60, 10 FROM service WHERE org_id=$1 LIMIT 1`, f.e.org)
	p = f.plan(importSource(true, mon("7", "Hand made")), importer.Options{})
	if p.Counts[PlanConflict] != 1 || !strings.Contains(p.Items[0].Conflict, "already exists") {
		t.Fatalf("%+v", p.Items)
	}
}

func TestChangedSourceSettingsAreAConflictNeverAnUpdate(t *testing.T) {
	f := newImportFixture(t)
	f.mustApply(importSource(true, mon("1", "Shop")), importer.Options{}, ImportSelection{All: true})
	changed := importSource(true, mon("1", "Shop"))
	changed.Monitors[0].Interval = 5 * time.Minute
	p := f.plan(changed, importer.Options{})
	if p.Counts[PlanConflict] != 1 || !strings.Contains(p.Items[0].Conflict, "changed since") || len(p.Items[0].Diff) == 0 {
		t.Fatalf("%+v", p.Items[0])
	}
	if _, err := f.apply(changed, importer.Options{}, ImportSelection{IDs: []string{"1"}}); err == nil {
		t.Fatal("a conflict was applied")
	}
	if n := f.e.count(`SELECT count(*) FROM check_def WHERE org_id=$1 AND interval_seconds=60`, f.e.org); n != 1 {
		t.Fatal("the existing check was changed")
	}
	// A source monitor that disappears from a later export is never deleted here.
	f.plan(importSource(true), importer.Options{})
	if f.checks() != 1 {
		t.Fatal("a check vanished")
	}
}

func TestCapacityLimitBlocksTheWholeImport(t *testing.T) {
	f := newImportFixture(t)
	f.e.sql(`INSERT INTO org_quota (org_id, key, limit_value) VALUES ($1,'checks',2)`, f.e.org)
	src := importSource(true, mon("1", "A one"), mon("2", "B two"), mon("3", "C three"))
	p := f.plan(src, importer.Options{})
	if p.Capacity.Limit == nil || *p.Capacity.Limit != 2 || p.Capacity.New != 3 || !strings.Contains(strings.Join(p.Blockers, " "), "exceed") {
		t.Fatalf("%+v", p)
	}
	if _, err := f.apply(src, importer.Options{}, ImportSelection{All: true}); err == nil {
		t.Fatal("applied over the limit")
	}
	if f.checks() != 0 {
		t.Fatal("part of an over-limit import was kept")
	}
}

func TestEnablingIsExplicitPerMonitorAndNeverForAPausedOne(t *testing.T) {
	f := newImportFixture(t)
	paused := mon("2", "Paused one")
	paused.Paused = true
	run := f.mustApply(importSource(true, mon("1", "Shop"), paused), importer.Options{}, ImportSelection{All: true})
	ctx := context.Background()
	if _, err := f.e.s.EnableImported(ctx, f.e.org, run.ID, nil); err == nil {
		t.Fatal("enable with no selection succeeded")
	}
	if _, err := f.e.s.EnableImported(ctx, f.e.org, run.ID, []string{"1", "2"}); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Fatalf("%v", err)
	}
	if n := f.e.count(`SELECT count(*) FROM check_def WHERE org_id=$1 AND enabled`, f.e.org); n != 0 {
		t.Fatalf("%d enabled after a refused request", n)
	}
	if _, err := f.e.s.EnableImported(ctx, f.e.org, run.ID, []string{"404"}); err == nil {
		t.Fatal("unknown monitor")
	}
	got, err := f.e.s.EnableImported(ctx, f.e.org, run.ID, []string{"1"})
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	if n := f.e.count(`SELECT count(*) FROM check_def WHERE org_id=$1 AND enabled AND name='Shop'`, f.e.org); n != 1 {
		t.Fatal("not enabled")
	}
	if n := f.e.count(`SELECT count(*) FROM agent_assignment WHERE org_id=$1`, f.e.org); n == 0 {
		t.Fatal("an enabled check was not assigned to agents")
	}
	rows, err := f.e.s.VerifyImport(ctx, f.e.org, run.ID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("%v %v", rows, err)
	}
	for _, r := range rows {
		if (r.Object == "1" && r.Verdict != "no result yet") || (r.Object == "2" && r.Verdict != "not enabled yet") {
			t.Errorf("%+v", r)
		}
	}
}

func TestRollbackDisablesUnchangedChecksAndFlagsEditedOnes(t *testing.T) {
	f := newImportFixture(t)
	run := f.mustApply(importSource(true, mon("1", "Shop"), mon("2", "Blog"), mon("3", "Docs")), importer.Options{}, ImportSelection{All: true})
	ctx := context.Background()
	if _, err := f.e.s.EnableImported(ctx, f.e.org, run.ID, []string{"1", "2", "3"}); err != nil {
		t.Fatal(err)
	}
	// Someone edits Blog after the import.
	f.e.sql(`UPDATE check_def SET target='https://blog-moved.example.com/' WHERE org_id=$1 AND name='Blog'`, f.e.org)
	rep, err := f.e.s.RollbackImport(ctx, f.e.org, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(rep.Disabled) != "[1 3]" || fmt.Sprint(rep.Review) != "[2]" {
		t.Fatalf("%+v", rep)
	}
	if f.e.count(`SELECT count(*) FROM check_def WHERE org_id=$1 AND enabled AND name='Blog'`, f.e.org) != 1 || f.e.count(`SELECT count(*) FROM check_def WHERE org_id=$1 AND enabled`, f.e.org) != 1 {
		t.Fatal("rollback changed the wrong checks")
	}
	if f.checks() != 3 {
		t.Fatal("rollback deleted a check")
	}
	if f.e.count(`SELECT count(*) FROM monitor_import_item WHERE run_id=$1 AND rollback_note LIKE 'edited%'`, run.ID) != 1 {
		t.Fatal("the edited check was not flagged")
	}
	// Running it again changes nothing more, and a rolled-back run cannot be enabled.
	rep, err = f.e.s.RollbackImport(ctx, f.e.org, run.ID)
	if err != nil || len(rep.Disabled) != 0 || fmt.Sprint(rep.Already) != "[1 3]" {
		t.Fatalf("%+v %v", rep, err)
	}
	if _, err := f.e.s.EnableImported(ctx, f.e.org, run.ID, []string{"1"}); err == nil {
		t.Fatal("enabled after rollback")
	}
	// Enabling and disabling on their own are not edits: a check that was only enabled is rolled back.
	run2 := f.mustApply(importSource(true, mon("5", "Only enabled")), importer.Options{}, ImportSelection{All: true})
	if _, err := f.e.s.EnableImported(ctx, f.e.org, run2.ID, []string{"5"}); err != nil {
		t.Fatal(err)
	}
	if rep, err := f.e.s.RollbackImport(ctx, f.e.org, run2.ID); err != nil || fmt.Sprint(rep.Disabled) != "[5]" {
		t.Fatalf("%+v %v", rep, err)
	}
}

func TestNoSourceSecretIsEverStored(t *testing.T) {
	f := newImportFixture(t)
	bad := mon("3", "Credentialed")
	bad.Target = "https://u:hunter2@c.example.com/?api_key=s3cr3t"
	bad.HasAuth = true
	src := importSource(true, mon("1", "Shop"), bad)
	f.mustApply(src, importer.Options{}, ImportSelection{All: true, Partial: true})
	var dump string
	f.e.ownerExec(func(c *pgx.Conn) {
		if err := c.QueryRow(context.Background(), `SELECT coalesce((SELECT string_agg(t::text, ' ') FROM check_def t WHERE org_id=$1),'') || coalesce((SELECT string_agg(t::text, ' ') FROM monitor_import_item t WHERE org_id=$1),'') || coalesce((SELECT string_agg(t::text, ' ') FROM monitor_import_run t WHERE org_id=$1),'')`, f.e.org).Scan(&dump); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Contains(dump, "hunter2") || strings.Contains(dump, "s3cr3t") || strings.Contains(dump, "Credentialed") {
		t.Fatalf("a credentialed monitor left a trace: %s", dump)
	}
}
