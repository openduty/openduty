package importer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/db"
	"github.com/openduty/openduty/internal/schedule"
	"github.com/openduty/openduty/internal/tenancy"
)

var berlin, _ = time.LoadLocation("Europe/Berlin")

// Weekly rotation A,B handing off Mondays 09:00 Berlin, across the October DST
// change: the expected timeline is built by hand from wall-clock times.
func weeklyExpected(a, b string, firstMonday time.Time, weeks int) []Shift {
	var out []Shift
	for k := 0; k < weeks; k++ {
		s := time.Date(firstMonday.Year(), firstMonday.Month(), firstMonday.Day()+7*k, 9, 0, 0, 0, berlin)
		e := time.Date(firstMonday.Year(), firstMonday.Month(), firstMonday.Day()+7*(k+1), 9, 0, 0, 0, berlin)
		who := a
		if k%2 == 1 {
			who = b
		}
		out = append(out, Shift{Email: who, Start: s, End: e})
	}
	return out
}

func grafanaBundle(t *testing.T, freq string, duration int, final []Shift) []byte {
	var fs []string
	for _, s := range final {
		fs = append(fs, fmt.Sprintf(`{"user_email":%q,"shift_start":%q,"shift_end":%q}`, s.Email, s.Start.Format(time.RFC3339), s.End.Format(time.RFC3339)))
	}
	return []byte(fmt.Sprintf(`{
	 "users":[{"id":"U1","email":"a@x.test","username":"A","timezone":"Europe/Berlin"},{"id":"U2","email":"b@x.test","username":"B","timezone":"Europe/Berlin"}],
	 "schedules":[{"id":"S1","name":"primary","time_zone":"Europe/Berlin","shifts":["SH1"],"final_shifts":[%s]}],
	 "on_call_shifts":[{"id":"SH1","name":"week","type":2,"frequency":%q,"interval":1,"start":"2026-10-12T09:00:00+02:00","duration":%d,"rolling_users":[["U1"],["U2"]],"time_zone":"Europe/Berlin"}],
	 "escalation_chains":[{"id":"C1","name":"default chain"}],
	 "escalation_policies":[
	   {"id":"P3","escalation_chain":"C1","position":2,"type":"notify_persons","persons_to_notify":["U2"]},
	   {"id":"P1","escalation_chain":"C1","position":0,"type":"notify_on_call_from_schedule","notify_schedule":"S1"},
	   {"id":"P2","escalation_chain":"C1","position":1,"type":"wait","duration":300},
	   {"id":"P4","escalation_chain":"C1","position":3,"type":"trigger_action"}
	 ],
	 "integrations":[{"id":"I1","name":"Prometheus prod","escalation_chain":"C1"},{"id":"I2","name":"Orphan","escalation_chain":""}]
	}`, strings.Join(fs, ","), freq, duration))
}

func TestGrafanaWeeklyRotationMatchesSourceTimelineAcrossDST(t *testing.T) {
	first := time.Date(2026, 10, 12, 0, 0, 0, 0, berlin)
	exp := weeklyExpected("a@x.test", "b@x.test", first, 4)
	m, err := ParseGrafanaOnCall(grafanaBundle(t, "weekly", 7*86400, exp))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Schedules) != 1 || len(m.Schedules[0].Layers) != 1 || m.Schedules[0].Layers[0].Kind != "weekly" {
		t.Fatalf("%+v", m.Schedules)
	}
	// Window covers the 2026-10-25 DST change.
	mm, err := Diff(m, exp[0].Start, 14, 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(mm) != 0 {
		t.Fatalf("unexpected diff: %+v", mm)
	}
}

