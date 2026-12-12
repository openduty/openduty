package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/timerq"
)

type changeResp struct {
	ID        string `json:"id"`
	Duplicate bool   `json:"duplicate"`
}

func (e *env) postChange(tok string, body map[string]any, want int) changeResp {
	e.t.Helper()
	var out changeResp
	e.call("POST", "/api/v1/changes", tok, body, want, &out)
	return out
}

type changeList struct {
	Changes []struct {
		ID          string    `json:"id"`
		ServiceID   string    `json:"service_id"`
		ServiceName string    `json:"service_name"`
		Time        time.Time `json:"time"`
		Kind        string    `json:"kind"`
		Title       string    `json:"title"`
		URL         string    `json:"url"`
		Actor       string    `json:"actor"`
	}
}

func ago(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }

func TestChangeEventsNeedAServiceToken(t *testing.T) {
	e := newEnv(t)
	body := map[string]any{"title": "deploy v1"}
	e.call("POST", "/api/v1/changes", "", body, 401, nil)
	e.call("POST", "/api/v1/changes", "nope", body, 401, nil)
	// A person's session is not an ingest token.
	e.call("POST", "/api/v1/changes", e.token, body, 401, nil)
	var l changeList
	e.call("GET", "/api/v1/changes", e.token, nil, 200, &l)
	if len(l.Changes) != 0 {
		t.Fatalf("%+v", l)
	}
	e.call("GET", "/api/v1/changes", "", nil, 401, nil)
}

func TestChangeEventsAreValidated(t *testing.T) {
	e := newEnv(t)
	long := strings.Repeat("x", 201)
	for name, body := range map[string]map[string]any{
		"no title":          {},
		"blank title":       {"title": "   "},
		"two lines":         {"title": "a\nb"},
		"control char":      {"title": "a\x00b"},
		"delete char":       {"title": "a\x7fb"},
		"title too long":    {"title": long},
		"bad kind":          {"title": "t", "kind": "rollback"},
		"script url":        {"title": "t", "url": "javascript:alert(1)"},
		"ftp url":           {"title": "t", "url": "ftp://x.example/a"},
		"url with userinfo": {"title": "t", "url": "https://user:pw@x.example/a"},
		"url without host":  {"title": "t", "url": "https:///a"},
		"url too long":      {"title": "t", "url": "https://x.example/" + strings.Repeat("a", 500)},
		"actor two lines":   {"title": "t", "actor": "a\nb"},
		"actor too long":    {"title": "t", "actor": strings.Repeat("a", 101)},
		"bad time":          {"title": "t", "time": "yesterday"},
		"future":            {"title": "t", "time": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)},
		"too old":           {"title": "t", "time": ago(31 * 24 * time.Hour)},
		"external id long":  {"title": "t", "external_id": strings.Repeat("a", 101)},
		"external id nl":    {"title": "t", "external_id": "a\nb"},
	} {
		if r := e.postChange(e.svcTok, body, 400); r.ID != "" {
			t.Errorf("%s: recorded", name)
		}
	}
	// The reason is given, so a CI log says what to fix.
	if b := e.call("POST", "/api/v1/changes", e.svcTok, map[string]any{"title": "t", "time": "yesterday"}, 400, nil); !strings.Contains(string(b), "RFC 3339") {
		t.Fatalf("%s", b)
	}
	var l changeList
	e.call("GET", "/api/v1/changes", e.token, nil, 200, &l)
	if len(l.Changes) != 0 {
		t.Fatalf("a rejected change was stored: %+v", l)
	}

	// The boundaries are inclusive.
	e.postChange(e.svcTok, map[string]any{"title": strings.Repeat("é", 200), "actor": strings.Repeat("a", 100), "external_id": strings.Repeat("a", 100)}, 201)
	e.postChange(e.svcTok, map[string]any{"title": "old", "time": ago(29 * 24 * time.Hour)}, 201)
	e.postChange(e.svcTok, map[string]any{"title": "skew", "time": time.Now().Add(2 * time.Minute).UTC().Format(time.RFC3339)}, 201)
}

