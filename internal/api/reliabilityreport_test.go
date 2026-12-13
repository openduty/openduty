package api

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/notify"
	"github.com/openduty/openduty/internal/reliability"
	"github.com/openduty/openduty/internal/timerq"
)

const repBase = "https://od.test"

type repResp struct {
	Report reliability.Report `json:"report"`
	Text   string             `json:"text"`
	People []struct {
		ID, Name string
	} `json:"people"`
}

func (e *env) reliability(tok, query string, want int) (r repResp) {
	e.t.Helper()
	e.call("GET", "/api/v1/reports/reliability"+query, tok, nil, want, &r)
	return
}

func (e *env) reportWorker() *timerq.Worker {
	return &timerq.Worker{ID: "rep", Store: e.store, ClaimPool: e.claim,
		Handlers: map[string]timerq.Handler{reliability.TimerKind: reliability.Handler(reliability.Config{BaseURL: repBase})}}
}

type mailFake struct {
	mu   sync.Mutex
	got  []notify.Delivery
	fail []error // errors to return, one per call, before succeeding
}

func (f *mailFake) Kind() string { return "email" }
func (f *mailFake) Send(_ context.Context, d notify.Delivery) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.fail) > 0 {
		err := f.fail[0]
		f.fail = f.fail[1:]
		return "", err
	}
	f.got = append(f.got, d)
	return "r", nil
}

func (e *env) mailWorker(f *mailFake) *notify.Worker {
	return &notify.Worker{ID: "mail", Store: e.store, ClaimPool: e.claim, Notifiers: map[string]notify.Notifier{"email": f}, Cfg: notify.Config{BaseURL: repBase}}
}

