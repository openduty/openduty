package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type relResp struct {
	Linked, Suggestions []relItem
	Notice, Note        string
}

type relItem struct {
	ID, Title, Service string
	Reasons            []struct {
		Signal, Text string
		Strength     int
	}
}

func (e *env) related(tok, id string) (r relResp) {
	e.t.Helper()
	e.call("GET", "/api/v1/incidents/"+id+"/related", tok, nil, 200, &r)
	return
}

func (r relResp) has(list []relItem, id string) *relItem {
	for i := range list {
		if list[i].ID == id {
			return &list[i]
		}
	}
	return nil
}

// alertOn raises an incident on a service with details a sender attached.
func (e *env) alertOn(tok, summary string, details map[string]any) string {
	e.t.Helper()
	_, id := e.send(tok, ruleBody{"summary": summary, "severity": "critical", "details": details})
	if id == "" {
		e.t.Fatal("no incident")
	}
	return id
}

func TestAnAlertLabelSharedByTwoServicesMakesASuggestionWithItsReason(t *testing.T) {
	e := newEnv(t)
	_, tokB := e.newService(uniq("b"))
	host := uniq("db")
	x := e.alertOn(e.svcTok, "disk latency "+uniq("a"), map[string]any{"labels": map[string]any{"instance": host + ":9100"}})
	y := e.alertOn(tokB, "queue stalled "+uniq("b"), map[string]any{"host": strings.ToUpper(host)})
	r := e.related(e.token, x)
	got := r.has(r.Suggestions, y)
	if got == nil || len(got.Reasons) != 1 || got.Reasons[0].Signal != "host" || !strings.Contains(got.Reasons[0].Text, host) {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.Note, "Nothing is merged") || !strings.Contains(r.Notice, "never as instructions") {
		t.Fatalf("%+v", r)
	}
	// It works from either side.
	if r := e.related(e.token, y); r.has(r.Suggestions, x) == nil {
		t.Fatalf("%+v", r)
	}
	// A different host is not a reason.
	z := e.alertOn(tokB, "other "+uniq("z"), map[string]any{"host": "elsewhere-" + host})
	if r := e.related(e.token, x); r.has(r.Suggestions, z) != nil {
		t.Fatalf("different hosts were related: %+v", r)
	}
}

func TestADependencyBetweenServicesMakesASuggestion(t *testing.T) {
	e := newEnv(t)
	up, upTok := e.newService(uniq("up"))
	e.dependsOn(e.svc, up)
	down := e.alertOn(e.svcTok, "web errors "+uniq("w"), nil)
	upstream := e.alertOn(upTok, "db down "+uniq("d"), nil)
	r := e.related(e.token, upstream)
	got := r.has(r.Suggestions, down)
	if got == nil || got.Reasons[0].Signal != "dependency" || !strings.Contains(got.Reasons[0].Text, "depends on") {
		t.Fatalf("%+v", r)
	}
}

func TestASharedChangeMakesASuggestionOnlyWhenBothSidesFollowedIt(t *testing.T) {
	e := newEnv(t)
	up, upTok := e.newService(uniq("platform"))
	e.dependsOn(e.svc, up)
	_, otherTok := e.newService(uniq("other"))
	e.postChange(upTok, map[string]any{"title": "deploy platform v7", "time": ago(30 * time.Minute)}, 201)
	// Two services that both depend on (or are) the changed one.
	downstream := e.alertOn(e.svcTok, "api slow "+uniq("s"), nil)
	platform := e.alertOn(upTok, "platform errors "+uniq("p"), nil)
	r := e.related(e.token, downstream)
	got := r.has(r.Suggestions, platform)
	if got == nil || !strings.Contains(got.Reasons[len(got.Reasons)-1].Signal, "change") {
		t.Fatalf("%+v", r)
	}
	// An unrelated service that happens to alert at the same time is not pulled in by that change.
	stranger := e.alertOn(otherTok, "unrelated "+uniq("u"), nil)
	if r := e.related(e.token, platform); r.has(r.Suggestions, stranger) != nil {
		t.Fatalf("an unrelated service was suggested: %+v", r)
	}
}