func TestChangeEventsDefaultsAndListing(t *testing.T) {
	e := newEnv(t)
	otherSvc, otherTok := e.newService("api")

	e.postChange(e.svcTok, map[string]any{"title": "  deploy web v41  ", "url": "https://ci.example/run/41", "actor": "dana"}, 201)
	e.postChange(e.svcTok, map[string]any{"title": "raise pool size", "kind": "CONFIG", "time": ago(3 * time.Hour)}, 201)
	e.postChange(otherTok, map[string]any{"title": "flip new-checkout", "kind": "flag", "time": ago(time.Hour)}, 201)

	var l changeList
	e.call("GET", "/api/v1/changes", e.token, nil, 200, &l)
	if len(l.Changes) != 3 {
		t.Fatalf("%+v", l)
	}
	// Newest first; defaults filled in; the title is trimmed.
	c := l.Changes[0]
	if c.Title != "deploy web v41" || c.Kind != "deploy" || c.Actor != "dana" || c.URL != "https://ci.example/run/41" || c.ServiceName != "web" || time.Since(c.Time) > time.Minute {
		t.Fatalf("%+v", c)
	}
	if l.Changes[1].Title != "flip new-checkout" || l.Changes[1].Kind != "flag" || l.Changes[1].ServiceName != "api" || l.Changes[2].Kind != "config" {
		t.Fatalf("%+v", l.Changes)
	}

	e.call("GET", "/api/v1/changes?service="+otherSvc, e.token, nil, 200, &l)
	if len(l.Changes) != 1 || l.Changes[0].Title != "flip new-checkout" {
		t.Fatalf("service filter: %+v", l)
	}
	e.call("GET", "/api/v1/changes?service="+strings.ToUpper(otherSvc), e.token, nil, 200, &l)
	if len(l.Changes) != 1 {
		t.Fatalf("upper-case id: %+v", l)
	}
	e.call("GET", "/api/v1/changes?limit=2", e.token, nil, 200, &l)
	if len(l.Changes) != 2 {
		t.Fatalf("limit: %+v", l)
	}
	for _, q := range []string{"limit=0", "limit=201", "limit=x"} {
		e.call("GET", "/api/v1/changes?"+q, e.token, nil, 400, nil)
	}

	// Anyone in the org can read; another org sees nothing.
	_, _, vTok := e.newMember("viewer")
	e.call("GET", "/api/v1/changes", vTok, nil, 200, &l)
	if len(l.Changes) != 3 {
		t.Fatalf("viewer sees %d", len(l.Changes))
	}
	elsewhere := newEnv(t)
	e.postChange(elsewhere.svcTok, map[string]any{"title": "their deploy"}, 201)
	e.call("GET", "/api/v1/changes", e.token, nil, 200, &l)
	for _, c := range l.Changes {
		if c.Title == "their deploy" {
			t.Fatal("another organization's change is visible")
		}
	}
}

func TestARetriedChangeIsRecordedOnce(t *testing.T) {
	e := newEnv(t)
	_, otherTok := e.newService("api")
	first := e.postChange(e.svcTok, map[string]any{"title": "deploy", "external_id": "run-7"}, 201)
	again := e.postChange(e.svcTok, map[string]any{"title": "deploy (retry)", "external_id": "run-7"}, 200)
	if first.ID == "" || again.ID != first.ID || !again.Duplicate || first.Duplicate {
		t.Fatalf("%+v %+v", first, again)
	}
	// The same id on another service is another change; with no id, nothing is merged.
	if r := e.postChange(otherTok, map[string]any{"title": "deploy", "external_id": "run-7"}, 201); r.ID == first.ID {
		t.Fatal("merged across services")
	}
	a := e.postChange(e.svcTok, map[string]any{"title": "same"}, 201)
	b := e.postChange(e.svcTok, map[string]any{"title": "same"}, 201)
	if a.ID == b.ID {
		t.Fatal("changes without an id were merged")
	}
	var l changeList
	e.call("GET", "/api/v1/changes", e.token, nil, 200, &l)
	n := 0
	for _, c := range l.Changes {
		if c.Title == "deploy" || c.Title == "deploy (retry)" {
			n++
		}
	}
	if n != 2 { // one per service
		t.Fatalf("%d", n)
	}
}

type nearby struct {
	Changes []struct {
		Title         string `json:"title"`
		MinutesBefore int    `json:"minutes_before"`
	}
}

func (e *env) nearbyEvents(id string) (found int, out nearby) {
	e.t.Helper()
	var d struct {
		Timeline []struct {
			Kind   string
			Actor  string
			Detail nearby
		}
	}
	e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, &d)
	for _, ev := range d.Timeline {
		if ev.Kind == "changes_nearby" {
			found++
			out = ev.Detail
			if ev.Actor != "system" {
				e.t.Fatalf("actor %q", ev.Actor)
			}
		}
	}
	return
}

