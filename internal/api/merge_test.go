package api

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

var ctxBG = context.Background()

// pair raises two incidents on two services, runs their first escalation step, and returns their ids.
func (e *env) pair() (a, b string) {
	e.t.Helper()
	_, tokB := e.newService(uniq("b"))
	a = e.alertOn(e.svcTok, "primary "+uniq("a"), nil)
	b = e.alertOn(tokB, "child "+uniq("b"), nil)
	e.drain(e.timerWorker())
	return
}

func (e *env) pages(id string) int {
	e.t.Helper()
	return e.count(`SELECT count(*) FROM incident_event WHERE org_id = $1::uuid AND incident_id = $2::uuid AND kind = 'escalated'`, e.org, id)
}

func (e *env) merge(tok, child, into string, want int) {
	e.t.Helper()
	e.call("PUT", "/api/v1/incidents/"+child+"/merge", tok, map[string]any{"into": into}, want, nil)
}

func (e *env) step() {
	e.t.Helper()
	e.fastForward("escalate")
	e.drain(e.timerWorker())
}

func (e *env) tl(id string) string {
	e.t.Helper()
	return string(e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, nil))
}

func TestAMergedIncidentStopsEscalatingWhileThePrimaryIsOpenAndResumesWhenItResolves(t *testing.T) {
	e := newEnv(t)
	a, b := e.pair()
	if e.pages(a) != 1 || e.pages(b) != 1 {
		t.Fatalf("first steps: %d %d", e.pages(a), e.pages(b))
	}
	e.merge(e.token, b, a, 200)
	e.step()
	if e.pages(a) != 2 {
		t.Fatalf("the primary must keep escalating: %d", e.pages(a))
	}
	if e.pages(b) != 1 {
		t.Fatalf("the merged incident escalated while its primary was open: %d", e.pages(b))
	}
	// Held, not lost: its timer is still there, and it is not resolved or acknowledged by the merge.
	if n := e.count(`SELECT count(*) FROM timer WHERE org_id = $1::uuid AND kind = 'escalate' AND subject_id = $2::uuid`, e.org, b); n == 0 {
		t.Fatal("the held step was dropped")
	}
	if e.incidentState(b) != "triggered" || e.incidentState(a) != "triggered" {
		t.Fatalf("states changed: %s %s", e.incidentState(a), e.incidentState(b))
	}
	if n := e.count(`SELECT count(*) FROM timer WHERE org_id = $1::uuid AND kind = 'escalate' AND subject_id = $2::uuid AND due_at < now() + interval '2 minutes'`, e.org, b); n != 1 {
		t.Fatalf("a held step must be looked at again within a minute or so: %d", n)
	}
	// Still held on a second sweep.
	e.step()
	if e.pages(b) != 1 {
		t.Fatalf("held step ran on a later sweep: %d", e.pages(b))
	}
	// The primary resolves: the child pages again without anyone doing anything.
	e.call("POST", "/api/v1/incidents/"+a+"/resolve", e.token, nil, 200, nil)
	e.drain(e.timerWorker())
	if e.pages(b) != 2 {
		t.Fatalf("the merged incident did not resume after the primary resolved: %d", e.pages(b))
	}
	if e.incidentState(b) != "triggered" {
		t.Fatalf("resolving the primary changed the child: %s", e.incidentState(b))
	}
	if n := e.count(`SELECT count(*) FROM incident_merge WHERE org_id = $1::uuid`, e.org); n != 0 {
		t.Fatalf("merge row left behind: %d", n)
	}
	for id, kinds := range map[string][]string{a: {"merge_received"}, b: {"merged_into", "merge_released"}} {
		tl := e.tl(id)
		for _, k := range kinds {
			if !strings.Contains(tl, `"`+k+`"`) {
				t.Errorf("%s timeline lacks %s: %.300s", id, k, tl)
			}
		}
	}
}