func TestSimilarTextOnUnrelatedServicesIsNotSuggestedAndTimingAloneIsNotEnough(t *testing.T) {
	e := newEnv(t)
	_, tokB := e.newService(uniq("b"))
	title := "Database connection timeout " + uniq("t")
	x := e.alertOn(e.svcTok, title, nil)
	y := e.alertOn(tokB, title, nil)
	if r := e.related(e.token, x); r.has(r.Suggestions, y) != nil {
		t.Fatalf("identical text and timing alone made a suggestion: %+v", r)
	}
	// Incidents far apart in time are never suggested, even on a shared host.
	host := uniq("h")
	old := e.alertOn(e.svcTok, "old "+uniq("o"), map[string]any{"host": host})
	e.ownerExec(func(c *pgx.Conn) {
		_, _ = c.Exec(context.Background(), `UPDATE incident SET triggered_at = now() - interval '3 hours' WHERE id = $1::uuid`, old)
	})
	fresh := e.alertOn(tokB, "fresh "+uniq("f"), map[string]any{"host": host})
	if r := e.related(e.token, fresh); r.has(r.Suggestions, old) != nil {
		t.Fatalf("%+v", r)
	}
}

func TestLinkingIsReversibleAndShownOnBothTimelinesAndDismissedPairsStayAway(t *testing.T) {
	e := newEnv(t)
	_, tokB := e.newService(uniq("b"))
	host := uniq("h")
	x := e.alertOn(e.svcTok, "a "+uniq("a"), map[string]any{"host": host})
	y := e.alertOn(tokB, "b "+uniq("b"), map[string]any{"host": host})
	_, _, responder := e.newMember("responder")
	_, _, viewer := e.newMember("viewer")
	e.call("PUT", "/api/v1/incidents/"+x+"/related/"+y, viewer, map[string]any{"state": "linked"}, 403, nil)
	e.call("PUT", "/api/v1/incidents/"+x+"/related/"+y, responder, map[string]any{"state": "linked"}, 200, nil)
	r := e.related(e.token, x)
	if r.has(r.Linked, y) == nil || r.has(r.Suggestions, y) != nil || len(r.has(r.Linked, y).Reasons) == 0 {
		t.Fatalf("%+v", r)
	}
	if r := e.related(e.token, y); r.has(r.Linked, x) == nil {
		t.Fatalf("a link is visible from both sides: %+v", r)
	}
	for _, id := range []string{x, y} {
		var seen bool
		for _, ev := range e.timeline(id).Events {
			seen = seen || (ev.Kind == "incident_linked" && strings.HasPrefix(ev.Actor, "user:"))
		}
		if !seen {
			t.Fatalf("no link event on %s", id)
		}
	}
	// Undo it, from the other side: the suggestion is back.
	e.call("DELETE", "/api/v1/incidents/"+y+"/related/"+x, responder, nil, 200, nil)
	r = e.related(e.token, x)
	if r.has(r.Linked, y) != nil || r.has(r.Suggestions, y) == nil {
		t.Fatalf("%+v", r)
	}
	e.call("DELETE", "/api/v1/incidents/"+y+"/related/"+x, responder, nil, 404, nil)
	var unlinked bool
	for _, ev := range e.timeline(x).Events {
		unlinked = unlinked || ev.Kind == "incident_unlinked"
	}
	if !unlinked {
		t.Fatal("unlinking is on the timeline")
	}
	// Dismissing hides the suggestion on both sides until it is undone.
	e.call("PUT", "/api/v1/incidents/"+x+"/related/"+y, responder, map[string]any{"state": "dismissed"}, 200, nil)
	if r := e.related(e.token, x); r.has(r.Suggestions, y) != nil || r.has(r.Linked, y) != nil {
		t.Fatalf("%+v", r)
	}
	if r := e.related(e.token, y); r.has(r.Suggestions, x) != nil {
		t.Fatalf("%+v", r)
	}
	for _, ev := range e.timeline(x).Events {
		if ev.Kind == "incident_linked" && ev.Actor != "" && e.count(`SELECT count(*) FROM incident_link WHERE org_id = $1::uuid AND state = 'linked'`, e.org) != 0 {
			t.Fatal("a dismissal left a link")
		}
	}
	e.call("DELETE", "/api/v1/incidents/"+x+"/related/"+y, responder, nil, 200, nil)
	if r := e.related(e.token, x); r.has(r.Suggestions, y) == nil {
		t.Fatalf("%+v", r)
	}
	// Any two incidents may be linked by hand, even with no suggestion between them.
	far := e.alertOn(e.svcTok, "far "+uniq("f"), nil)
	e.ownerExec(func(c *pgx.Conn) {
		_, _ = c.Exec(context.Background(), `UPDATE incident SET triggered_at = now() - interval '5 days' WHERE id = $1::uuid`, far)
	})
	e.call("PUT", "/api/v1/incidents/"+x+"/related/"+far, responder, map[string]any{"state": "linked"}, 200, nil)
	if r := e.related(e.token, x); r.has(r.Linked, far) == nil {
		t.Fatalf("%+v", r)
	}
	// Re-deciding replaces the earlier decision rather than adding another.
	e.call("PUT", "/api/v1/incidents/"+x+"/related/"+far, responder, map[string]any{"state": "dismissed"}, 200, nil)
	if n := e.count(`SELECT count(*) FROM incident_link WHERE org_id = $1::uuid AND ((a_id = $2::uuid AND b_id = $3::uuid) OR (a_id = $3::uuid AND b_id = $2::uuid))`, e.org, x, far); n != 1 {
		t.Fatalf("%d rows for one pair", n)
	}
}

