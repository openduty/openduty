package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
)

func (e *env) window(extra map[string]any) string {
	e.t.Helper()
	body := map[string]any{"name": uniq("mw"), "service_id": e.svc,
		"starts_at": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), "ends_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	for k, v := range extra {
		body[k] = v
	}
	var out struct{ ID string }
	e.call("POST", "/api/v1/maintenance-windows", e.token, body, 201, &out)
	return out.ID
}

func (e *env) alert(action, dedup string) (status, incident string) {
	e.t.Helper()
	var out struct {
		Status     string `json:"status"`
		IncidentID string `json:"incident_id"`
	}
	e.call("POST", "/api/v1/alerts", e.svcTok, map[string]any{"action": action, "dedup_key": dedup, "summary": "db down " + dedup, "severity": "critical"}, 202, &out)
	return out.Status, out.IncidentID
}

func (e *env) stateOf(id string) string { return e.incidentState(id) }

func (e *env) notifications(incident string) (n int) {
	e.t.Helper()
	ctx := context.Background()
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM notification WHERE incident_id = $1::uuid`, incident).Scan(&n)
	}); err != nil {
		e.t.Fatal(err)
	}
	return
}

func (e *env) timers(kind, subject string) (n int) {
	e.t.Helper()
	ctx := context.Background()
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM timer WHERE kind = $1 AND subject_id = $2::uuid`, kind, subject).Scan(&n)
	})
	return
}

