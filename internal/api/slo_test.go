package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type sloView struct {
	ID         string  `json:"id"`
	CheckID    string  `json:"check_id"`
	CheckName  string  `json:"check_name"`
	Name       string  `json:"name"`
	Target     float64 `json:"target"`
	WindowDays int     `json:"window_days"`
	Enabled    bool    `json:"enabled"`
	Status     struct {
		SLI             *float64 `json:"sli"`
		BudgetRemaining *float64 `json:"budget_remaining"`
		Events          int64    `json:"events"`
		Failed          int64    `json:"failed"`
		Alert           string   `json:"alert"`
		Met             *bool    `json:"met"`
	} `json:"status"`
}

// sloCheck makes a check and returns its id and an agent to attach results to.
func (e *env) sloCheck() (checkID, agentID string) {
	e.t.Helper()
	var c struct {
		ID string `json:"id"`
	}
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq("slo"), "kind": "tcp", "target": "db.internal:5432"}, 201, &c)
	agentID = e.enrolAgentAt(map[string]string{}, 3)
	return c.ID, agentID
}

func (e *env) results(check, agent string, age time.Duration, n int, ok bool) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		ctx := context.Background()
		if _, err := c.Exec(ctx, `SELECT ensure_check_result_partitions((now() AT TIME ZONE 'UTC')::date - 1, 4)`); err != nil {
			e.t.Fatal(err)
		}
		for i := 0; i < n; i++ {
			ts := time.Now().Add(-age - time.Duration(i)*time.Second)
			if _, err := c.Exec(ctx, `INSERT INTO check_result (org_id, check_id, agent_id, ts, received_at, ok, latency_ms) VALUES ($1::uuid,$2::uuid,$3::uuid,$4,now(),$5,10)`,
				e.org, check, agent, ts, ok); err != nil {
				e.t.Fatal(err)
			}
		}
	})
}