func TestUnmergingLetsTheIncidentEscalateAtOnceAndIsRecorded(t *testing.T) {
	e := newEnv(t)
	a, b := e.pair()
	e.merge(e.token, b, a, 200)
	e.step()
	if e.pages(b) != 1 {
		t.Fatal("held step ran")
	}
	e.call("DELETE", "/api/v1/incidents/"+b+"/merge", e.token, nil, 200, nil)
	e.drain(e.timerWorker())
	if e.pages(b) != 2 {
		t.Fatalf("unmerge did not release the held step: %d", e.pages(b))
	}
	e.call("DELETE", "/api/v1/incidents/"+b+"/merge", e.token, nil, 404, nil)
	if !strings.Contains(e.tl(b), `"unmerged"`) || !strings.Contains(e.tl(a), `"merge_removed"`) {
		t.Fatal("unmerge is not on both timelines")
	}
	// Merging again works: the earlier decision left nothing in the way.
	e.merge(e.token, b, a, 200)
}

func TestAMergeChangesNothingButTheHold(t *testing.T) {
	e := newEnv(t)
	a, b := e.pair()
	snap := func() [5]int {
		return [5]int{
			e.count(`SELECT count(*) FROM notification WHERE org_id = $1::uuid`, e.org),
			e.count(`SELECT count(*) FROM incident WHERE org_id = $1::uuid AND state = 'triggered'`, e.org),
			e.count(`SELECT count(*) FROM incident WHERE org_id = $1::uuid AND state <> 'triggered'`, e.org),
			e.count(`SELECT sum(current_step) FROM incident WHERE org_id = $1::uuid`, e.org),
			e.count(`SELECT count(*) FROM incident WHERE org_id = $1::uuid AND urgency = 'high'`, e.org),
		}
	}
	before := snap()
	e.merge(e.token, b, a, 200)
	if after := snap(); after != before {
		t.Fatalf("a merge changed more than the hold: %v -> %v", before, after)
	}
	// It also links them, so they show together.
	r := e.related(e.token, b)
	if len(r.Linked) != 1 || r.Linked[0].ID != a {
		t.Fatalf("%+v", r)
	}
	var m struct {
		MergedInto *relItem `json:"merged_into"`
		Merged     []relItem
	}
	e.call("GET", "/api/v1/incidents/"+b+"/related", e.token, nil, 200, &m)
	if m.MergedInto == nil || m.MergedInto.ID != a {
		t.Fatalf("%+v", m)
	}
	e.call("GET", "/api/v1/incidents/"+a+"/related", e.token, nil, 200, &m)
	if len(m.Merged) != 1 || m.Merged[0].ID != b {
		t.Fatalf("%+v", m)
	}
}

func TestAMergeIsRefusedWhenItCouldHideSomething(t *testing.T) {
	e := newEnv(t)
	a, b := e.pair()
	_, tokC := e.newService(uniq("c"))
	c := e.alertOn(tokC, "third "+uniq("c"), nil)
	e.merge(e.token, a, a, 409)
	// Lower urgency would be hidden behind...: a high-urgency child cannot go under a low-urgency primary.
	e.ownerExec(func(cn *pgx.Conn) {
		if _, err := cn.Exec(ctxBG, `UPDATE incident SET urgency = 'low' WHERE id = $1::uuid`, a); err != nil {
			t.Fatal(err)
		}
	})
	e.merge(e.token, b, a, 409)
	e.merge(e.token, a, b, 200) // the other way round never lowers urgency
	e.call("DELETE", "/api/v1/incidents/"+a+"/merge", e.token, nil, 200, nil)
	// A primary that is itself merged, and a child that has others merged into it, are refused: no chains.
	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(ctxBG, `UPDATE incident SET urgency = 'high' WHERE id = $1::uuid`, a)
	})
	e.merge(e.token, b, a, 200)
	e.merge(e.token, c, b, 409) // b is merged into a
	e.merge(e.token, a, c, 409) // a has b merged into it
	// Resolved incidents are not merged: nothing would be paging.
	e.call("POST", "/api/v1/incidents/"+c+"/resolve", e.token, nil, 200, nil)
	e.merge(e.token, c, a, 409)
	e.merge(e.token, a, c, 409)
	_, tokD := e.newService(uniq("d"))
	d := e.alertOn(tokD, "fourth "+uniq("d"), nil)
	e.call("POST", "/api/v1/incidents/"+a+"/resolve", e.token, nil, 200, nil)
	e.merge(e.token, d, a, 409)
	// Validation.
	e.call("PUT", "/api/v1/incidents/"+d+"/merge", e.token, map[string]any{}, 400, nil)
	e.call("PUT", "/api/v1/incidents/"+d+"/merge", e.token, map[string]any{"into": "nope"}, 400, nil)
	e.call("PUT", "/api/v1/incidents/x/merge", e.token, map[string]any{"into": d}, 400, nil)
	e.merge(e.token, d, "00000000-0000-4000-8000-000000000000", 404)
}