func TestAnIncidentShowsTheChangesJustBeforeIt(t *testing.T) {
	e := newEnv(t)
	_, otherTok := e.newService("api")

	e.postChange(e.svcTok, map[string]any{"title": "too old", "time": ago(3 * time.Hour)}, 201)
	e.postChange(e.svcTok, map[string]any{"title": "config A", "kind": "config", "time": ago(90 * time.Minute)}, 201)
	e.postChange(e.svcTok, map[string]any{"title": "config B", "kind": "config", "time": ago(30 * time.Minute)}, 201)
	e.postChange(e.svcTok, map[string]any{"title": "deploy C", "time": ago(10 * time.Minute)}, 201)
	e.postChange(e.svcTok, map[string]any{"title": "deploy D", "url": "https://ci.example/d", "actor": "dana", "time": ago(4 * time.Minute)}, 201)
	e.postChange(otherTok, map[string]any{"title": "someone else's deploy", "time": ago(time.Minute)}, 201)

	id := e.openIncident("changes1")
	n, near := e.nearbyEvents(id)
	if n != 1 || len(near.Changes) != 3 {
		t.Fatalf("%d events, %+v", n, near)
	}
	// Latest three on this service, newest first, with how long before.
	want := []struct {
		t string
		m int
	}{{"deploy D", 4}, {"deploy C", 10}, {"config B", 30}}
	for i, w := range want {
		if near.Changes[i].Title != w.t || near.Changes[i].MinutesBefore != w.m {
			t.Fatalf("%d: %+v, want %v", i, near.Changes[i], w)
		}
	}

	// The incident view lists everything in the two hours before it, not just three, and nothing older.
	var d struct {
		Changes []struct {
			Title         string `json:"title"`
			URL           string `json:"url"`
			Actor         string `json:"actor"`
			OffsetMinutes int    `json:"offset_minutes"`
		}
	}
	e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, &d)
	titles := []string{}
	for _, c := range d.Changes {
		titles = append(titles, c.Title)
	}
	if strings.Join(titles, ",") != "deploy D,deploy C,config B,config A" {
		t.Fatalf("%v", titles)
	}
	if d.Changes[0].URL != "https://ci.example/d" || d.Changes[0].Actor != "dana" || d.Changes[0].OffsetMinutes != 4 {
		t.Fatalf("%+v", d.Changes[0])
	}

	// A change made after the incident opened shows on it while it is open, and one after it closed does not.
	e.postChange(e.svcTok, map[string]any{"title": "rollback"}, 201)
	e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, &d)
	if d.Changes[0].Title != "rollback" || d.Changes[0].OffsetMinutes > 0 {
		t.Fatalf("a change during the incident is not shown: %+v", d.Changes[0])
	}
	e.call("POST", "/api/v1/incidents/"+id+"/resolve", e.token, map[string]any{}, 200, nil)
	time.Sleep(1100 * time.Millisecond)
	e.postChange(e.svcTok, map[string]any{"title": "after it closed"}, 201)
	e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, &d)
	for _, c := range d.Changes {
		if c.Title == "after it closed" {
			t.Fatal("a change made after the incident closed is shown on it")
		}
	}
}

func TestNoChangesMeansNoNoise(t *testing.T) {
	e := newEnv(t)
	e.postChange(e.svcTok, map[string]any{"title": "ancient", "time": ago(5 * time.Hour)}, 201)
	id := e.openIncident("quiet")
	if n, _ := e.nearbyEvents(id); n != 0 {
		t.Fatalf("an incident with nothing nearby got a changes event")
	}
	// A change that would be "in the future" of the incident (the clock-skew allowance) is not "before" it.
	e.postChange(e.svcTok, map[string]any{"title": "skew", "time": time.Now().Add(3 * time.Minute).UTC().Format(time.RFC3339)}, 201)
	id2 := e.openIncident("quiet2")
	if n, _ := e.nearbyEvents(id2); n != 0 {
		t.Fatal("a change dated in the future was reported as before the incident")
	}
	// Posting a change never raises an incident.
	var list struct{ Incidents []struct{ ID string } }
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &list)
	if len(list.Incidents) != 2 {
		t.Fatalf("%d incidents", len(list.Incidents))
	}
}

// A repeated alert on an open incident does not repeat the changes note.
func TestTheChangesNoteIsWrittenOnceWhenTheIncidentOpens(t *testing.T) {
	e := newEnv(t)
	e.postChange(e.svcTok, map[string]any{"title": "deploy", "time": ago(5 * time.Minute)}, 201)
	id := e.openIncident("once")
	e.enqueue(trigger(e.svcTok, "once"), 202)
	e.enqueue(trigger(e.svcTok, "once"), 202)
	if n, _ := e.nearbyEvents(id); n != 1 {
		t.Fatalf("%d notes", n)
	}
	var c int
	e.ownerExec(func(cn *pgx.Conn) {
		if err := cn.QueryRow(context.Background(), `SELECT count(*) FROM change_event WHERE org_id = $1::uuid`, e.org).Scan(&c); err != nil {
			t.Fatal(err)
		}
	})
	if c != 1 {
		t.Fatalf("%d change rows", c)
	}
}