func TestSLOCreateValidateListAndPermissions(t *testing.T) {
	e := newEnv(t)
	check, _ := e.sloCheck()
	_, resp := e.newResponder()
	view := e.viewerToken()
	body := func(extra map[string]any) map[string]any {
		out := map[string]any{"check_id": check, "name": uniq("avail"), "target": 99.9, "window_days": 30}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}

	// Only people who can manage create them.
	e.call("POST", "/api/v1/slos", resp, body(nil), 403, nil)
	e.call("POST", "/api/v1/slos", view, body(nil), 403, nil)
	e.call("POST", "/api/v1/slos", "", body(nil), 401, nil)

	var made sloView
	e.call("POST", "/api/v1/slos", e.token, body(map[string]any{"name": "Checkout availability"}), 201, &made)
	if made.ID == "" || made.CheckID != check || made.Target != 99.9 || made.WindowDays != 30 || !made.Enabled || made.Status.Alert != "ok" {
		t.Fatalf("%+v", made)
	}
	if made.Status.SLI != nil || made.Status.Met != nil || made.Status.Events != 0 {
		t.Fatalf("no data must not read as a number: %+v", made.Status)
	}
	// A timer is armed, once.
	var timers int
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT count(*) FROM timer WHERE kind = 'slo.eval' AND subject_id = $1::uuid`, made.ID).Scan(&timers)
	})
	if timers != 1 {
		t.Fatalf("%d timers", timers)
	}

	// Anyone can read.
	for _, tok := range []string{resp, view, e.token} {
		var l struct{ SLOs []sloView }
		e.call("GET", "/api/v1/slos", tok, nil, 200, &l)
		if len(l.SLOs) != 1 || l.SLOs[0].Name != "Checkout availability" || l.SLOs[0].CheckName == "" {
			t.Fatalf("%+v", l)
		}
	}
	e.call("GET", "/api/v1/slos", "", nil, 401, nil)
	var byCheck struct{ SLOs []sloView }
	e.call("GET", "/api/v1/slos?check_id="+check, e.token, nil, 200, &byCheck)
	if len(byCheck.SLOs) != 1 {
		t.Fatal("filter by check")
	}
	e.call("GET", "/api/v1/slos?check_id=nope", e.token, nil, 400, nil)

	// What is refused.
	e.call("POST", "/api/v1/slos", e.token, body(map[string]any{"name": "Checkout availability"}), 409, nil)
	for name, extra := range map[string]map[string]any{
		"target 100":         {"target": 100.0},
		"target 89":          {"target": 89.0},
		"target text":        {"target": "high"},
		"window 10":          {"window_days": 10},
		"window 0":           {"window_days": 0},
		"empty name":         {"name": "  "},
		"long name":          {"name": strings.Repeat("x", 121)},
		"unknown check":      {"check_id": "00000000-0000-0000-0000-000000000000"},
		"malformed check id": {"check_id": "not-a-uuid"},
	} {
		var eb map[string]any
		e.call("POST", "/api/v1/slos", e.token, body(extra), 400, &eb)
		if eb["error"] == nil {
			t.Errorf("%s: no message", name)
		}
	}
	e.call("POST", "/api/v1/slos", e.token, map[string]any{"name": "x"}, 400, nil)
	for _, days := range []int{7, 14, 28, 30} {
		e.call("POST", "/api/v1/slos", e.token, body(map[string]any{"window_days": days}), 201, nil)
	}
}

func TestSLOStatusAndBurnAlertReachTheIncidentList(t *testing.T) {
	e := newEnv(t)
	check, agent := e.sloCheck()
	var s sloView
	e.call("POST", "/api/v1/slos", e.token, map[string]any{"check_id": check, "name": "Availability", "target": 99, "window_days": 30}, 201, &s)

	// Healthy for a while, then five failures.
	e.results(check, agent, 3*time.Minute, 95, true)
	e.results(check, agent, 5*time.Second, 5, false)
	var got struct{ SLOs []sloView }
	e.call("GET", "/api/v1/slos", e.token, nil, 200, &got)
	st := got.SLOs[0].Status
	if st.Events != 100 || st.Failed != 5 || st.SLI == nil || *st.SLI != 95 || st.Met == nil || *st.Met || st.BudgetRemaining == nil || *st.BudgetRemaining >= 0 {
		t.Fatalf("%+v", st)
	}
	if st.Alert != "ok" {
		t.Fatal("a read must not raise anything")
	}
	var inc struct {
		Incidents []struct{ Title, Source, Urgency string } `json:"incidents"`
	}
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &inc)
	for _, i := range inc.Incidents {
		if i.Source == "slo" {
			t.Fatal("listing raised an incident")
		}
	}

	// A change to the objective settles the alert straight away: the burn is far past the threshold.
	e.call("PATCH", "/api/v1/slos/"+s.ID, e.token, map[string]any{"target": 99.9}, 200, &s)
	if s.Status.Alert != "fast" || s.Target != 99.9 {
		t.Fatalf("%+v", s)
	}
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &inc)
	var n int
	for _, i := range inc.Incidents {
		if i.Source == "slo" && strings.Contains(i.Title, "Availability") && strings.Contains(i.Title, "burning its error budget fast") && i.Urgency == "high" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d slo incidents in %+v", n, inc.Incidents)
	}
	// Changing it again does not open a second one.
	e.call("PATCH", "/api/v1/slos/"+s.ID, e.token, map[string]any{"name": "Availability (renamed)"}, 200, &s)
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &inc)
	n = 0
	for _, i := range inc.Incidents {
		if i.Source == "slo" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("a rename opened %d incidents", n)
	}

	// Switching it off closes the incident (it is open until then).
	var live struct {
		Incidents []struct{ Source, State string } `json:"incidents"`
	}
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &live)
	opened := 0
	for _, i := range live.Incidents {
		if i.Source == "slo" && i.State == "triggered" {
			opened++
		}
	}
	if opened != 1 {
		t.Fatalf("expected one triggered slo incident, saw %d", opened)
	}
	e.call("PATCH", "/api/v1/slos/"+s.ID, e.token, map[string]any{"enabled": false}, 200, &s)
	if s.Enabled || s.Status.Alert != "ok" {
		t.Fatalf("%+v", s)
	}
	var open struct {
		Incidents []struct{ Source, State string } `json:"incidents"`
	}
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &open)
	for _, i := range open.Incidents {
		if i.Source == "slo" && i.State != "resolved" {
			t.Fatalf("an incident stayed open after the objective was switched off: %+v", i)
		}
	}
	// Switching it on arms a timer again.
	e.call("PATCH", "/api/v1/slos/"+s.ID, e.token, map[string]any{"enabled": true}, 200, &s)
	var timers int
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT count(*) FROM timer WHERE kind = 'slo.eval' AND subject_id = $1::uuid`, s.ID).Scan(&timers)
	})
	if timers != 1 {
		t.Fatalf("%d timers after enabling", timers)
	}
}

