package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/tenancy"
)

type shiftRow struct {
	UserID   string    `json:"user_id"`
	UserName string    `json:"user_name"`
	Start    time.Time `json:"starts_at"`
	End      time.Time `json:"ends_at"`
	Source   string    `json:"source"`
}

// rotation holds a two-person daily rotation: the owner and a responder alternate days.
type rotation struct {
	sched       string
	owner, resp string
	respTok     string
}

func (e *env) newRotation() rotation {
	e.t.Helper()
	resp, tok := e.newResponder()
	var sch struct{ ID string }
	e.call("POST", "/api/v1/schedules", e.token, ruleBody{"name": uniq("primary"), "timezone": "UTC"}, 201, &sch)
	anchor := time.Now().UTC().Truncate(time.Hour).Add(-30 * time.Hour)
	e.call("POST", "/api/v1/schedules/"+sch.ID+"/layers", e.token, ruleBody{"rotation_kind": "daily", "handoff_at": anchor.Format(time.RFC3339), "users": []string{e.user, resp}}, 201, nil)
	return rotation{sched: sch.ID, owner: e.user, resp: resp, respTok: tok}
}

func (e *env) shifts(sched string, days int) []shiftRow {
	e.t.Helper()
	var out struct{ Shifts []shiftRow }
	from := time.Now().UTC()
	e.call("GET", "/api/v1/schedules/"+sched+"/shifts?from="+from.Format(time.RFC3339)+"&to="+from.Add(time.Duration(days)*24*time.Hour).Format(time.RFC3339), e.token, nil, 200, &out)
	return out.Shifts
}

// window finds a stretch of `hours` inside a future shift of the user, starting at least lead from now.
func (e *env) shiftWindow(r rotation, user string, lead, hours time.Duration) (time.Time, time.Time) {
	e.t.Helper()
	for _, s := range e.shifts(r.sched, 10) {
		if s.UserID == user && s.Source == "layer" && s.Start.After(time.Now().Add(lead)) && s.End.Sub(s.Start) > hours+2*time.Hour {
			st := s.Start.Add(time.Hour)
			return st, st.Add(hours)
		}
	}
	e.t.Fatal("no suitable shift")
	return time.Time{}, time.Time{}
}

func (e *env) onCallAt(sched string, at time.Time) string {
	e.t.Helper()
	var out struct {
		User *struct{ ID string } `json:"user"`
	}
	e.call("GET", "/api/v1/oncall?schedule="+sched+"&at="+at.UTC().Format(time.RFC3339), e.token, nil, 200, &out)
	if out.User == nil {
		return ""
	}
	return out.User.ID
}

func rfc(t time.Time) string { return t.UTC().Format(time.RFC3339) }

type swapRow struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Direction string `json:"direction"`
	FromName  string `json:"from_name"`
	ToName    string `json:"to_name"`
	Schedule  string `json:"schedule"`
	Expired   bool   `json:"expired"`
}

func (e *env) swapsFor(tok string) []swapRow {
	e.t.Helper()
	var out struct{ Swaps []swapRow }
	e.call("GET", "/api/v1/swaps", tok, nil, 200, &out)
	return out.Swaps
}

func TestShiftsAreListedMergedAndRangeChecked(t *testing.T) {
	e := newEnv(t)
	r := e.newRotation()
	sh := e.shifts(r.sched, 6)
	if len(sh) < 4 {
		t.Fatalf("a daily rotation over six days has several shifts: %+v", sh)
	}
	for i, s := range sh {
		if s.UserName == "" || !s.End.After(s.Start) || s.Source != "layer" {
			t.Fatalf("shift %d: %+v", i, s)
		}
		if i > 0 && sh[i-1].UserID == s.UserID && !s.Start.After(sh[i-1].End) {
			t.Fatalf("contiguous shifts of one person must be joined: %+v %+v", sh[i-1], s)
		}
		if i > 0 && s.Start.Before(sh[i-1].Start) {
			t.Fatal("not in time order")
		}
	}
	base := "/api/v1/schedules/" + r.sched + "/shifts"
	e.call("GET", base+"?from=soon", e.token, nil, 400, nil)
	e.call("GET", base+"?to=later", e.token, nil, 400, nil)
	e.call("GET", base+"?from=2026-06-02T00:00:00Z&to=2026-06-01T00:00:00Z", e.token, nil, 400, nil)
	e.call("GET", base+"?from=2026-06-01T00:00:00Z&to=2026-09-02T00:00:01Z", e.token, nil, 400, nil)
	e.call("GET", base+"?from=2026-06-01T00:00:00Z&to=2026-09-01T00:00:00Z", e.token, nil, 200, nil)
	e.call("GET", "/api/v1/schedules/00000000-0000-0000-0000-000000000000/shifts", e.token, nil, 404, nil)
	e.call("GET", "/api/v1/schedules/nope/shifts", e.token, nil, 400, nil)
	e.call("GET", base, e.viewerToken(), nil, 200, nil)
	b := newEnv(t)
	b.call("GET", base, b.token, nil, 404, nil)
}