func (e *env) reportNotifications() (n int) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT count(*) FROM notification WHERE org_id = $1::uuid AND purpose = 'reliability_report'`, e.org).Scan(&n)
	})
	return
}

func (e *env) reportSettings(tok string, body map[string]any, want int) (out map[string]any) {
	e.t.Helper()
	e.call("PUT", "/api/v1/reports/reliability/settings", tok, body, want, &out)
	return
}

func (e *env) subscribeReport(tok, addr string) string {
	e.t.Helper()
	cm := e.contact(tok, "email", addr)
	e.call("PUT", "/api/v1/me/reliability-report", tok, map[string]any{"contact_method_id": cm}, 200, nil)
	return cm
}

func TestThePreviewCountsEachThingOnceAndShowsItsDenominators(t *testing.T) {
	e := newEnv(t)
	apiSvc, _ := e.seedReportingData()
	r := e.reliability(e.token, "?from=2026-06-09T00:00:00Z&to=2026-06-14T00:00:00Z&tz=UTC", 200).Report
	tot := r.Totals
	// 7 incidents started in the window; the held and the parked one paged nobody.
	if tot.Incidents != 7 || tot.Paged != 5 || tot.Alerts != 4 || tot.HighUrgency != 3 || tot.StillOpen != 2 {
		t.Fatalf("%+v", tot)
	}
	if tot.AckedPaged != 2 || tot.ResolvedPaged != 3 || !near(tot.MTTAMedianSec, 120) || !near(tot.MTTRMedianSec, 600) {
		t.Fatalf("medians run over paged incidents only: %+v mtta=%v mttr=%v", tot, tot.MTTAMedianSec, tot.MTTRMedianSec)
	}
	// Only #3 resolved itself fast with nobody acting; #1 and #2 were acknowledged.
	if tot.SelfCleared != 1 {
		t.Fatalf("self-cleared %d", tot.SelfCleared)
	}
	// After hours in UTC: #2 (03:00) and #8 (00:00).
	if tot.AfterHours != 2 {
		t.Fatalf("after hours %d", tot.AfterHours)
	}
	if len(r.Services) != 2 || r.Services[0].ID != e.svc || r.Services[0].Paged != 4 || r.Services[1].ID != apiSvc || r.Services[1].Paged != 1 {
		t.Fatalf("%+v", r.Services)
	}
	if r.Services[0].ShareOfPage != 0.8 || r.Services[1].ShareOfPage != 0.2 {
		t.Fatalf("shares %v %v", r.Services[0].ShareOfPage, r.Services[1].ShareOfPage)
	}
	if r.Previous == nil || r.Previous.Incidents != 0 || r.Previous.Alerts != 0 {
		t.Fatalf("previous: %+v", r.Previous)
	}
	missing := strings.Join(r.Missing, "\n")
	for _, want := range []string{"2 of 7 incidents were held for maintenance or parked", "2 incidents are still open", "No service level objectives", "Corrective actions"} {
		if !strings.Contains(missing, want) {
			t.Errorf("missing %q in %q", want, missing)
		}
	}
	if len(r.Definitions) < 4 {
		t.Fatal("the report carries its definitions")
	}
}

func TestTheTimeZoneDecidesWhatIsAfterHours(t *testing.T) {
	e := newEnv(t)
	e.seedReportingData()
	w := "?from=2026-06-09T00:00:00Z&to=2026-06-14T00:00:00Z&tz="
	if n := e.reliability(e.token, w+"UTC", 200).Report.Totals.AfterHours; n != 2 {
		t.Fatalf("UTC %d", n)
	}
	// Tokyo is nine hours ahead: 03:00 and 00:00 UTC become noon and 09:00, working hours.
	if n := e.reliability(e.token, w+"Asia/Tokyo", 200).Report.Totals.AfterHours; n != 0 {
		t.Fatalf("Tokyo %d", n)
	}
	// Los Angeles is seven hours behind in June: 12:00 UTC on a Wednesday is 05:00, before work, and the two
	// Friday pages are at 03:00 and 04:00; the 03:00 UTC page is Wednesday evening at 20:00, in working hours.
	if n := e.reliability(e.token, w+"America/Los_Angeles", 200).Report.Totals.AfterHours; n != 3 {
		t.Fatalf("Los Angeles %d", n)
	}
	e.reliability(e.token, w+"Mars/Olympus", 400)
}

func TestAPeriodIsHalfOpenAndLimited(t *testing.T) {
	e := newEnv(t)
	e.seedReportingData() // #8 starts exactly 2026-06-09T00:00:00Z, #9 exactly 2026-06-14T00:00:00Z
	n := func(q string) int { return e.reliability(e.token, q, 200).Report.Totals.Incidents }
	if n("?from=2026-06-09T00:00:00Z&to=2026-06-14T00:00:00Z") != 7 {
		t.Fatal("the start is inside and the end is outside")
	}
	if n("?from=2026-06-14T00:00:00Z&to=2026-06-15T00:00:00Z") != 1 {
		t.Fatal("the next period starts with #9")
	}
	for _, q := range []string{"?from=2026-06-14T00:00:00Z&to=2026-06-09T00:00:00Z", "?from=x", "?to=y", "?from=2026-01-01T00:00:00Z&to=2026-06-01T00:00:00Z"} {
		e.reliability(e.token, q, 400)
	}
}

func TestAnEmptyPeriodSaysSoInsteadOfLookingHealthy(t *testing.T) {
	e := newEnv(t)
	r := e.reliability(e.token, "?from=2025-01-01T00:00:00Z&to=2025-01-08T00:00:00Z", 200)
	if r.Report.Totals.Incidents != 0 || len(r.Report.Services) != 0 || len(r.Report.Repeats) != 0 || r.Report.Totals.MTTRMedianSec != nil {
		t.Fatalf("%+v", r.Report)
	}
	if !strings.Contains(strings.Join(r.Report.Missing, "|"), "Nothing was received in this period") || !strings.Contains(r.Text, "Nothing was received.") {
		t.Fatalf("a quiet period must not read as a healthy one:\n%s", r.Text)
	}
}

func TestRepeatsNameTheSameTitleOnTheSameServiceWithLinksToTheIncidents(t *testing.T) {
	e := newEnv(t)
	_, ids := e.seedReportingData()
	r := e.reliability(e.token, "?from=2026-06-09T00:00:00Z&to=2026-06-14T00:00:00Z", 200).Report
	if len(r.Repeats) != 1 {
		t.Fatalf("%+v", r.Repeats)
	}
	x := r.Repeats[0]
	// Six incidents titled "inc" on the main service (the held and parked ones count: it is the same failure).
	if x.ServiceID != e.svc || x.Count != 6 || x.Title != "inc" || x.Before != 0 {
		t.Fatalf("%+v", x)
	}
	if len(x.IncidentIDs) != 5 || x.IncidentIDs[0] != ids[6] || x.IncidentIDs[4] != ids[1] {
		t.Fatalf("newest five first: %v", x.IncidentIDs)
	}
	if x.URLs[0] != repBase+"/app/incidents/detail/?id="+ids[6] && !strings.HasPrefix(x.URLs[0], "/app/incidents/detail/?id=") {
		t.Fatalf("link %q", x.URLs[0])
	}
	// A week later the same title is still repeating and the previous period count shows it.
	e.ownerExec(func(c *pgx.Conn) {
		for i := 0; i < 3; i++ {
			if _, err := c.Exec(context.Background(), `INSERT INTO incident (org_id, service_id, fingerprint, title, source, state, urgency, escalation_policy_id, triggered_at)
			    SELECT $1::uuid, $2::uuid, sha256(gen_random_uuid()::text::bytea), ' INC ', 'test', 'triggered', 'low', escalation_policy_id, '2026-06-16T10:00:00Z'::timestamptz + make_interval(mins => $3::int)
			      FROM service WHERE id = $2::uuid`, e.org, e.svc, i); err != nil {
				t.Fatal(err)
			}
		}
	})
	r = e.reliability(e.token, "?from=2026-06-15T00:00:00Z&to=2026-06-22T00:00:00Z", 200).Report
	if len(r.Repeats) != 1 || r.Repeats[0].Count != 3 || r.Repeats[0].Before != 7 {
		t.Fatalf("titles match without regard to case and spaces: %+v", r.Repeats)
	}
}

func TestErrorBudgetsAreReadAtTheEndOfThePeriodAndMissingDataIsSaid(t *testing.T) {
	e := newEnv(t)
	quiet := e.newExternal(uniq("quiet"), 300)
	busy := e.newExternal(uniq("busy"), 300)
	e.call("POST", "/api/v1/slos", e.token, map[string]any{"check_id": quiet.ID, "name": "Quiet", "target": 99, "window_days": 7}, 201, nil)
	e.call("POST", "/api/v1/slos", e.token, map[string]any{"check_id": busy.ID, "name": "Busy", "target": 99, "window_days": 7}, 201, nil)
	for i := 0; i < 4; i++ {
		e.post(busy, map[string]any{"status": "ok"}, 200)
	}
	e.post(busy, map[string]any{"status": "critical", "message": "x"}, 200)
	r := e.reliability(e.token, "", 200).Report
	if len(r.SLOs) != 2 {
		t.Fatalf("%+v", r.SLOs)
	}
	s := r.SLOs[0]
	if s.Name != "Busy" || s.Events != 5 || s.Failed != 1 || s.SLI == nil || *s.SLI != 80 || s.BudgetRemaining == nil || *s.BudgetRemaining >= 0 || s.Met == nil || *s.Met {
		t.Fatalf("the objective with the least budget comes first: %+v", s)
	}
	if q := r.SLOs[1]; q.Name != "Quiet" || q.Events != 0 || q.SLI != nil || q.BudgetRemaining != nil {
		t.Fatalf("no data is not a perfect score: %+v", q)
	}
	if !strings.Contains(strings.Join(r.Missing, "|"), `Objective "Quiet" has no check results`) {
		t.Fatalf("%v", r.Missing)
	}
	// A period that ended before the results existed sees none of them.
	old := e.reliability(e.token, "?from=2020-01-01T00:00:00Z&to=2020-01-08T00:00:00Z", 200).Report
	if old.SLOs[0].Events != 0 {
		t.Fatalf("the budget is read at the end of the period: %+v", old.SLOs[0])
	}
}

func TestPerPersonLoadIsForAdministratorsAndOnlyWhenAsked(t *testing.T) {
	e := newEnv(t)
	e.seedReportingData()
	_, _, viewer := e.newMember("viewer")
	_, _, responder := e.newMember("responder")
	q := "?from=2026-06-09T00:00:00Z&to=2026-06-14T00:00:00Z"
	var raw map[string]any
	e.call("GET", "/api/v1/reports/reliability"+q, viewer, nil, 200, &raw)
	if _, has := raw["people"]; has {
		t.Fatal("the default report carries no per-person detail")
	}
	e.call("GET", "/api/v1/reports/reliability"+q, e.token, nil, 200, &raw)
	if _, has := raw["people"]; has {
		t.Fatal("not even for an administrator unless asked")
	}
	e.reliability(viewer, q+"&include_people=true", 403)
	e.reliability(responder, q+"&include_people=true", 403)
	e.reliability(e.token, q+"&include_people=true", 200)
	// Nothing the report says about services names a person.
	txt := e.reliability(viewer, q, 200).Text
	if strings.Contains(txt, "people") || strings.Contains(strings.ToLower(txt), "on call for") {
		t.Fatalf("%s", txt)
	}
}

func TestTheReportOnlyShowsTheOrganizationItBelongsTo(t *testing.T) {
	a := newEnv(t)
	a.seedReportingData()
	b := newEnv(t)
	r := b.reliability(b.token, "?from=2026-06-09T00:00:00Z&to=2026-06-14T00:00:00Z", 200).Report
	if r.Totals.Incidents != 0 || r.Totals.Alerts != 0 || len(r.Services) != 0 {
		t.Fatalf("another organization's incidents leaked: %+v", r.Totals)
	}
}

func TestOnlyAdministratorsChangeTheScheduleAndItIsValidated(t *testing.T) {
	e := newEnv(t)
	_, _, responder := e.newMember("responder")
	e.reportSettings(responder, map[string]any{"enabled": true}, 403)
	for _, bad := range []map[string]any{{"weekday": 7}, {"weekday": -1}, {"hour": 24}, {"time_zone": "Nowhere/City"}, {"time_zone": ""}} {
		e.reportSettings(e.token, bad, 400)
	}
	var got struct {
		Schedule reliability.Settings `json:"schedule"`
	}
	e.call("GET", "/api/v1/reports/reliability/settings", responder, nil, 200, &got)
	if got.Schedule.Enabled || got.Schedule.Weekday != 1 || got.Schedule.Hour != 8 || got.Schedule.TimeZone != "UTC" {
		t.Fatalf("off by default: %+v", got.Schedule)
	}
	out := e.reportSettings(e.token, map[string]any{"enabled": true, "weekday": 5, "hour": 17, "time_zone": "Europe/Berlin"}, 200)
	if out["schedule"].(map[string]any)["last_period_end"] == nil {
		t.Fatal("switching on starts from now: the first report is the next one that comes due")
	}
	if n := e.count(`SELECT count(*) FROM timer WHERE kind = $1 AND org_id = $2::uuid`, reliability.TimerKind, e.org); n != 1 {
		t.Fatalf("timers %d", n)
	}
	e.reportSettings(e.token, map[string]any{"hour": 18}, 200)
	if n := e.count(`SELECT count(*) FROM timer WHERE kind = $1 AND org_id = $2::uuid`, reliability.TimerKind, e.org); n != 1 {
		t.Fatalf("changing the schedule must not add a second timer: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM audit_log WHERE action = 'reliability_report.settings' AND org_id = $1::uuid`, e.org); n != 2 {
		t.Fatalf("audit entries %d", n)
	}
}