func (e *env) addChangeAs(tok string, body map[string]any, want int) (out struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}) {
	e.t.Helper()
	e.call("POST", "/api/v1/changes/manual", tok, body, want, &out)
	return
}

func TestAChangeCanBeAddedByHandAndDeleted(t *testing.T) {
	e := newEnv(t)
	got := e.addChangeAs(e.token, map[string]any{"service_id": e.svc, "title": "Rolled back checkout", "kind": "config", "time": ago(time.Hour)}, 201)
	var l changeList
	e.call("GET", "/api/v1/changes", e.token, nil, 200, &l)
	if len(l.Changes) != 1 || l.Changes[0].ID != got.ID || l.Changes[0].Kind != "config" || l.Changes[0].Actor == "" {
		t.Fatalf("a hand-added change shows in the list, credited to the member who added it: %+v", l)
	}
	if n := e.count(`SELECT count(*) FROM change_event WHERE id = $1::uuid AND created_by IS NOT NULL`, got.ID); n != 1 {
		t.Fatal("who added it is recorded")
	}
	// It is validated like a posted one.
	e.addChangeAs(e.token, map[string]any{"service_id": e.svc, "title": ""}, 400)
	e.addChangeAs(e.token, map[string]any{"service_id": e.svc, "title": "x", "kind": "party"}, 400)
	e.addChangeAs(e.token, map[string]any{"service_id": e.svc, "title": "x", "url": "javascript:alert(1)"}, 400)
	e.addChangeAs(e.token, map[string]any{"service_id": e.svc, "title": "x", "time": ago(40 * 24 * time.Hour)}, 400)
	e.addChangeAs(e.token, map[string]any{"title": "x"}, 400)
	e.addChangeAs(e.token, map[string]any{"service_id": "00000000-0000-0000-0000-000000000000", "title": "x"}, 404)

	e.call("DELETE", "/api/v1/changes/"+got.ID, e.token, nil, 200, nil)
	e.call("DELETE", "/api/v1/changes/"+got.ID, e.token, nil, 404, nil)
	e.call("DELETE", "/api/v1/changes/not-an-id", e.token, nil, 404, nil)
	e.call("GET", "/api/v1/changes", e.token, nil, 200, &l)
	if len(l.Changes) != 0 {
		t.Fatalf("deleted: %+v", l)
	}
	if n := e.count(`SELECT count(*) FROM audit_log WHERE subject = $1 AND action IN ('change.add','change.delete')`, got.ID); n != 2 {
		t.Fatalf("%d audit entries, want add and delete", n)
	}
}

func TestChangeAddAndDeleteNeedTheManageRole(t *testing.T) {
	e := newEnv(t)
	_, _, resp := e.newMember("responder")
	body := map[string]any{"service_id": e.svc, "title": "nope"}
	e.addChangeAs(resp, body, 403)
	id := e.addChangeAs(e.token, map[string]any{"service_id": e.svc, "title": "keep me"}, 201).ID
	e.call("DELETE", "/api/v1/changes/"+id, resp, nil, 403, nil)
	e.call("POST", "/api/v1/changes/manual", "", body, 401, nil)
	e.call("DELETE", "/api/v1/changes/"+id, "", nil, 401, nil)
	// A service token cannot delete either.
	e.call("DELETE", "/api/v1/changes/"+id, e.svcTok, nil, 401, nil)
	if e.count(`SELECT count(*) FROM change_event WHERE id = $1::uuid`, id) != 1 {
		t.Fatal("refused deletes must change nothing")
	}
}

func TestAChangeCannotBeDeletedFromAnotherOrganization(t *testing.T) {
	e := newEnv(t)
	other := newEnv(t)
	id := e.addChangeAs(e.token, map[string]any{"service_id": e.svc, "title": "mine"}, 201).ID
	other.call("DELETE", "/api/v1/changes/"+id, other.token, nil, 404, nil)
	if e.count(`SELECT count(*) FROM change_event WHERE id = $1::uuid`, id) != 1 {
		t.Fatal("another organization deleted it")
	}
}

func TestChangesCannotBeRecordedAgainstAnArchivedService(t *testing.T) {
	e := newEnv(t)
	a, tok := e.newService(uniq("old"))
	e.archive(a, true, 200)
	e.addChangeAs(e.token, map[string]any{"service_id": a, "title": "x"}, 409)
	e.call("POST", "/api/v1/changes", tok, map[string]any{"title": "x"}, 409, nil)
	if e.count(`SELECT count(*) FROM change_event WHERE service_id = $1::uuid`, a) != 0 {
		t.Fatal("recorded against an archived service")
	}
}