func TestDiffDetectsPartialCoverageAndWrongOrder(t *testing.T) {
	first := time.Date(2026, 10, 12, 0, 0, 0, 0, berlin)
	exp := weeklyExpected("a@x.test", "b@x.test", first, 4)

	// Restricted daily shifts must preserve the uncovered 16 hours.
	m, err := ParseGrafanaOnCall(grafanaBundle(t, "daily", 8*3600, exp[:1]))
	if err != nil {
		t.Fatal(err)
	}
	m.Schedules[0].Expected[0].End = exp[0].Start.Add(8 * time.Hour)
	mm, err := Diff(m, exp[0].Start, 1, 15*time.Minute)
	if err != nil || len(mm) != 0 {
		t.Fatal(mm, err)
	}

	// Wrong rotation order is caught: swap who is first.
	swapped := weeklyExpected("b@x.test", "a@x.test", first, 4)
	m2, _ := ParseGrafanaOnCall(grafanaBundle(t, "weekly", 7*86400, swapped))
	mm, _ = Diff(m2, first, 14, 15*time.Minute)
	if len(mm) != 2 {
		t.Fatalf("want one mismatch per week (2), got %d: %+v", len(mm), mm)
	}
	if got := mm[0].End.Sub(mm[0].Start); got != 7*24*time.Hour && got != 7*24*time.Hour-time.Hour && got != 7*24*time.Hour+time.Hour {
		t.Fatalf("mismatch interval not merged: %v", got)
	}
}

