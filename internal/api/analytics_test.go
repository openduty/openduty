package api

import (
	"context"
	"math"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// ownerExec runs seed statements as the database owner, which can write timestamps and rows the
// application itself never would (backdated incidents, other people's notifications).
func (e *env) ownerExec(fn func(c *pgx.Conn)) {
	e.t.Helper()
	ctx := context.Background()
	c, err := pgx.Connect(ctx, os.Getenv("OPENDUTY_TEST_OWNER_URL"))
	if err != nil {
		e.t.Fatal(err)
	}
	defer c.Close(ctx)
	fn(c)
}

type anStats struct {
	Incidents   int      `json:"incidents"`
	Resolved    int      `json:"resolved"`
	Open        int      `json:"open"`
	Paged       int      `json:"paged"`
	HighUrgency int      `json:"high_urgency"`
	Acked       int      `json:"acknowledged"`
	MTTAMean    *float64 `json:"mtta_mean_seconds"`
	MTTAMedian  *float64 `json:"mtta_median_seconds"`
	ResolvedN   int      `json:"resolved_paged"`
	MTTRMean    *float64 `json:"mttr_mean_seconds"`
	MTTRMedian  *float64 `json:"mttr_median_seconds"`
}

type anResp struct {
	Period  struct{ From, To time.Time }
	Summary struct {
		Alerts int     `json:"alerts"`
		Stats  anStats `json:"stats"`
	}
	Daily []struct {
		Day       time.Time
		Incidents int
		Alerts    int
	}
	Services []struct {
		ID, Name string
		Alerts   int
		anStats
	}
	People []struct {
		ID, Name    string
		Paged       int     `json:"incidents_paged"`
		NightPaged  int     `json:"night_incidents_paged"`
		Acked       int     `json:"acknowledged"`
		Resolved    int     `json:"resolved"`
		OnCallHours float64 `json:"on_call_hours"`
	}
}

func near(p *float64, want float64) bool { return p != nil && math.Abs(*p-want) < 0.001 }

func (e *env) analytics(query string, want int) (r anResp) {
	e.t.Helper()
	e.call("GET", "/api/v1/analytics"+query, e.token, nil, want, &r)
	return
}

const window = "?from=2026-06-09T00:00:00Z&to=2026-06-14T00:00:00Z"

// seedReportingData builds a known history in June 2026 (all UTC):
//
//	#1 web  high  12 Jun-10 12:00  acked +60s   resolved +600s     paged
//	#2 web  high  Jun-11 03:00     acked +180s  resolved +1800s    paged
//	#3 web  low   Jun-12 10:00     never acked  resolved +300s     paged
//	#4 api  high  Jun-12 11:00     still open                      paged
//	#5 web  high  Jun-12 13:00     held for maintenance, resolved after 2h   NOT paged
//	#6 web  high  Jun-12 14:00     parked as flapping              NOT paged
//	#7 web  high  May-01           outside the window
//	#8 web  low   Jun-09 00:00:00  open, exactly at the start of the window (inside)
//	#9 web  low   Jun-14 00:00:00  open, exactly at the end of the window (outside)
func (e *env) seedReportingData() (api string, ids [10]string) {
	e.t.Helper()
	api, _ = e.newService("api")
	e.ownerExec(func(c *pgx.Conn) {
		ctx := context.Background()
		mk := func(n int, svc, state, urgency, trig string, ackSecs, resSecs *int) {
			var ack, res any
			if ackSecs != nil {
				ack = *ackSecs
			}
			if resSecs != nil {
				res = *resSecs
			}
			if err := c.QueryRow(ctx, `INSERT INTO incident (org_id, service_id, fingerprint, title, source, state, urgency, escalation_policy_id, triggered_at, acked_at, resolved_at)
			    SELECT $1::uuid, $2::uuid, sha256(gen_random_uuid()::text::bytea), 'inc', 'test', $3, $4, escalation_policy_id, $5::timestamptz,
			           CASE WHEN $6::int IS NULL THEN NULL ELSE $5::timestamptz + make_interval(secs => $6::int) END,
			           CASE WHEN $7::int IS NULL THEN NULL ELSE $5::timestamptz + make_interval(secs => $7::int) END
			      FROM service WHERE id = $2::uuid RETURNING id::text`, e.org, svc, state, urgency, trig, ack, res).Scan(&ids[n]); err != nil {
				e.t.Fatal(err)
			}
		}
		i := func(v int) *int { return &v }
		mk(1, e.svc, "resolved", "high", "2026-06-10T12:00:00Z", i(60), i(600))
		mk(2, e.svc, "resolved", "high", "2026-06-11T03:00:00Z", i(180), i(1800))
		mk(3, e.svc, "resolved", "low", "2026-06-12T10:00:00Z", nil, i(300))
		mk(4, api, "triggered", "high", "2026-06-12T11:00:00Z", nil, nil)
		mk(5, e.svc, "resolved", "high", "2026-06-12T13:00:00Z", nil, i(7200))
		mk(6, e.svc, "suppressed", "high", "2026-06-12T14:00:00Z", nil, nil)
		mk(7, e.svc, "resolved", "high", "2026-05-01T12:00:00Z", i(5), i(10))
		mk(8, e.svc, "triggered", "low", "2026-06-09T00:00:00Z", nil, nil) // exactly at the start: inside
		mk(9, e.svc, "triggered", "low", "2026-06-14T00:00:00Z", nil, nil) // exactly at the end: outside
		if _, err := c.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind) VALUES ($1::uuid,$2::uuid,'held')`, e.org, ids[5]); err != nil {
			e.t.Fatal(err)
		}
		alert := func(svc, action, at string) {
			if _, err := c.Exec(ctx, `INSERT INTO alert (org_id, service_id, fingerprint, dedup_key, source, action, received_at)
			    VALUES ($1::uuid,$2::uuid,sha256(gen_random_uuid()::text::bytea),'k','test',$3,$4::timestamptz)`, e.org, svc, action, at); err != nil {
				e.t.Fatal(err)
			}
		}
		alert(e.svc, "trigger", "2026-06-10T12:00:00Z")
		alert(e.svc, "trigger", "2026-06-10T12:05:00Z")
		alert(e.svc, "trigger", "2026-06-11T03:00:00Z")
		alert(api, "trigger", "2026-06-12T11:00:00Z")
		alert(e.svc, "resolve", "2026-06-10T12:10:00Z") // a resolve is not an alert that needed attention
		alert(e.svc, "trigger", "2026-05-01T12:00:00Z") // outside the window
	})
	return api, ids
}

func TestAnalyticsSummaryAndPerServiceFigures(t *testing.T) {
	e := newEnv(t)
	apiSvc, _ := e.seedReportingData()
	r := e.analytics(window, 200)
	s := r.Summary.Stats
	if s.Incidents != 7 || s.Resolved != 4 || s.Open != 2 || s.Paged != 5 || s.HighUrgency != 5 {
		t.Fatalf("counts: %+v", s)
	}
	if s.Acked != 2 || !near(s.MTTAMean, 120) || !near(s.MTTAMedian, 120) {
		t.Fatalf("MTTA over the two acknowledged paged incidents: %+v mean=%v median=%v", s, s.MTTAMean, s.MTTAMedian)
	}
	if s.ResolvedN != 3 || !near(s.MTTRMean, 900) || !near(s.MTTRMedian, 600) {
		t.Fatalf("MTTR over the three resolved paged incidents (the held one is excluded): n=%d mean=%v median=%v", s.ResolvedN, s.MTTRMean, s.MTTRMedian)
	}
	if r.Summary.Alerts != 4 {
		t.Fatalf("only trigger alerts inside the window count, got %d", r.Summary.Alerts)
	}
	if !r.Period.From.Equal(time.Date(2026, 6, 9, 0, 0, 0, 0, time.UTC)) || !r.Period.To.Equal(time.Date(2026, 6, 14, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v", r.Period)
	}

	if len(r.Services) != 2 || r.Services[0].ID != e.svc || r.Services[1].ID != apiSvc {
		t.Fatalf("services ordered by incidents: %+v", r.Services)
	}
	web, api := r.Services[0], r.Services[1]
	if web.Incidents != 6 || web.Alerts != 3 || web.Resolved != 4 || web.Paged != 4 || web.Acked != 2 || !near(web.MTTRMean, 900) || !near(web.MTTAMean, 120) {
		t.Fatalf("web: %+v", web)
	}
	if api.Incidents != 1 || api.Alerts != 1 || api.Open != 1 || api.Paged != 1 || api.MTTAMean != nil || api.MTTRMean != nil {
		t.Fatalf("api has nothing to average, so the mean must be absent and not zero: %+v", api)
	}
	if web.Name != "web" || api.Name != "api" {
		t.Fatalf("%s %s", web.Name, api.Name)
	}

	// The same window with nothing in it.
	empty := e.analytics("?from=2025-01-01T00:00:00Z&to=2025-01-08T00:00:00Z", 200)
	if empty.Summary.Stats.Incidents != 0 || empty.Summary.Stats.MTTAMean != nil || len(empty.Services) != 0 || len(empty.People) != 0 || len(empty.Daily) != 7 {
		t.Fatalf("%+v", empty)
	}
}

func TestAnalyticsDailySeriesHasNoGaps(t *testing.T) {
	e := newEnv(t)
	e.seedReportingData()
	r := e.analytics(window, 200)
	if len(r.Daily) != 5 {
		t.Fatalf("Jun 9..Jun 13 is five days: %+v", r.Daily)
	}
	want := []struct{ inc, al int }{{1, 0}, {1, 2}, {1, 1}, {4, 1}, {0, 0}}
	for i, w := range want {
		d := r.Daily[i]
		if d.Incidents != w.inc || d.Alerts != w.al || !d.Day.Equal(time.Date(2026, 6, 9+i, 0, 0, 0, 0, time.UTC)) {
			t.Errorf("day %d: %+v want %+v", i, d, w)
		}
	}
}

func TestAnalyticsPeopleLoadUsesEachPersonsOwnClock(t *testing.T) {
	e := newEnv(t)
	_, ids := e.seedReportingData()
	resp, respTok := e.newResponder()
	_ = respTok
	var ownerCM, respCM string
	e.ownerExec(func(c *pgx.Conn) {
		ctx := context.Background()
		// The owner lives in Los Angeles (UTC-7 in June); the responder is on UTC.
		if _, err := c.Exec(ctx, `UPDATE app_user SET timezone = 'America/Los_Angeles' WHERE id = $1::uuid`, e.user); err != nil {
			t.Fatal(err)
		}
		if err := c.QueryRow(ctx, `SELECT id::text FROM contact_method WHERE user_id = $1::uuid LIMIT 1`, e.user).Scan(&ownerCM); err != nil {
			t.Fatal(err)
		}
		if err := c.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address) VALUES ($1::uuid,'sms','+15550002') RETURNING id::text`, resp).Scan(&respCM); err != nil {
			t.Fatal(err)
		}
		n := 0
		notify := func(user, cm, inc, state, at string) {
			n++
			if _, err := c.Exec(ctx, `INSERT INTO notification (org_id, incident_id, user_id, contact_method_id, kind, idempotency_key, send_after, state, delivered_at)
			    VALUES ($1::uuid,$2::uuid,$3::uuid,$4::uuid,'sms',$5,$6::timestamptz,$7,$6::timestamptz)`,
				e.org, inc, user, cm, uniq("n"), at, state); err != nil {
				t.Fatal(err)
			}
		}
		notify(e.user, ownerCM, ids[1], "sent", "2026-06-10T12:00:05Z")    // 05:00 in LA: night
		notify(e.user, ownerCM, ids[2], "sent", "2026-06-11T03:00:05Z")    // 20:00 the evening before in LA: not night
		notify(e.user, ownerCM, ids[2], "sent", "2026-06-11T03:10:00Z")    // a second channel for the same incident: still one
		notify(e.user, ownerCM, ids[3], "sent", "2026-06-12T10:00:05Z")    // 03:00 in LA: night
		notify(e.user, ownerCM, ids[4], "pending", "2026-06-12T11:00:05Z") // never delivered: not a page
		notify(e.user, ownerCM, ids[7], "sent", "2026-05-01T12:00:05Z")    // outside the window
		notify(resp, respCM, ids[1], "sent", "2026-06-10T12:00:30Z")       // 12:00 UTC: day
		notify(resp, respCM, ids[4], "sent", "2026-06-12T23:30:00Z")       // 23:30 UTC: night
		ev := func(inc, kind, actor, at string) {
			if _, err := c.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, ts) VALUES ($1::uuid,$2::uuid,$3,$4,$5::timestamptz)`, e.org, inc, kind, actor, at); err != nil {
				t.Fatal(err)
			}
		}
		ev(ids[1], "acknowledged", "user:"+e.user, "2026-06-10T12:01:00Z")
		ev(ids[2], "acknowledged", "user:"+e.user, "2026-06-11T03:03:00Z")
		ev(ids[2], "acknowledged", "user:"+e.user, "2026-06-11T03:05:00Z") // acknowledging twice is still one incident
		ev(ids[1], "resolved", "user:"+e.user, "2026-06-10T12:10:00Z")
		ev(ids[2], "resolved", "user:"+resp, "2026-06-11T03:30:00Z")
		ev(ids[3], "resolved", "user:"+resp, "2026-06-12T10:05:00Z")
		ev(ids[3], "resolved", "alert:api", "2026-06-12T10:05:00Z")    // a source clearing itself is nobody's work
		ev(ids[7], "resolved", "user:"+e.user, "2026-05-01T12:00:10Z") // outside the window

		// Shifts: the owner is on two schedules that overlap, plus one that straddles the start of the window.
		var s1, s2 string
		if err := c.QueryRow(ctx, `INSERT INTO schedule (org_id, name) VALUES ($1::uuid,'a') RETURNING id::text`, e.org).Scan(&s1); err != nil {
			t.Fatal(err)
		}
		if err := c.QueryRow(ctx, `INSERT INTO schedule (org_id, name) VALUES ($1::uuid,'b') RETURNING id::text`, e.org).Scan(&s2); err != nil {
			t.Fatal(err)
		}
		shift := func(sch, user, a, b string) {
			if _, err := c.Exec(ctx, `INSERT INTO shift (org_id, schedule_id, user_id, starts_at_utc, ends_at_utc, source) VALUES ($1::uuid,$2::uuid,$3::uuid,$4::timestamptz,$5::timestamptz,'layer')`, e.org, sch, user, a, b); err != nil {
				t.Fatal(err)
			}
		}
		shift(s1, e.user, "2026-06-10T00:00:00Z", "2026-06-10T12:00:00Z")
		shift(s2, e.user, "2026-06-10T06:00:00Z", "2026-06-10T18:00:00Z") // overlaps 6h: union is 18h
		shift(s1, e.user, "2026-06-08T20:00:00Z", "2026-06-09T04:00:00Z") // only 4h of it is inside the window
		shift(s1, resp, "2026-06-11T00:00:00Z", "2026-06-12T00:00:00Z")
	})

	r := e.analytics(window, 200)
	if len(r.People) != 2 {
		t.Fatalf("%+v", r.People)
	}
	byID := map[string]int{r.People[0].ID: 0, r.People[1].ID: 1}
	o, p := r.People[byID[e.user]], r.People[byID[resp]]
	if o.Paged != 3 || o.NightPaged != 2 {
		t.Errorf("owner paged %d (night %d), want 3 and 2: night means local 22:00-08:00", o.Paged, o.NightPaged)
	}
	if o.Acked != 2 || o.Resolved != 1 {
		t.Errorf("owner acked %d resolved %d", o.Acked, o.Resolved)
	}
	if math.Abs(o.OnCallHours-22) > 0.001 {
		t.Errorf("owner on call %.2fh, want 22 (18 merged + 4 clipped)", o.OnCallHours)
	}
	if p.Paged != 2 || p.NightPaged != 1 || p.Acked != 0 || p.Resolved != 2 || math.Abs(p.OnCallHours-24) > 0.001 {
		t.Errorf("responder: %+v", p)
	}
	if o.Name != "Owner" || p.Name != "R" {
		t.Errorf("names %q %q", o.Name, p.Name)
	}
	if r.People[0].ID != e.user {
		t.Errorf("most paged first: %+v", r.People)
	}
}

func TestAnalyticsOnCallHoursNeverCountTheFuture(t *testing.T) {
	e := newEnv(t)
	e.ownerExec(func(c *pgx.Conn) {
		ctx := context.Background()
		var sch string
		if err := c.QueryRow(ctx, `INSERT INTO schedule (org_id, name) VALUES ($1::uuid,'future') RETURNING id::text`, e.org).Scan(&sch); err != nil {
			t.Fatal(err)
		}
		// On call from two hours ago until ten hours from now, and a later shift that has not started.
		for _, q := range []string{
			`INSERT INTO shift (org_id, schedule_id, user_id, starts_at_utc, ends_at_utc, source) VALUES ($1::uuid,$2::uuid,$3::uuid, now() - interval '2 hours', now() + interval '10 hours', 'layer')`,
			`INSERT INTO shift (org_id, schedule_id, user_id, starts_at_utc, ends_at_utc, source) VALUES ($1::uuid,$2::uuid,$3::uuid, now() + interval '1 day', now() + interval '2 days', 'layer')`,
		} {
			if _, err := c.Exec(ctx, q, e.org, sch, e.user); err != nil {
				t.Fatal(err)
			}
		}
	})
	to := time.Now().Add(5 * 24 * time.Hour).UTC().Format(time.RFC3339)
	r := e.analytics("?from="+time.Now().Add(-24*time.Hour).UTC().Format(time.RFC3339)+"&to="+to, 200)
	if len(r.People) != 1 || r.People[0].OnCallHours < 1.9 || r.People[0].OnCallHours > 2.2 {
		t.Fatalf("only the two hours already served count: %+v", r.People)
	}
}

func TestAnalyticsPeriodValidationDefaultsAndAccess(t *testing.T) {
	e := newEnv(t)
	for _, q := range []string{
		"?from=yesterday", "?to=tomorrow", "?from=2026-06-10T00:00:00Z&to=2026-06-10T00:00:00Z", "?from=2026-06-11T00:00:00Z&to=2026-06-10T00:00:00Z",
		"?from=2025-01-01T00:00:00Z&to=2026-06-10T00:00:00Z", "?from=2026-06-10",
	} {
		e.analytics(q, 400)
	}
	for _, q := range []string{"?days=0", "?days=367", "?days=abc", "?days=-3", "?days=7&from=2026-06-01T00:00:00Z", "?days=7&to=2026-06-01T00:00:00Z"} {
		e.analytics(q, 400)
	}
	for days, want := range map[string]time.Duration{"1": 24 * time.Hour, "7": 7 * 24 * time.Hour, "366": 366 * 24 * time.Hour} {
		dr := e.analytics("?days="+days, 200)
		if got := dr.Period.To.Sub(dr.Period.From); got != want {
			t.Fatalf("days=%s spans %v, want %v", days, got, want)
		}
		if time.Since(dr.Period.To) > time.Minute {
			t.Fatalf("days=%s must end now, ends %v", days, dr.Period.To)
		}
	}
	r := e.analytics("", 200)
	if d := r.Period.To.Sub(r.Period.From); d != 30*24*time.Hour {
		t.Fatalf("the default is the last 30 days, got %v", d)
	}
	if len(r.Daily) < 30 || len(r.Daily) > 31 {
		t.Fatalf("%d days", len(r.Daily))
	}
	e.call("GET", "/api/v1/analytics", e.viewerToken(), nil, 200, nil)
	e.call("GET", "/api/v1/analytics", "", nil, 401, nil)
}

func TestAnalyticsIsTenantIsolated(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	a.seedReportingData()
	r := b.analytics(window, 200)
	if r.Summary.Stats.Incidents != 0 || r.Summary.Alerts != 0 || len(r.Services) != 0 || len(r.People) != 0 {
		t.Fatalf("org B sees org A's history: %+v", r.Summary)
	}
	if got := a.analytics(window, 200).Summary.Stats.Incidents; got != 7 {
		t.Fatalf("org A: %d", got)
	}
}