func TestManualChangeExternalIDIsNotRecordedTwice(t *testing.T) {
	e := newEnv(t)
	b := map[string]any{"service_id": e.svc, "title": "ci run", "external_id": "run-1"}
	e.addChangeAs(e.token, b, 201)
	e.addChangeAs(e.token, b, 409)
}

func TestRetentionIsSettableAndValidated(t *testing.T) {
	e := newEnv(t)
	var r struct {
		Change   int `json:"change_retention_days"`
		Evidence int `json:"evidence_retention_days"`
	}
	e.call("GET", "/api/v1/org/retention", e.token, nil, 200, &r)
	if r.Change != 90 {
		t.Fatalf("default is 90 days, got %d", r.Change)
	}
	e.call("PATCH", "/api/v1/org/retention", e.token, map[string]any{"change_retention_days": 14}, 200, &r)
	if r.Change != 14 || r.Evidence == 0 {
		t.Fatalf("%+v", r)
	}
	for _, bad := range []map[string]any{{}, {"change_retention_days": 0}, {"change_retention_days": 4000}, {"evidence_retention_days": -1}} {
		e.call("PATCH", "/api/v1/org/retention", e.token, bad, 400, nil)
	}
	_, _, resp := e.newMember("responder")
	e.call("PATCH", "/api/v1/org/retention", resp, map[string]any{"change_retention_days": 1}, 403, nil)
	e.call("GET", "/api/v1/org/retention", resp, nil, 200, nil)
	if e.count(`SELECT count(*) FROM audit_log WHERE action = 'retention.change' AND org_id = $1::uuid`, e.org) != 1 {
		t.Fatal("a retention change is audit-logged, once")
	}
	e.call("GET", "/api/v1/org/retention", e.token, nil, 200, &r)
	if r.Change != 14 {
		t.Fatalf("a refused change must change nothing: %d", r.Change)
	}
}

func TestThePurgeDeletesOnlyChangesOlderThanEachOrganizationsRetention(t *testing.T) {
	e := newEnv(t)
	other := newEnv(t)
	old := e.addChangeAs(e.token, map[string]any{"service_id": e.svc, "title": "old"}, 201).ID
	recent := e.addChangeAs(e.token, map[string]any{"service_id": e.svc, "title": "recent"}, 201).ID
	short := other.addChangeAs(other.token, map[string]any{"service_id": other.svc, "title": "short-lived org"}, 201).ID
	e.ownerExec(func(c *pgx.Conn) {
		ctx := context.Background()
		for _, q := range []struct {
			sql string
			arg any
		}{
			{`UPDATE change_event SET ts = now() - interval '100 days' WHERE id = $1::uuid`, old},
			{`UPDATE change_event SET ts = now() - interval '80 days' WHERE id = $1::uuid`, recent},
			{`UPDATE change_event SET ts = now() - interval '10 days' WHERE id = $1::uuid`, short},
			{`UPDATE org SET change_retention_days = 7 WHERE id = $1::uuid`, other.org},
		} {
			if _, err := c.Exec(ctx, q.sql, q.arg); err != nil {
				t.Fatal(err)
			}
		}
	})
	n, err := e.store.PurgeChangeEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n < 2 {
		t.Fatalf("purged %d, want at least 2", n)
	}
	exists := func(id string) bool { return e.count(`SELECT count(*) FROM change_event WHERE id = $1::uuid`, id) == 1 }
	if exists(old) {
		t.Fatal("a change past the default 90 days must go")
	}
	if !exists(recent) {
		t.Fatal("a change inside retention must stay")
	}
	if exists(short) {
		t.Fatal("each organization's own retention applies")
	}
}

func TestTheMaintenanceTimerPurgesExpiredChanges(t *testing.T) {
	e := newEnv(t)
	old := e.addChangeAs(e.token, map[string]any{"service_id": e.svc, "title": "old"}, 201).ID
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE change_event SET ts = now() - interval '100 days' WHERE id = $1::uuid`, old); err != nil {
			t.Fatal(err)
		}
	})
	h := checks.MaintenanceHandler(e.store)
	if _, err := h(context.Background(), timerq.Handle{}); err != nil {
		t.Fatal(err)
	}
	if e.count(`SELECT count(*) FROM change_event WHERE id = $1::uuid`, old) != 0 {
		t.Fatal("the maintenance timer must purge expired change events")
	}
}