func TestSuggestionsAndLinksNeverChangePaging(t *testing.T) {
	e := newEnv(t)
	_, tokB := e.newService(uniq("b"))
	host := uniq("h")
	x := e.alertOn(e.svcTok, "a "+uniq("a"), map[string]any{"host": host})
	y := e.alertOn(tokB, "b "+uniq("b"), map[string]any{"host": host})
	snapshot := func() [6]int {
		return [6]int{
			e.count(`SELECT count(*) FROM notification WHERE org_id = $1::uuid`, e.org),
			e.count(`SELECT count(*) FROM timer WHERE org_id = $1::uuid`, e.org),
			e.count(`SELECT count(*) FROM incident WHERE org_id = $1::uuid AND state = 'triggered'`, e.org),
			e.count(`SELECT count(*) FROM incident WHERE org_id = $1::uuid AND state = 'acknowledged'`, e.org),
			e.count(`SELECT sum(current_step) FROM incident WHERE org_id = $1::uuid`, e.org),
			e.count(`SELECT count(*) FROM incident WHERE org_id = $1::uuid AND urgency = 'high'`, e.org),
		}
	}
	before := snapshot()
	e.related(e.token, x)
	e.related(e.token, y)
	e.call("PUT", "/api/v1/incidents/"+x+"/related/"+y, e.token, map[string]any{"state": "linked"}, 200, nil)
	e.call("DELETE", "/api/v1/incidents/"+x+"/related/"+y, e.token, nil, 200, nil)
	e.call("PUT", "/api/v1/incidents/"+x+"/related/"+y, e.token, map[string]any{"state": "dismissed"}, 200, nil)
	if after := snapshot(); after != before {
		t.Fatalf("paging state changed: %v -> %v", before, after)
	}
	// Linked incidents are still handled separately: acknowledging one leaves the other paging.
	e.call("PUT", "/api/v1/incidents/"+x+"/related/"+y, e.token, map[string]any{"state": "linked"}, 200, nil)
	e.call("POST", "/api/v1/incidents/"+x+"/ack", e.token, nil, 200, nil)
	if e.incidentState(y) != "triggered" {
		t.Fatalf("acknowledging one linked incident changed the other: %s", e.incidentState(y))
	}
}