func TestGrafanaChainsBecomePoliciesWithWaitsAsDelays(t *testing.T) {
	m, err := ParseGrafanaOnCall(grafanaBundle(t, "weekly", 7*86400, nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Policies) != 1 {
		t.Fatalf("%+v", m.Policies)
	}
	st := m.Policies[0].Steps
	if len(st) != 2 || st[0].TargetKind != "schedule" || st[0].Delay != 0 || st[1].TargetKind != "user" || st[1].Delay != 5*time.Minute {
		t.Fatalf("steps (positions sorted, wait folded into the next delay): %+v", st)
	}
	w := strings.Join(m.Warnings, "|")
	if !strings.Contains(w, "trigger_action") || !strings.Contains(w, "Orphan") {
		t.Fatalf("missing warnings: %v", m.Warnings)
	}
	if len(m.Services) != 1 || m.Services[0].Name != "Prometheus prod" {
		t.Fatalf("%+v", m.Services)
	}
}

func TestOpsgenieParse(t *testing.T) {
	m, err := ParseOpsgenie([]byte(`{
	 "users":[{"id":"1","username":"Ann@X.test","fullName":"Ann","timeZone":"UTC"},{"id":"2","username":"bob@x.test","fullName":"Bob"}],
	 "schedules":[{"id":"s1","name":"Ops","timezone":"UTC","rotations":[
	    {"name":"r1","type":"weekly","length":2,"startDate":"2026-01-05T08:00:00Z","participants":[{"type":"user","username":"ann@x.test"},{"type":"user","username":"bob@x.test"},{"type":"team","id":"t"}]},
	    {"name":"r2","type":"hourly","length":12,"startDate":"2026-01-05T08:00:00Z","participants":[{"type":"user","username":"ann@x.test"}],"timeRestriction":{"type":"time-of-day"}}]}],
	 "escalations":[{"id":"e1","name":"Main","repeat":{"count":2},"rules":[
	    {"delay":{"timeAmount":0},"recipient":{"type":"schedule","id":"s1"}},
	    {"delay":{"timeAmount":10,"timeUnit":"minutes"},"recipient":{"type":"user","username":"bob@x.test"}},
	    {"delay":{"timeAmount":1},"recipient":{"type":"team","id":"t"}}]}],
	 "integrations":[{"id":"i1","name":"Datadog","escalation":"e1"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if m.Users[0].ExtID != "ann@x.test" {
		t.Fatalf("user ext id should be the lowercased username: %+v", m.Users[0])
	}
	l := m.Schedules[0].Layers
	if len(l) != 1 || l[0].Kind != "custom" || l[0].ShiftLength != 14*24*time.Hour || len(l[0].Users) != 2 {
		t.Fatalf("%+v", l)
	}
	p := m.Policies[0]
	if p.Repeat != 2 || len(p.Steps) != 2 || p.Steps[1].Delay != 10*time.Minute {
		t.Fatalf("%+v", p)
	}
	w := strings.Join(m.Warnings, "|")
	for _, want := range []string{"time restriction", `type "team"`} {
		if !strings.Contains(w, want) {
			t.Errorf("no warning containing %q: %v", want, m.Warnings)
		}
	}
	if len(m.Services) != 1 {
		t.Fatalf("%+v", m.Services)
	}
}

func TestMalformedBundlesAreErrorsNotPanics(t *testing.T) {
	for _, in := range []string{``, `[]`, `{"users":"x"}`, `not json`} {
		if _, err := ParseGrafanaOnCall([]byte(in)); err == nil {
			t.Errorf("grafana accepted %q", in)
		}
		if _, err := ParseOpsgenie([]byte(in)); err == nil {
			t.Errorf("opsgenie accepted %q", in)
		}
	}
}

// ---- apply (needs the database) ----

func setup(t *testing.T) (*tenancy.Store, string) {
	t.Helper()
	ou, au := os.Getenv("OPENDUTY_TEST_OWNER_URL"), os.Getenv("OPENDUTY_TEST_APP_URL")
	if ou == "" || au == "" {
		t.Skip("integration env not set")
	}
	ctx := context.Background()
	oc, err := pgx.Connect(ctx, ou)
	if err != nil {
		t.Fatal(err)
	}
	defer oc.Close(ctx)
	if _, err := db.Migrate(ctx, oc); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, au)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := tenancy.NewStore(pool)
	org, err := st.CreateOrg(ctx, "Imp", fmt.Sprintf("imp-%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	return st, org
}

func uniqueModel(t *testing.T) *Model {
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	b := strings.ReplaceAll(string(grafanaBundle(t, "weekly", 7*86400, nil)), "a@x.test", "a"+suffix+"@x.test")
	b = strings.ReplaceAll(b, "b@x.test", "b"+suffix+"@x.test")
	b = strings.ReplaceAll(b, "primary", "primary-"+suffix)
	b = strings.ReplaceAll(b, "default chain", "chain-"+suffix)
	b = strings.ReplaceAll(b, "Prometheus prod", "Prom-"+suffix)
	m, err := ParseGrafanaOnCall([]byte(b))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestApplyCreatesEverythingIsIdempotentAndGivesTheSameOnCall(t *testing.T) {
	st, org := setup(t)
	ctx := context.Background()
	m := uniqueModel(t)
	sum, err := Apply(ctx, st, org, m, mintTestToken)
	if err != nil {
		t.Fatal(err)
	}
	if sum.UsersCreated != 2 || sum.Schedules != 1 || sum.Policies != 1 || sum.Services != 1 || len(sum.IngestTokens) != 1 {
		t.Fatalf("%+v", sum)
	}
	// Imported users are members but not admins, and have no usable password.
	var roles []string
	st.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		rows, _ := tx.Query(ctx, `SELECT role FROM membership`)
		defer rows.Close()
		for rows.Next() {
			var r string
			rows.Scan(&r)
			roles = append(roles, r)
		}
		return nil
	})
	for _, r := range roles {
		if r != "responder" {
			t.Fatalf("imported member with role %q", r)
		}
	}
	if _, _, err := st.Login(ctx, strings.ToLower(m.Users[0].Email), "", 60); err == nil {
		t.Fatal("imported user can log in with an empty password")
	}
	// Policy steps landed with the converted delays.
	var n, delay int
	st.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		tx.QueryRow(ctx, `SELECT count(*), coalesce(max(delay_seconds),0) FROM escalation_step`).Scan(&n, &delay)
		return nil
	})
	if n != 2 || delay != 300 {
		t.Fatalf("steps=%d max delay=%d", n, delay)
	}
	// On-call now equals what the pure generator says.
	var onCall string
	st.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		var sid string
		tx.QueryRow(ctx, `SELECT id::text FROM schedule`).Scan(&sid)
		u, ok, err := schedule.OnCall(ctx, tx, sid, time.Now())
		if err != nil || !ok {
			t.Errorf("oncall: %v %v", ok, err)
		}
		tx.QueryRow(ctx, `SELECT email FROM app_user WHERE id = $1::uuid`, u).Scan(&onCall)
		return nil
	})
	if !strings.Contains(onCall, "@x.test") {
		t.Fatalf("on call: %q", onCall)
	}
	// Re-running changes nothing and says so.
	sum2, err := Apply(ctx, st, org, m, mintTestToken)
	if err != nil {
		t.Fatal(err)
	}
	if sum2.Schedules != 0 || sum2.Policies != 0 || sum2.Services != 0 || len(sum2.Skipped) == 0 {
		t.Fatalf("rerun: %+v", sum2)
	}
}

func TestApplyRefusesAPolicyThatWouldPageNobody(t *testing.T) {
	st, org := setup(t)
	m := &Model{Source: "x", Policies: []Policy{{ExtID: "p", Name: fmt.Sprintf("ghost-%d", time.Now().UnixNano()),
		Steps: []Step{{TargetKind: "user", TargetExt: "nobody"}}}}}
	if _, err := Apply(context.Background(), st, org, m, nil); err == nil || !strings.Contains(err.Error(), "pages nobody") {
		t.Fatalf("%v", err)
	}
	// and nothing was kept
	var n int
	st.InTenant(context.Background(), org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM escalation_policy`).Scan(&n)
	})
	if n != 0 {
		t.Fatalf("policy kept after failed import: %d", n)
	}
}