func TestSLOUpdateDeleteAndIsolation(t *testing.T) {
	e := newEnv(t)
	check, agent := e.sloCheck()
	var a, b sloView
	e.call("POST", "/api/v1/slos", e.token, map[string]any{"check_id": check, "name": "A", "target": 99, "window_days": 28}, 201, &a)
	e.call("POST", "/api/v1/slos", e.token, map[string]any{"check_id": check, "name": "B", "target": 99, "window_days": 28}, 201, &b)
	_, resp := e.newResponder()

	e.call("PATCH", "/api/v1/slos/"+a.ID, resp, map[string]any{"name": "Z"}, 403, nil)
	e.call("DELETE", "/api/v1/slos/"+a.ID, resp, nil, 403, nil)
	e.call("PATCH", "/api/v1/slos/"+a.ID, e.token, map[string]any{"name": "B"}, 409, nil) // taken
	e.call("PATCH", "/api/v1/slos/"+a.ID, e.token, map[string]any{"target": 100}, 400, nil)
	e.call("PATCH", "/api/v1/slos/"+a.ID, e.token, map[string]any{"window_days": 3}, 400, nil)
	e.call("PATCH", "/api/v1/slos/"+a.ID, e.token, map[string]any{"name": "A"}, 200, nil) // its own name is fine
	e.call("PATCH", "/api/v1/slos/00000000-0000-0000-0000-000000000000", e.token, map[string]any{"name": "x"}, 404, nil)
	e.call("PATCH", "/api/v1/slos/garbage", e.token, map[string]any{"name": "x"}, 404, nil)
	e.call("DELETE", "/api/v1/slos/garbage", e.token, nil, 404, nil)
	var upd sloView
	e.call("PATCH", "/api/v1/slos/"+a.ID, e.token, map[string]any{"name": "A2", "target": 99.95, "window_days": 7}, 200, &upd)
	if upd.Name != "A2" || upd.Target != 99.95 || upd.WindowDays != 7 {
		t.Fatalf("%+v", upd)
	}

	// Another organization sees and touches nothing of it.
	other := newEnv(t)
	var l struct{ SLOs []sloView }
	other.call("GET", "/api/v1/slos", other.token, nil, 200, &l)
	if len(l.SLOs) != 0 {
		t.Fatalf("leaked: %+v", l)
	}
	other.call("PATCH", "/api/v1/slos/"+a.ID, other.token, map[string]any{"name": "mine"}, 404, nil)
	other.call("DELETE", "/api/v1/slos/"+a.ID, other.token, nil, 404, nil)
	other.call("POST", "/api/v1/slos", other.token, map[string]any{"check_id": check, "name": "steal", "target": 99, "window_days": 7}, 400, nil)

	// An open burn alert is closed when its objective is deleted, whichever way the id is written.
	e.results(check, agent, 3*time.Minute, 90, true)
	e.results(check, agent, 3*time.Second, 10, false)
	e.call("PATCH", "/api/v1/slos/"+strings.ToUpper(b.ID), e.token, map[string]any{"target": 99.9}, 200, &b) // raised through the upper-case spelling
	if b.Status.Alert != "fast" {
		t.Fatalf("%+v", b)
	}
	e.call("DELETE", "/api/v1/slos/"+b.ID, e.token, nil, 200, nil) // closed through the lower-case one
	e.call("DELETE", "/api/v1/slos/"+b.ID, e.token, nil, 404, nil)
	var open struct {
		Incidents []struct{ Source, State string } `json:"incidents"`
	}
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &open)
	for _, i := range open.Incidents {
		if i.Source == "slo" && i.State != "resolved" {
			t.Fatalf("deleting the objective left its incident open: %+v", i)
		}
	}
	var after struct{ SLOs []sloView }
	e.call("GET", "/api/v1/slos", e.token, nil, 200, &after)
	if len(after.SLOs) != 1 || after.SLOs[0].Name != "A2" {
		t.Fatalf("%+v", after.SLOs)
	}
}

func TestSLOWritesAreAudited(t *testing.T) {
	e := newEnv(t)
	check, _ := e.sloCheck()
	var s sloView
	e.call("POST", "/api/v1/slos", e.token, map[string]any{"check_id": check, "name": "audited", "target": 99, "window_days": 7}, 201, &s)
	e.call("PATCH", "/api/v1/slos/"+s.ID, e.token, map[string]any{"target": 98}, 200, nil)
	e.call("DELETE", "/api/v1/slos/"+s.ID, e.token, nil, 200, nil)
	var a struct {
		Entries []struct{ Action string } `json:"entries"`
	}
	e.call("GET", "/api/v1/audit", e.token, nil, 200, &a)
	seen := map[string]bool{}
	for _, x := range a.Entries {
		seen[x.Action] = true
	}
	for _, want := range []string{"POST /api/v1/slos", "PATCH /api/v1/slos/{id}", "DELETE /api/v1/slos/{id}"} {
		if !seen[want] {
			t.Errorf("no audit entry for %s: %v", want, seen)
		}
	}
}

func TestSLOsPerOrganizationAreCapped(t *testing.T) {
	e := newEnv(t)
	check, _ := e.sloCheck()
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `INSERT INTO slo (org_id, check_id, name, target, window_days)
		    SELECT $1::uuid, $2::uuid, 'bulk ' || g, 99, 7 FROM generate_series(1, 200) g`, e.org, check); err != nil {
			t.Fatal(err)
		}
	})
	e.call("POST", "/api/v1/slos", e.token, map[string]any{"check_id": check, "name": "one too many", "target": 99, "window_days": 7}, 400, nil)
}

func TestSLOCreatedOnABurningCheckAlertsAtOnce(t *testing.T) {
	e := newEnv(t)
	check, agent := e.sloCheck()
	e.results(check, agent, 4*time.Minute, 94, true)
	e.results(check, agent, 3*time.Second, 6, false)
	var s sloView
	e.call("POST", "/api/v1/slos", e.token, map[string]any{"check_id": check, "name": "already burning", "target": 99.9, "window_days": 30}, 201, &s)
	if s.Status.Alert != "fast" {
		t.Fatalf("%+v", s.Status)
	}
	var inc struct {
		Incidents []struct{ Source, State string } `json:"incidents"`
	}
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &inc)
	n := 0
	for _, i := range inc.Incidents {
		if i.Source == "slo" && i.State == "triggered" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d incidents", n)
	}
}