func TestOverridesApplyListAndRevert(t *testing.T) {
	e := newEnv(t)
	r := e.newRotation()
	st, en := e.shiftWindow(r, e.user, 2*time.Hour, 3*time.Hour)
	mid := st.Add(time.Hour)
	if e.onCallAt(r.sched, mid) != e.user {
		t.Fatal("precondition: the owner is on call in this window")
	}
	body := ruleBody{"user_id": r.resp, "starts_at": rfc(st), "ends_at": rfc(en)}
	e.call("POST", "/api/v1/schedules/"+r.sched+"/overrides", e.token, body, 201, nil)
	if got := e.onCallAt(r.sched, mid); got != r.resp {
		t.Fatalf("the override must take effect, got %q", got)
	}
	if got := e.onCallAt(r.sched, st.Add(-time.Minute)); got != e.user {
		t.Fatal("just before the override the rotation still applies")
	}
	if got := e.onCallAt(r.sched, en.Add(time.Minute)); got != e.user {
		t.Fatal("just after it the rotation applies again")
	}
	found := false
	for _, s := range e.shifts(r.sched, 10) {
		if s.Source == "override" && s.UserID == r.resp && s.Start.Equal(st) && s.End.Equal(en) {
			found = true
		}
	}
	if !found {
		t.Fatal("the shift list must show the override as its own entry")
	}

	var ov struct {
		Overrides []struct {
			ID       string    `json:"id"`
			UserName string    `json:"user_name"`
			Start    time.Time `json:"starts_at"`
		}
	}
	e.call("GET", "/api/v1/schedules/"+r.sched+"/overrides", e.token, nil, 200, &ov)
	if len(ov.Overrides) != 1 || ov.Overrides[0].UserName != "R" || !ov.Overrides[0].Start.Equal(st) {
		t.Fatalf("%+v", ov)
	}

	// Rules: members only, and not in the past.
	e.call("POST", "/api/v1/schedules/"+r.sched+"/overrides", e.token, ruleBody{"user_id": "00000000-0000-0000-0000-000000000000", "starts_at": rfc(st), "ends_at": rfc(en)}, 400, nil)
	b := newEnv(t)
	e.call("POST", "/api/v1/schedules/"+r.sched+"/overrides", e.token, ruleBody{"user_id": b.user, "starts_at": rfc(st), "ends_at": rfc(en)}, 400, nil)
	e.call("POST", "/api/v1/schedules/"+r.sched+"/overrides", e.token, ruleBody{"user_id": r.resp, "starts_at": rfc(time.Now().Add(-5 * time.Hour)), "ends_at": rfc(time.Now().Add(-time.Hour))}, 400, nil)
	e.call("POST", "/api/v1/schedules/"+r.sched+"/overrides", r.respTok, body, 403, nil)
	e.call("DELETE", "/api/v1/overrides/"+ov.Overrides[0].ID, r.respTok, nil, 403, nil)
	b.call("DELETE", "/api/v1/overrides/"+ov.Overrides[0].ID, b.token, nil, 404, nil)

	e.call("DELETE", "/api/v1/overrides/"+ov.Overrides[0].ID, e.token, nil, 200, nil)
	if got := e.onCallAt(r.sched, mid); got != e.user {
		t.Fatalf("deleting the override restores the rotation, got %q", got)
	}
	e.call("DELETE", "/api/v1/overrides/"+ov.Overrides[0].ID, e.token, nil, 404, nil)
	e.call("DELETE", "/api/v1/overrides/not-a-uuid", e.token, nil, 400, nil)
	e.call("GET", "/api/v1/schedules/"+r.sched+"/overrides", e.token, nil, 200, &ov)
	if len(ov.Overrides) != 0 {
		t.Fatal("deleted override still listed")
	}
}