func TestMergeStaysInsideTheOrganizationAndRoles(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	a, b := e.pair()
	theirs := other.alertOn(other.svcTok, "theirs "+uniq("t"), nil)
	e.merge(e.token, b, theirs, 404)
	e.merge(e.token, theirs, a, 404)
	if n := e.count(`SELECT count(*) FROM incident_merge WHERE org_id = $1::uuid`, e.org); n != 0 {
		t.Fatalf("%d", n)
	}
	// Viewers and automation tokens cannot merge or unmerge; responders can.
	_, _, viewer := e.newMember("viewer")
	e.merge(viewer, b, a, 403)
	ag := e.newAgent("merger", "responder", "read", "ack", "note", "resolve")
	e.merge(ag.Token, b, a, 403)
	e.merge(e.token, b, a, 200)
	e.call("DELETE", "/api/v1/incidents/"+b+"/merge", viewer, nil, 403, nil)
	e.call("DELETE", "/api/v1/incidents/"+b+"/merge", ag.Token, nil, 403, nil)
	if n := e.count(`SELECT count(*) FROM incident_merge WHERE org_id = $1::uuid`, e.org); n != 1 {
		t.Fatalf("%d", n)
	}
}

func TestSayingNotRelatedOrUnlinkingEndsTheMerge(t *testing.T) {
	e := newEnv(t)
	a, b := e.pair()
	for _, undo := range []func(){
		func() { e.call("DELETE", "/api/v1/incidents/"+a+"/related/"+b, e.token, nil, 200, nil) },
		func() {
			e.call("PUT", "/api/v1/incidents/"+a+"/related/"+b, e.token, map[string]any{"state": "dismissed"}, 200, nil)
		},
	} {
		e.merge(e.token, b, a, 200)
		undo()
		if n := e.count(`SELECT count(*) FROM incident_merge WHERE org_id = $1::uuid`, e.org); n != 0 {
			t.Fatalf("the merge survived: %d", n)
		}
		e.ownerExec(func(cn *pgx.Conn) {
			_, _ = cn.Exec(ctxBG, `DELETE FROM incident_link WHERE org_id = $1::uuid`, e.org)
		})
	}
}

func TestAnAcknowledgedPrimaryStillCoversAndAResolvedChildLeavesNothingBehind(t *testing.T) {
	e := newEnv(t)
	a, b := e.pair()
	e.merge(e.token, b, a, 200)
	e.call("POST", "/api/v1/incidents/"+a+"/ack", e.token, nil, 200, nil)
	e.step()
	if e.pages(b) != 1 {
		t.Fatalf("the child paged under an acknowledged primary: %d", e.pages(b))
	}
	e.call("POST", "/api/v1/incidents/"+b+"/resolve", e.token, nil, 200, nil)
	if n := e.count(`SELECT count(*) FROM incident_merge WHERE org_id = $1::uuid`, e.org); n != 0 {
		t.Fatalf("%d", n)
	}
	if e.incidentState(a) != "acknowledged" {
		t.Fatalf("resolving the child touched the primary: %s", e.incidentState(a))
	}
}

func TestAHeldIncidentStillPagesOnceThePrimaryIsGoneEvenIfTheReleaseWasMissed(t *testing.T) {
	// The release normally pulls the step forward. If a step was already being processed when the primary
	// resolved, the hold is only a short recheck: once the primary is no longer open, the step runs.
	e := newEnv(t)
	a, b := e.pair()
	e.merge(e.token, b, a, 200)
	e.step()
	e.ownerExec(func(cn *pgx.Conn) { // the primary closes without going through the release
		if _, err := cn.Exec(ctxBG, `UPDATE incident SET state = 'resolved', resolved_at = now() WHERE id = $1::uuid`, a); err != nil {
			t.Fatal(err)
		}
	})
	e.step()
	if e.pages(b) != 2 {
		t.Fatalf("the child stayed held behind a primary that is not open: %d", e.pages(b))
	}
}