func (e *env) endWindowNow(id string) {
	e.t.Helper()
	ctx := context.Background()
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE maintenance_window SET starts_at = now() - interval '2 hours', ends_at = now() - interval '1 second' WHERE id = $1::uuid`, id)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) hasEvent(incident, kind string) (found bool) {
	var d struct {
		Timeline []struct{ Kind string } `json:"timeline"`
	}
	e.call("GET", "/api/v1/incidents/"+incident, e.token, nil, 200, &d)
	for _, ev := range d.Timeline {
		if ev.Kind == kind {
			return true
		}
	}
	return false
}

func TestAlertDuringMaintenanceIsHeldDedupedAndNotPaged(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	e.window(nil)
	st, id := e.alert("trigger", "disk")
	if st != "held" || e.stateOf(id) != "maintenance" {
		t.Fatalf("%s %s", st, e.stateOf(id))
	}
	// The same alert joins the held incident instead of opening another.
	if st2, id2 := e.alert("trigger", "disk"); st2 != "deduped" || id2 != id {
		t.Fatalf("%s %s", st2, id2)
	}
	e.drain(tw)
	if n := e.notifications(id); n != 0 {
		t.Fatalf("%d notifications for a held incident", n)
	}
	if e.timers("escalate", id) != 0 || e.timers("maintenance_release", id) != 1 {
		t.Fatal("a held incident must have a release timer and no escalation")
	}
	if !e.hasEvent(id, "held") {
		t.Fatal("the hold is not on the timeline")
	}
	// Acknowledge from the alert source has nothing to acknowledge.
	if st3, _ := e.alert("acknowledge", "disk"); st3 != "ignored" || e.stateOf(id) != "maintenance" {
		t.Fatalf("%s %s", st3, e.stateOf(id))
	}
	// Another service is unaffected: only this service has a window. Use an alert with a fresh key on the org-wide check below.
}

func TestHeldIncidentStillOpenWhenWindowEndsIsPaged(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	w := e.window(nil)
	_, id := e.alert("trigger", "db")
	e.endWindowNow(w)
	e.fastForward("maintenance_release")
	e.drain(tw)
	if got := e.stateOf(id); got != "triggered" {
		t.Fatalf("a problem that outlived maintenance must page: state %s", got)
	}
	if !e.hasEvent(id, "maintenance_ended") {
		t.Fatal("promotion is not on the timeline")
	}
	e.drain(tw) // the first escalation step runs
	if n := e.notifications(id); n == 0 {
		t.Fatal("promoted but nobody was notified")
	}
}

func TestResolvedDuringMaintenanceNeverPagesAndLaterReleaseIsHarmless(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	w := e.window(nil)
	_, id := e.alert("trigger", "cache")
	if st, _ := e.alert("resolve", "cache"); st != "resolved" || e.stateOf(id) != "resolved" {
		t.Fatalf("%s %s", st, e.stateOf(id))
	}
	e.endWindowNow(w)
	e.fastForward("maintenance_release")
	e.drain(tw)
	if e.stateOf(id) != "resolved" || e.notifications(id) != 0 {
		t.Fatalf("state %s notifications %d", e.stateOf(id), e.notifications(id))
	}
}

func TestIncidentAlreadyOpenWhenWindowStartsIsUntouched(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	_, id := e.alert("trigger", "queue")
	e.drain(tw)
	before := e.notifications(id)
	if before == 0 {
		t.Fatal("setup: the incident should already have paged")
	}
	e.window(nil)
	if st, same := e.alert("trigger", "queue"); st != "deduped" || same != id {
		t.Fatalf("%s %s", st, same)
	}
	if got := e.stateOf(id); got != "triggered" {
		t.Fatalf("an incident that was already paging must not be pulled into maintenance: %s", got)
	}
	// A different problem that starts inside the window is held.
	if st, _ := e.alert("trigger", "other"); st != "held" {
		t.Fatalf("%s", st)
	}
}

func TestExtendingAWindowDefersReleaseAndShorteningOrCancellingReleasesNow(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	w := e.window(nil)
	_, id := e.alert("trigger", "ext")
	// Extend: the release timer fires at the old end, finds the window still open, and waits.
	e.call("PATCH", "/api/v1/maintenance-windows/"+w, e.token, map[string]any{"ends_at": time.Now().Add(3 * time.Hour).UTC().Format(time.RFC3339)}, 200, nil)
	e.fastForward("maintenance_release")
	e.drain(tw)
	if got := e.stateOf(id); got != "maintenance" {
		t.Fatalf("released while the window was still open: %s", got)
	}
	if e.timers("maintenance_release", id) != 1 {
		t.Fatal("the release timer must be re-armed, not lost")
	}
	// Cancel: pages now, without waiting for the end time.
	var out struct {
		Released int `json:"released_incidents"`
	}
	e.call("DELETE", "/api/v1/maintenance-windows/"+w, e.token, nil, 200, &out)
	if out.Released != 1 || e.stateOf(id) != "triggered" {
		t.Fatalf("released %d, state %s", out.Released, e.stateOf(id))
	}
	if e.timers("maintenance_release", id) != 0 {
		t.Fatal("stale release timer left behind")
	}
	e.call("DELETE", "/api/v1/maintenance-windows/"+w, e.token, nil, 404, nil)
}

func TestShorteningAWindowReleasesHeldIncidents(t *testing.T) {
	e := newEnv(t)
	w := e.window(nil)
	_, id := e.alert("trigger", "short")
	e.call("PATCH", "/api/v1/maintenance-windows/"+w, e.token, map[string]any{
		"starts_at": time.Now().Add(-3 * time.Hour).UTC().Format(time.RFC3339), "ends_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)}, 200, nil)
	if got := e.stateOf(id); got != "triggered" {
		t.Fatalf("%s", got)
	}
}

func TestOverlappingWindowsHoldUntilTheLastOneEnds(t *testing.T) {
	e := newEnv(t)
	tw := e.timerWorker()
	a := e.window(nil)
	e.window(map[string]any{"service_id": nil, // org-wide, ends later
		"ends_at": time.Now().Add(4 * time.Hour).UTC().Format(time.RFC3339)})
	_, id := e.alert("trigger", "overlap")
	e.endWindowNow(a)
	e.fastForward("maintenance_release")
	e.drain(tw)
	if got := e.stateOf(id); got != "maintenance" {
		t.Fatalf("one window ended but another still covers the service: %s", got)
	}
}

func TestRecurringWindowAndValidationAndPermissions(t *testing.T) {
	e := newEnv(t)
	// A daily window whose first occurrence is long past is active now if today's slot covers the present.
	now := time.Now().UTC()
	start := now.Add(-30*time.Minute).AddDate(0, 0, -5)
	e.window(map[string]any{"starts_at": start.Format(time.RFC3339), "ends_at": start.Add(2 * time.Hour).Format(time.RFC3339), "recurrence": "daily"})
	if st, _ := e.alert("trigger", "nightly"); st != "held" {
		t.Fatalf("a recurring window did not hold: %s", st)
	}
	var l struct {
		Windows []struct{ Status string } `json:"maintenance_windows"`
	}
	e.call("GET", "/api/v1/maintenance-windows", e.token, nil, 200, &l)
	active := 0
	for _, w := range l.Windows {
		if w.Status == "active" {
			active++
		}
	}
	if active == 0 {
		t.Fatalf("%+v", l)
	}
	bad := []map[string]any{
		{"name": "x", "starts_at": "2020-01-01T00:00:00Z", "ends_at": "2020-01-01T01:00:00Z"}, // already over
		{"name": "x", "starts_at": "2030-01-01T02:00:00Z", "ends_at": "2030-01-01T01:00:00Z"}, // ends before it starts
		{"name": "x", "starts_at": "2030-01-01T00:00:00Z", "ends_at": "2030-01-01T01:00:00Z", "recurrence": "hourly"},
		{"name": "x", "starts_at": "2030-01-01T00:00:00Z", "ends_at": "2030-01-01T01:00:00Z", "timezone": "Mars/Base"},
		{"name": "", "starts_at": "2030-01-01T00:00:00Z", "ends_at": "2030-01-01T01:00:00Z"},
	}
	for i, b := range bad {
		e.call("POST", "/api/v1/maintenance-windows", e.token, b, 400, nil)
		_ = i
	}
	_, tok := e.newResponder()
	e.call("POST", "/api/v1/maintenance-windows", tok, map[string]any{"name": "x", "starts_at": "2030-01-01T00:00:00Z", "ends_at": "2030-01-01T01:00:00Z"}, 403, nil)
	e.call("GET", "/api/v1/maintenance-windows", tok, nil, 200, nil) // anyone in the org can see them
}

func TestStatusPageShowsMaintenanceWithoutLeakingPrivateDetail(t *testing.T) {
	e := newEnv(t)
	srv, _ := newStatusServer(t, e, true)
	slug := strings.ToLower(strings.ReplaceAll(uniq("mp"), "_", "-"))
	var pg struct{ ID string }
	e.call("POST", "/api/v1/status-pages", e.token, map[string]any{"slug": slug, "title": "Acme Status", "published": true}, 201, &pg)
	e.call("POST", "/api/v1/status-pages/"+pg.ID+"/components", e.token, map[string]any{"service_id": e.svc, "display_name": "Website"}, 201, nil)
	e.window(map[string]any{"name": "PRIVATE-NAME migrate db-prod-7", "public_note": "Scheduled database upgrade"})
	e.alert("trigger", "st-maint") // held: must not make the page say outage

	_, body, _ := get(t, srv.URL+"/status/"+slug, "", nil)
	for _, want := range []string{"Under maintenance", "Scheduled database upgrade", "Planned maintenance"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in %s", want, body)
		}
	}
	for _, leak := range []string{"PRIVATE-NAME", "db-prod-7", "db down"} {
		if strings.Contains(body, leak) {
			t.Fatalf("leaked %q", leak)
		}
	}
	if strings.Contains(body, "Major outage") {
		t.Fatal("a held incident is planned work, not an outage")
	}
	_, js, _ := get(t, srv.URL+"/status/"+slug+"/json", "", nil)
	if !strings.Contains(js, `"maintenance"`) || strings.Contains(js, "PRIVATE-NAME") {
		t.Fatal(js)
	}
}