func TestPreferencesAreEmailOnlyAndPersonal(t *testing.T) {
	e := newEnv(t)
	_, other := e.newResponder()
	sms := e.contact(e.token, "sms", "+15551234567")
	theirs := e.contact(other, "email", "them@example.test")
	put := func(m string, want int) {
		e.call("PUT", "/api/v1/me/reliability-report", e.token, map[string]any{"contact_method_id": m}, want, nil)
	}
	put(sms, 400)
	put(theirs, 400)
	put("", 400)
	put("not-a-uuid", 400)
	if e.count(`SELECT count(*) FROM reliability_report_pref WHERE org_id = $1::uuid`, e.org) != 0 {
		t.Fatal("nothing saved by a refused request")
	}
	e.call("POST", "/api/v1/reports/reliability/send-to-me", e.token, nil, 409, nil)
	e.subscribeReport(e.token, "me@example.test")
	e.call("DELETE", "/api/v1/me/reliability-report", e.token, nil, 200, nil)
	if e.count(`SELECT count(*) FROM reliability_report_pref WHERE org_id = $1::uuid`, e.org) != 0 {
		t.Fatal("unsubscribing removes the choice")
	}
}

// ageReport pretends the last report went out n weeks ago, so the next poll finds one due.
func (e *env) ageReport(weeks int) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE reliability_report SET last_period_end = last_period_end - make_interval(weeks => $2) WHERE org_id = $1::uuid`, e.org, weeks); err != nil {
			e.t.Fatal(err)
		}
	})
}

func TestTheWeeklyReportIsPreparedOnceForEachSubscriberAndDelivered(t *testing.T) {
	e := newEnv(t)
	e.seedReportingData()
	e.subscribeReport(e.token, "owner@example.test")
	_, _, other := e.newMember("responder") // a member who did not ask for it
	_ = other
	e.reportSettings(e.token, map[string]any{"enabled": true, "weekday": 1, "hour": 8, "time_zone": "UTC"}, 200)
	tw := e.reportWorker()

	// Not due yet: switching on started from now.
	e.fastForward(reliability.TimerKind)
	e.drain(tw)
	if n := e.reportNotifications(); n != 0 {
		t.Fatalf("nothing is due on the day it was switched on: %d", n)
	}
	// A week passes.
	e.ageReport(1)
	e.fastForward(reliability.TimerKind)
	e.drain(tw)
	if n := e.reportNotifications(); n != 1 {
		t.Fatalf("one report for the one subscriber: %d", n)
	}
	// Polling again, or restarting the worker, does not send it twice.
	e.fastForward(reliability.TimerKind)
	e.drain(tw)
	if n := e.reportNotifications(); n != 1 {
		t.Fatalf("duplicate: %d", n)
	}

	f := &mailFake{}
	if n, err := e.mailWorker(f).RunOnce(context.Background()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if len(f.got) != 1 {
		t.Fatalf("sent %d", len(f.got))
	}
	d := f.got[0]
	if d.Address != "owner@example.test" || !strings.HasPrefix(d.Message.Subject, "Reliability report: ") || d.Message.Urgency != "low" {
		t.Fatalf("%+v", d.Message)
	}
	if !strings.Contains(d.Message.Body, "WHERE THE PAGES CAME FROM") || !strings.Contains(d.Message.Body, repBase+"/app/reports/") {
		t.Fatalf("%s", d.Message.Body)
	}
	if d.Message.IncidentID != "" || d.Message.AckURL != "" {
		t.Fatal("a report is not a page: no incident, no acknowledge links")
	}
}

func TestAReportThatWasDueWhileTheServerWasDownIsSentOnceNotOncePerMissedWeek(t *testing.T) {
	e := newEnv(t)
	e.subscribeReport(e.token, "owner@example.test")
	e.reportSettings(e.token, map[string]any{"enabled": true}, 200)
	e.ageReport(3)
	e.fastForward(reliability.TimerKind)
	e.drain(e.reportWorker())
	if n := e.reportNotifications(); n != 1 {
		t.Fatalf("%d", n)
	}
}

func TestSwitchingTheReportOffStopsTheTimerAndSendsNothing(t *testing.T) {
	e := newEnv(t)
	e.subscribeReport(e.token, "owner@example.test")
	e.reportSettings(e.token, map[string]any{"enabled": true}, 200)
	e.reportSettings(e.token, map[string]any{"enabled": false}, 200)
	e.ageReport(2)
	e.fastForward(reliability.TimerKind)
	e.drain(e.reportWorker())
	if e.reportNotifications() != 0 || e.count(`SELECT count(*) FROM timer WHERE kind = $1 AND org_id = $2::uuid`, reliability.TimerKind, e.org) != 0 {
		t.Fatal("off means off, and the timer is gone until it is switched on again")
	}
	// Switching on again arms a new one.
	e.reportSettings(e.token, map[string]any{"enabled": true}, 200)
	if e.count(`SELECT count(*) FROM timer WHERE kind = $1 AND org_id = $2::uuid`, reliability.TimerKind, e.org) != 1 {
		t.Fatal("not re-armed")
	}
}

func TestOneOrganizationsScheduleNeverReachesAnothersMembers(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	a.subscribeReport(a.token, "a@example.test")
	b.subscribeReport(b.token, "b@example.test")
	a.reportSettings(a.token, map[string]any{"enabled": true}, 200) // b never switched it on
	a.ageReport(1)
	a.fastForward(reliability.TimerKind)
	a.drain(a.reportWorker())
	f := &mailFake{}
	if _, err := a.mailWorker(f).RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a.reportNotifications() != 1 || b.reportNotifications() != 0 {
		t.Fatalf("a=%d b=%d", a.reportNotifications(), b.reportNotifications())
	}
	for _, d := range f.got {
		if d.Address == "b@example.test" {
			t.Fatal("organization B's member received organization A's report")
		}
	}
}

func TestADeliveryThatFailsIsRetriedAndAPermanentFailureIsRecorded(t *testing.T) {
	e := newEnv(t)
	e.subscribeReport(e.token, "owner@example.test")
	e.call("POST", "/api/v1/reports/reliability/send-to-me", e.token, nil, 202, nil)
	f := &mailFake{fail: []error{errors.New("smtp: connection refused")}}
	w := e.mailWorker(f)
	if n, err := w.RunOnce(context.Background()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	state, lastErr := e.reportState()
	if state != "pending" || !strings.Contains(lastErr, "connection refused") || len(f.got) != 0 {
		t.Fatalf("a provider outage leaves it queued: %s %q", state, lastErr)
	}
	e.ownerExec(func(c *pgx.Conn) { // the backoff has passed
		_, _ = c.Exec(context.Background(), `UPDATE notification SET claimed_until = now() - interval '1s' WHERE purpose = 'reliability_report'`)
	})
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if state, _ := e.reportState(); state != "sent" || len(f.got) != 1 {
		t.Fatalf("delivered when the provider is back: %s", state)
	}

	// An address that is refused for good is not retried.
	e.ownerExec(func(c *pgx.Conn) {
		_, _ = c.Exec(context.Background(), `DELETE FROM notification WHERE purpose = 'reliability_report'`)
	})
	e.call("POST", "/api/v1/reports/reliability/send-to-me", e.token, nil, 202, nil)
	f2 := &mailFake{fail: []error{notify.Permanent{Err: errors.New("mailbox does not exist")}}}
	if _, err := e.mailWorker(f2).RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if state, lastErr := e.reportState(); state != "failed" || !strings.Contains(lastErr, "mailbox does not exist") {
		t.Fatalf("%s %q", state, lastErr)
	}
}

func (e *env) reportState() (state, lastErr string) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		if err := c.QueryRow(context.Background(), `SELECT state, coalesce(last_error,'') FROM notification WHERE org_id = $1::uuid AND purpose = 'reliability_report' ORDER BY created_at DESC LIMIT 1`, e.org).Scan(&state, &lastErr); err != nil {
			e.t.Fatal(err)
		}
	})
	return
}

func TestARemovedMemberOrAChangedAddressReceivesNothing(t *testing.T) {
	e := newEnv(t)
	id, _, tok := e.newMember("responder")
	e.subscribeReport(tok, "gone@example.test")
	e.call("POST", "/api/v1/reports/reliability/send-to-me", tok, nil, 202, nil)
	// The person leaves the organization before the worker runs.
	e.ownerExec(func(c *pgx.Conn) {
		_, _ = c.Exec(context.Background(), `DELETE FROM membership WHERE user_id = $1::uuid AND org_id = $2::uuid`, id, e.org)
	})
	f := &mailFake{}
	if _, err := e.mailWorker(f).RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.got) != 0 {
		t.Fatal("a former member was sent the report")
	}
	if st, _ := e.reportState(); st != "cancelled" {
		t.Fatalf("%s", st)
	}
}

func TestSendToMeIsIdempotentWithinAMinuteAndUsesTheCallersAddressOnly(t *testing.T) {
	e := newEnv(t)
	e.subscribeReport(e.token, "owner@example.test")
	_, _, other := e.newMember("responder")
	e.subscribeReport(other, "other@example.test")
	var out struct{ Queued int }
	e.call("POST", "/api/v1/reports/reliability/send-to-me", e.token, nil, 202, &out)
	if out.Queued != 1 {
		t.Fatalf("%d", out.Queued)
	}
	if e.reportNotifications() != 1 {
		t.Fatal("it goes to the caller alone, not to every subscriber")
	}
	e.call("POST", "/api/v1/reports/reliability/send-to-me", e.token, nil, 202, &out)
	if out.Queued != 0 || e.reportNotifications() != 1 {
		t.Fatalf("pressing twice sends once: queued %d, total %d", out.Queued, e.reportNotifications())
	}
	_ = time.Now
}

// incidentAt seeds one incident on a service at an exact time, optionally resolved after the given seconds with
// nobody acting.
func (e *env) incidentAt(svc, at string, resolveAfter *int) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		var res any
		if resolveAfter != nil {
			res = *resolveAfter
		}
		state := "triggered"
		if resolveAfter != nil {
			state = "resolved"
		}
		if _, err := c.Exec(context.Background(), `INSERT INTO incident (org_id, service_id, fingerprint, title, source, state, urgency, escalation_policy_id, triggered_at, resolved_at)
		    SELECT $1::uuid, $2::uuid, sha256(gen_random_uuid()::text::bytea), 't', 'test', $5, 'low', escalation_policy_id, $3::timestamptz,
		           CASE WHEN $4::int IS NULL THEN NULL ELSE $3::timestamptz + make_interval(secs => $4::int) END FROM service WHERE id = $2::uuid`, e.org, svc, at, res, state); err != nil {
			e.t.Fatal(err)
		}
	})
}

func TestSelfClearedHasAnExactLimitAndAfterHoursHasExactEdges(t *testing.T) {
	e := newEnv(t)
	secs := func(n int) *int { return &n }
	// Tuesday 2026-06-09 in UTC: working hours are 08:00 up to 22:00.
	e.incidentAt(e.svc, "2026-06-09T21:59:00Z", secs(601)) // working hours; cleared after 10m01s: not self-cleared
	e.incidentAt(e.svc, "2026-06-09T22:00:00Z", secs(600)) // after hours; exactly 10 minutes: self-cleared
	e.incidentAt(e.svc, "2026-06-10T07:59:00Z", nil)       // after hours
	e.incidentAt(e.svc, "2026-06-10T08:00:00Z", nil)       // working hours
	e.incidentAt(e.svc, "2026-06-13T12:00:00Z", nil)       // Saturday noon
	e.incidentAt(e.svc, "2026-06-14T12:00:00Z", nil)       // Sunday noon
	e.incidentAt(e.svc, "2026-06-12T12:00:00Z", nil)       // Friday noon: working hours
	r := e.reliability(e.token, "?from=2026-06-09T00:00:00Z&to=2026-06-15T00:00:00Z&tz=UTC", 200).Report.Totals
	if r.Paged != 7 || r.SelfCleared != 1 || r.AfterHours != 4 {
		t.Fatalf("%+v", r)
	}
}

func TestADisabledObjectiveIsLeftOut(t *testing.T) {
	e := newEnv(t)
	c := e.newExternal(uniq("c"), 300)
	var s struct{ ID string }
	e.call("POST", "/api/v1/slos", e.token, map[string]any{"check_id": c.ID, "name": "Off", "target": 99, "window_days": 7}, 201, &s)
	if n := len(e.reliability(e.token, "", 200).Report.SLOs); n != 1 {
		t.Fatalf("%d", n)
	}
	e.call("PATCH", "/api/v1/slos/"+s.ID, e.token, map[string]any{"enabled": false}, 200, nil)
	if n := len(e.reliability(e.token, "", 200).Report.SLOs); n != 0 {
		t.Fatalf("a switched-off objective is not in the report: %d", n)
	}
}

func TestServicesAreOrderedByPagesBeforeAlerts(t *testing.T) {
	e := newEnv(t)
	loud, _ := e.newService("loud")
	e.incidentAt(e.svc, "2026-06-10T12:00:00Z", nil)
	e.ownerExec(func(c *pgx.Conn) {
		for i := 0; i < 5; i++ {
			if _, err := c.Exec(context.Background(), `INSERT INTO alert (org_id, service_id, fingerprint, dedup_key, source, action, received_at)
			    VALUES ($1::uuid,$2::uuid,sha256(gen_random_uuid()::text::bytea),'k','test','trigger','2026-06-10T12:00:00Z')`, e.org, loud); err != nil {
				t.Fatal(err)
			}
		}
	})
	r := e.reliability(e.token, "?from=2026-06-09T00:00:00Z&to=2026-06-15T00:00:00Z", 200).Report
	if len(r.Services) != 2 || r.Services[0].ID != e.svc || r.Services[1].ID != loud || r.Services[1].Alerts != 5 || r.Services[1].Paged != 0 {
		t.Fatalf("a service with more alerts but no pages ranks below one that paged: %+v", r.Services)
	}
}

func TestAMemberWhoLeftIsNotEvenQueuedForTheWeeklyReport(t *testing.T) {
	e := newEnv(t)
	id, _, tok := e.newMember("responder")
	e.subscribeReport(tok, "left@example.test")
	e.reportSettings(e.token, map[string]any{"enabled": true}, 200)
	e.ownerExec(func(c *pgx.Conn) {
		_, _ = c.Exec(context.Background(), `DELETE FROM membership WHERE user_id = $1::uuid AND org_id = $2::uuid`, id, e.org)
	})
	e.ageReport(1)
	e.fastForward(reliability.TimerKind)
	e.drain(e.reportWorker())
	if n := e.reportNotifications(); n != 0 {
		t.Fatalf("queued for someone who left: %d", n)
	}
}