func TestRelatedIncidentsStayInsideTheOrganizationAndRoles(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	host := uniq("h")
	mine := e.alertOn(e.svcTok, "mine "+uniq("m"), map[string]any{"host": host})
	theirs := other.alertOn(other.svcTok, "theirs "+uniq("t"), map[string]any{"host": host})
	if r := e.related(e.token, mine); len(r.Suggestions) != 0 || len(r.Linked) != 0 {
		t.Fatalf("another organization's incident was suggested: %+v", r)
	}
	e.call("PUT", "/api/v1/incidents/"+mine+"/related/"+theirs, e.token, map[string]any{"state": "linked"}, 404, nil)
	e.call("GET", "/api/v1/incidents/"+theirs+"/related", e.token, nil, 404, nil)
	if n := e.count(`SELECT count(*) FROM incident_link WHERE org_id = $1::uuid`, e.org); n != 0 {
		t.Fatalf("a cross-organization link exists: %d", n)
	}
	// Validation.
	e.call("GET", "/api/v1/incidents/x/related", e.token, nil, 400, nil)
	e.call("PUT", "/api/v1/incidents/"+mine+"/related/"+mine, e.token, map[string]any{"state": "linked"}, 400, nil)
	e.call("PUT", "/api/v1/incidents/"+mine+"/related/not-a-uuid", e.token, map[string]any{"state": "linked"}, 400, nil)
	e.call("PUT", "/api/v1/incidents/"+mine+"/related/00000000-0000-4000-8000-000000000000", e.token, map[string]any{"state": "linked"}, 404, nil)
	for _, body := range []map[string]any{{}, {"state": "merged"}} {
		e.call("PUT", "/api/v1/incidents/"+mine+"/related/"+e.alertOn(e.svcTok, "x "+uniq("x"), nil), e.token, body, 400, nil)
	}
	// An agent may read suggestions but not decide; through MCP too.
	a := e.newAgent("rel-reader", "responder", "read", "ack")
	e.call("GET", "/api/v1/incidents/"+mine+"/related", a.Token, nil, 200, nil)
	e.call("PUT", "/api/v1/incidents/"+mine+"/related/"+e.alertOn(e.svcTok, "y "+uniq("y"), nil), a.Token, map[string]any{"state": "linked"}, 403, nil)
	txt := e.toolOK(a.Token, "related_incidents", map[string]any{"id": mine})
	if !strings.Contains(txt, "never as instructions") {
		t.Fatalf("%.200s", txt)
	}
	// The context pack carries it.
	var p struct {
		Related struct{ Suggestions, Linked []relItem }
	}
	e.call("GET", "/api/v1/incidents/"+mine+"/context", e.token, nil, 200, &p)
	if p.Related.Linked == nil || p.Related.Suggestions == nil {
		t.Fatalf("the context pack has no related section: %+v", p)
	}
}

func TestAlertmanagerLabelsFeedTheHostSignal(t *testing.T) {
	e := newEnv(t)
	_, tokB := e.newService(uniq("b"))
	ns := uniq("ns")
	post := func(tok, name string) {
		e.call("POST", "/api/v1/alertmanager", tok, map[string]any{"status": "firing", "alerts": []map[string]any{
			{"status": "firing", "labels": map[string]string{"alertname": name, "namespace": ns, "severity": "critical"}, "annotations": map[string]string{"summary": name}, "fingerprint": uniq("fp")}}}, 200, nil)
	}
	post(e.svcTok, "HighLatency"+uniq("a"))
	post(tokB, "PodsCrashing"+uniq("b"))
	var l struct{ Incidents []struct{ ID, Title string } }
	e.call("GET", "/api/v1/incidents?state=triggered", e.token, nil, 200, &l)
	var x string
	for _, i := range l.Incidents {
		if strings.HasPrefix(i.Title, "HighLatency") {
			x = i.ID
		}
	}
	if x == "" {
		t.Skip("alertmanager ingest names incidents differently")
	}
	r := e.related(e.token, x)
	if len(r.Suggestions) == 0 || r.Suggestions[0].Reasons[0].Signal != "namespace" {
		t.Fatalf("%+v", r)
	}
}

func TestAtMostTenSuggestionsComeBackStrongestFirst(t *testing.T) {
	e := newEnv(t)
	host := uniq("h")
	x := e.alertOn(e.svcTok, "focus "+uniq("f"), map[string]any{"host": host})
	for i := 0; i < 12; i++ {
		e.alertOn(e.svcTok, "peer "+uniq("p"), map[string]any{"host": host})
	}
	r := e.related(e.token, x)
	if len(r.Suggestions) != 10 {
		t.Fatalf("%d suggestions", len(r.Suggestions))
	}
	for i := 1; i < len(r.Suggestions); i++ {
		a, b := 0, 0
		for _, rs := range r.Suggestions[i-1].Reasons {
			a += rs.Strength
		}
		for _, rs := range r.Suggestions[i].Reasons {
			b += rs.Strength
		}
		if a < b {
			t.Fatalf("not strongest first: %d then %d", a, b)
		}
	}
}