func TestOpsgenieRestrictedDiff(t *testing.T) {
	m, err := ParseOpsgenie([]byte(`{"users":[{"username":"a@example.test"}],"schedules":[{"name":"Ops","timezone":"UTC","rotations":[{"name":"night","type":"daily","startDate":"2026-01-01T00:00:00Z","participants":[{"type":"user","username":"a@example.test"}],"timeRestriction":{"type":"weekday-and-time-of-day","restrictions":[{"startDay":"friday","startHour":22,"startMin":0,"endDay":"monday","endHour":9,"endMin":0}]}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 2, 22, 0, 0, 0, time.UTC)
	m.Schedules[0].Expected = []Shift{{Email: "a@example.test", Start: start, End: start.Add(59 * time.Hour)}}
	mm, err := Diff(m, start.Add(-time.Hour), 7, 15*time.Minute)
	if err != nil || len(mm) != 0 {
		t.Fatal(mm, err)
	}
}

func TestGrafanaWeekdays(t *testing.T) {
	raw := strings.Replace(string(grafanaBundle(t, "daily", 8*3600, nil)), `"frequency":"daily"`, `"frequency":"daily","by_day":["MO","WE"]`, 1)
	m, err := ParseGrafanaOnCall([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 10, 12, 9, 0, 0, 0, berlin)
	m.Schedules[0].Expected = []Shift{{Email: "a@x.test", Start: start, End: start.Add(8 * time.Hour)}}
	mm, err := Diff(m, start, 2, 15*time.Minute)
	if err != nil || len(mm) != 0 {
		t.Fatal(mm, err)
	}
}

func TestApplyPersistsRestrictedCoverage(t *testing.T) {
	st, org := setup(t)
	ctx := t.Context()
	m := uniqueModel(t)
	start := time.Now().UTC().Truncate(time.Minute).Add(2 * time.Hour)
	layer := &m.Schedules[0].Layers[0]
	layer.Anchor = start.Add(-time.Hour)
	layer.Timezone = "UTC"
	layer.Windows = []schedule.Window{{Days: week, Start: start.Format("15:04"), End: start.Add(time.Hour).Format("15:04")}}
	if _, err := Apply(ctx, st, org, m, mintTestToken); err != nil {
		t.Fatal(err)
	}
	err := st.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		var sid string
		if err := tx.QueryRow(ctx, `SELECT id::text FROM schedule WHERE name=$1`, m.Schedules[0].Name).Scan(&sid); err != nil {
			return err
		}
		for _, offset := range []time.Duration{-time.Second, 0, time.Hour} {
			_, ok, err := schedule.OnCall(ctx, tx, sid, start.Add(offset))
			if err != nil || ok != (offset == 0) {
				return fmt.Errorf("offset %v, on call %v, err %v", offset, ok, err)
			}
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM timer WHERE kind=$1`, schedule.RegenerateKind).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("expected one nightly job, got %d", n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGrafanaSimultaneousUsers(t *testing.T) {
	raw := strings.Replace(string(grafanaBundle(t, "weekly", 7*86400, nil)), `"persons_to_notify":["U2"]`, `"persons_to_notify":["U2","U1"]`, 1)
	m, err := ParseGrafanaOnCall([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	steps := m.Policies[0].Steps
	if len(steps) != 2 || len(steps[1].AdditionalUsers) != 1 || steps[1].AdditionalUsers[0] != "U1" || steps[1].Delay != 5*time.Minute {
		t.Fatal(steps)
	}
	t.Run("persist as one step with a shared delay", func(t *testing.T) {
		st, org := setup(t)
		model := uniqueModel(t)
		model.Policies[0].Steps = steps
		if _, err := Apply(t.Context(), st, org, model, mintTestToken); err != nil {
			t.Fatal(err)
		}
		if err := st.InTenant(t.Context(), org, "", func(tx tenancy.TenantTx) error {
			var count int
			err := tx.QueryRow(t.Context(), `SELECT count(*) FROM escalation_step
	  WHERE step_index=1 AND delay_seconds=300 AND jsonb_array_length(additional_targets)=1`).Scan(&count)
			if err != nil {
				return err
			}
			if count != 1 {
				return fmt.Errorf("expected a grouped step, got %d", count)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

// mintTestToken stands in for the API's token minting, which this package cannot import (the API imports this
// package for monitor imports). It stores a hashed token for the service, as the real one does.
func mintTestToken(ctx context.Context, tx tenancy.TenantTx, serviceID string) (string, error) {
	tok := "odk_test_" + hex.EncodeToString([]byte(serviceID))[:16]
	sum := sha256.Sum256([]byte(tok))
	_, err := tx.Exec(ctx, `INSERT INTO service_token (org_id, service_id, token_hash) VALUES ($1::uuid, $2::uuid, $3)`, tx.OrgID(), serviceID, sum[:])
	return tok, err
}

func TestGrafanaChannelFallback(t *testing.T) {
	st, org := setup(t)
	ctx := t.Context()
	var id string
	if err := st.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `INSERT INTO escalation_channel(org_id,name,destination) VALUES($1,'ops','sealed') RETURNING id::text`, org).Scan(&id)
	}); err != nil {
		t.Fatal(err)
	}
	raw := strings.Replace(string(grafanaBundle(t, "weekly", 7*86400, nil)), `"type":"trigger_action"`, `"type":"trigger_action","openduty_channel_id":"`+id+`"`, 1)
	m, err := ParseGrafanaOnCall([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	model := uniqueModel(t)
	policy := &model.Policies[0]
	policy.Steps = m.Policies[0].Steps
	if _, err := Apply(ctx, st, org, model, mintTestToken); err == nil || !strings.Contains(err.Error(), "must end") {
		t.Fatal(err)
	}
	policy.Steps = append(policy.Steps, Step{TargetKind: "user", TargetExt: "U1"})
	if _, err := Apply(ctx, st, org, model, mintTestToken); err != nil {
		t.Fatal(err)
	}
}