func TestASwapChangesNothingUntilTheColleagueAccepts(t *testing.T) {
	e := newEnv(t)
	r := e.newRotation()
	st, en := e.shiftWindow(r, e.user, 2*time.Hour, 4*time.Hour)
	mid := st.Add(2 * time.Hour)
	var sw struct{ ID string }
	e.call("POST", "/api/v1/schedules/"+r.sched+"/swaps", e.token, ruleBody{"to_user_id": r.resp, "starts_at": rfc(st), "ends_at": rfc(en), "note": "dentist"}, 201, &sw)
	if e.onCallAt(r.sched, mid) != e.user {
		t.Fatal("a request alone must not move anyone")
	}
	out := e.swapsFor(e.token)
	in := e.swapsFor(r.respTok)
	if len(out) != 1 || out[0].Direction != "outgoing" || out[0].State != "pending" || out[0].ToName != "R" || out[0].FromName != "Owner" {
		t.Fatalf("sender sees: %+v", out)
	}
	if len(in) != 1 || in[0].Direction != "incoming" || in[0].ID != sw.ID {
		t.Fatalf("recipient sees: %+v", in)
	}
	if out[0].Schedule == "" {
		t.Fatal("the schedule name is shown")
	}

	// Neither a bystander nor the sender can accept; the id is not even confirmed to exist.
	other := e.viewerToken()
	e.call("POST", "/api/v1/swaps/"+sw.ID+"/accept", e.token, nil, 404, nil)
	e.call("POST", "/api/v1/swaps/"+sw.ID+"/decline", e.token, nil, 404, nil)
	e.call("POST", "/api/v1/swaps/"+sw.ID+"/accept", other, nil, 403, nil) // viewers cannot act at all
	e.call("POST", "/api/v1/swaps/"+sw.ID+"/cancel", r.respTok, nil, 404, nil)
	if len(e.swapsFor(other)) != 0 {
		t.Fatal("a bystander sees someone else's request")
	}

	e.call("POST", "/api/v1/swaps/"+sw.ID+"/accept", r.respTok, nil, 200, nil)
	if got := e.onCallAt(r.sched, mid); got != r.resp {
		t.Fatalf("after accepting, the colleague is on call, got %q", got)
	}
	if got := e.onCallAt(r.sched, st.Add(-time.Minute)); got != e.user {
		t.Fatal("only the swapped window moves")
	}
	if got := e.onCallAt(r.sched, en.Add(time.Minute)); got != e.user {
		t.Fatal("the rest of the shift stays")
	}
	if s := e.swapsFor(e.token); len(s) != 1 || s[0].State != "accepted" {
		t.Fatalf("%+v", s)
	}
	for _, act := range []string{"accept", "decline", "cancel"} {
		who := r.respTok
		if act == "cancel" {
			who = e.token
		}
		e.call("POST", "/api/v1/swaps/"+sw.ID+"/"+act, who, nil, 409, nil)
	}
}

func TestSwapsCanBeDeclinedAndCancelled(t *testing.T) {
	e := newEnv(t)
	r := e.newRotation()
	st, en := e.shiftWindow(r, e.user, 2*time.Hour, 2*time.Hour)
	mk := func() string {
		var sw struct{ ID string }
		e.call("POST", "/api/v1/schedules/"+r.sched+"/swaps", e.token, ruleBody{"to_user_id": r.resp, "starts_at": rfc(st), "ends_at": rfc(en)}, 201, &sw)
		return sw.ID
	}
	a := mk()
	e.call("POST", "/api/v1/swaps/"+a+"/decline", r.respTok, nil, 200, nil)
	b := mk()
	e.call("POST", "/api/v1/swaps/"+b+"/cancel", e.token, nil, 200, nil)
	if e.onCallAt(r.sched, st.Add(30*time.Minute)) != e.user {
		t.Fatal("declined and cancelled requests change nothing")
	}
	states := map[string]string{}
	for _, s := range e.swapsFor(e.token) {
		states[s.ID] = s.State
	}
	if states[a] != "declined" || states[b] != "cancelled" {
		t.Fatalf("%v", states)
	}
	// A declined request cannot be revived.
	e.call("POST", "/api/v1/swaps/"+a+"/accept", r.respTok, nil, 409, nil)
	e.call("POST", "/api/v1/swaps/00000000-0000-0000-0000-000000000000/accept", r.respTok, nil, 404, nil)
	e.call("POST", "/api/v1/swaps/not-a-uuid/accept", r.respTok, nil, 400, nil)
}

func TestSwapRequestsAreOnlyForTimeYouReallyHave(t *testing.T) {
	e := newEnv(t)
	r := e.newRotation()
	st, en := e.shiftWindow(r, e.user, 2*time.Hour, 2*time.Hour)
	url := "/api/v1/schedules/" + r.sched + "/swaps"
	refuse := func(why string, body ruleBody, tok string, want string) {
		t.Helper()
		if b := e.call("POST", url, tok, body, 400, nil); !strings.Contains(string(b), want) {
			t.Errorf("%s: want %q in %s", why, want, b)
		}
	}
	ok := func() ruleBody { return ruleBody{"to_user_id": r.resp, "starts_at": rfc(st), "ends_at": rfc(en)} }
	with := func(k string, v any) ruleBody { b := ok(); b[k] = v; return b }

	refuse("to yourself", with("to_user_id", e.user), e.token, "yourself")
	refuse("to a stranger", with("to_user_id", "00000000-0000-0000-0000-000000000000"), e.token, "not a member")
	other := newEnv(t)
	refuse("to someone in another org", with("to_user_id", other.user), e.token, "not a member")
	refuse("in the past", ruleBody{"to_user_id": r.resp, "starts_at": rfc(time.Now().Add(-time.Hour)), "ends_at": rfc(time.Now().Add(time.Hour))}, e.token, "future")
	refuse("reversed", ruleBody{"to_user_id": r.resp, "starts_at": rfc(en), "ends_at": rfc(st)}, e.token, "after starts_at")
	refuse("longer than 31 days", ruleBody{"to_user_id": r.resp, "starts_at": rfc(st), "ends_at": rfc(st.Add(32 * 24 * time.Hour))}, e.token, "31 days")
	refuse("note too long", with("note", strings.Repeat("x", 201)), e.token, "200")
	refuse("time that is somebody else's", ruleBody{"to_user_id": e.user, "starts_at": rfc(st), "ends_at": rfc(en)}, r.respTok, "not on call")
	refuse("more than your shift", ruleBody{"to_user_id": r.resp, "starts_at": rfc(st), "ends_at": rfc(st.Add(60 * time.Hour))}, e.token, "not on call")
	refuse("starting before your shift", ruleBody{"to_user_id": r.resp, "starts_at": rfc(st.Add(-3 * time.Hour)), "ends_at": rfc(en)}, e.token, "not on call")
	e.call("POST", url, e.token, ruleBody{"starts_at": rfc(st), "ends_at": rfc(en)}, 400, nil)
	e.call("POST", url, e.viewerToken(), ok(), 403, nil)
	e.call("POST", "/api/v1/schedules/00000000-0000-0000-0000-000000000000/swaps", e.token, ok(), 404, nil)
	other.call("POST", url, other.token, ruleBody{"to_user_id": r.resp, "starts_at": rfc(st), "ends_at": rfc(en)}, 404, nil)

	// Ten open requests at most.
	for i := 0; i < maxOpenSwaps; i++ {
		e.call("POST", url, e.token, ok(), 201, nil)
	}
	refuse("an eleventh open request", ok(), e.token, "10 open")
}

func TestAcceptingFailsIfTheShiftHasStartedOrChanged(t *testing.T) {
	e := newEnv(t)
	r := e.newRotation()
	st, en := e.shiftWindow(r, e.user, 3*time.Hour, 2*time.Hour)
	url := "/api/v1/schedules/" + r.sched + "/swaps"
	var late, changed struct{ ID string }
	e.call("POST", url, e.token, ruleBody{"to_user_id": r.resp, "starts_at": rfc(st), "ends_at": rfc(en)}, 201, &late)

	// The start time passes before the colleague answers.
	ctx := context.Background()
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE swap_request SET starts_at = now() - interval '1 minute' WHERE id = $1::uuid`, late.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if b := e.call("POST", "/api/v1/swaps/"+late.ID+"/accept", r.respTok, nil, 409, nil); !strings.Contains(string(b), "already started") {
		t.Fatalf("%s", b)
	}
	if s := e.swapsFor(r.respTok); len(s) != 1 || !s[0].Expired || s[0].State != "pending" {
		t.Fatalf("a pending request whose time has come is shown as expired: %+v", s)
	}
	e.call("POST", "/api/v1/swaps/"+late.ID+"/decline", r.respTok, nil, 200, nil) // it can still be put away

	// An administrator gives the same time to someone else first.
	e.call("POST", url, e.token, ruleBody{"to_user_id": r.resp, "starts_at": rfc(st), "ends_at": rfc(en)}, 201, &changed)
	e.call("POST", "/api/v1/schedules/"+r.sched+"/overrides", e.token, ruleBody{"user_id": r.resp, "starts_at": rfc(st.Add(-30 * time.Minute)), "ends_at": rfc(en.Add(30 * time.Minute))}, 201, nil)
	if b := e.call("POST", "/api/v1/swaps/"+changed.ID+"/accept", r.respTok, nil, 409, nil); !strings.Contains(string(b), "no longer on call") {
		t.Fatalf("%s", b)
	}
}

func TestSwapsAreTenantIsolated(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	r := a.newRotation()
	st, en := a.shiftWindow(r, a.user, 2*time.Hour, 2*time.Hour)
	var sw struct{ ID string }
	a.call("POST", "/api/v1/schedules/"+r.sched+"/swaps", a.token, ruleBody{"to_user_id": r.resp, "starts_at": rfc(st), "ends_at": rfc(en)}, 201, &sw)
	if len(b.swapsFor(b.token)) != 0 {
		t.Fatal("org B sees org A's swaps")
	}
	for _, act := range []string{"accept", "decline", "cancel"} {
		b.call("POST", "/api/v1/swaps/"+sw.ID+"/"+act, b.token, nil, 404, nil)
	}
	if got := a.swapsFor(a.token)[0].State; got != "pending" {
		t.Fatal(got)
	}
}

// The generator already joins one persons consecutive shifts, so the list shows a single block.
func TestOnePersonRotationShowsOneContinuousBlock(t *testing.T) {
	e := newEnv(t)
	var sch struct{ ID string }
	e.call("POST", "/api/v1/schedules", e.token, ruleBody{"name": uniq("solo"), "timezone": "UTC"}, 201, &sch)
	anchor := time.Now().UTC().Truncate(time.Hour).Add(-30 * time.Hour)
	e.call("POST", "/api/v1/schedules/"+sch.ID+"/layers", e.token, ruleBody{"rotation_kind": "daily", "handoff_at": anchor.Format(time.RFC3339), "users": []string{e.user}}, 201, nil)
	if got := e.shifts(sch.ID, 3); len(got) != 1 || got[0].UserID != e.user {
		t.Fatalf("the same person on call day after day is one block, got %d rows: %+v", len(got), got)
	}
}

func TestEndedOverridesAreNotListed(t *testing.T) {
	e := newEnv(t)
	r := e.newRotation()
	e.ownerExec(func(c *pgx.Conn) {
		ctx := context.Background()
		if _, err := c.Exec(ctx, `INSERT INTO override (org_id, schedule_id, user_id, starts_at_utc, ends_at_utc) VALUES ($1::uuid,$2::uuid,$3::uuid, now() - interval '3 hours', now() - interval '1 hour')`, e.org, r.sched, r.resp); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Exec(ctx, `INSERT INTO override (org_id, schedule_id, user_id, starts_at_utc, ends_at_utc) VALUES ($1::uuid,$2::uuid,$3::uuid, now() + interval '1 hour', now() + interval '2 hours')`, e.org, r.sched, r.resp); err != nil {
			t.Fatal(err)
		}
	})
	var ov struct{ Overrides []struct{ ID string } }
	e.call("GET", "/api/v1/schedules/"+r.sched+"/overrides", e.token, nil, 200, &ov)
	if len(ov.Overrides) != 1 {
		t.Fatalf("only the override that has not ended is listed: %d", len(ov.Overrides))
	}
}
