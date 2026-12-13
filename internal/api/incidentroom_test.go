package api

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/slackroom"
)

// fakeSlack stands in for Slack. Failures are scripted per call kind.
type fakeSlack struct {
	mu       sync.Mutex
	channels map[string]string // name -> id
	posts    []slackPost
	creates  int
	failNext map[string][]error // "create", "post", "find" -> errors returned in order
	calls    map[string]int
	// lostCreate: the first create succeeds in Slack but the answer is lost.
	lostCreate bool
	// findEmpty: the channel list never shows the channel (for example one this app may not see).
	findEmpty bool
}

type slackPost struct{ Channel, Text string }

func newFakeSlack() *fakeSlack {
	return &fakeSlack{channels: map[string]string{}, failNext: map[string][]error{}, calls: map[string]int{}}
}

func (f *fakeSlack) fail(kind string, errs ...error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNext[kind] = append(f.failNext[kind], errs...)
}

func (f *fakeSlack) scripted(kind string) error {
	f.calls[kind]++
	if q := f.failNext[kind]; len(q) > 0 {
		f.failNext[kind] = q[1:]
		return q[0]
	}
	return nil
}

func (f *fakeSlack) CreateChannel(_ context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.scripted("create"); err != nil {
		return "", err
	}
	if _, ok := f.channels[name]; ok {
		return "", &slackroom.Error{Code: "name_taken"}
	}
	f.creates++
	id := fmt.Sprintf("C%03d", len(f.channels)+1)
	f.channels[name] = id
	if f.lostCreate {
		f.lostCreate = false
		return "", &slackroom.Error{Code: "network"}
	}
	return id, nil
}

func (f *fakeSlack) FindChannel(_ context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.scripted("find"); err != nil {
		return "", err
	}
	if f.findEmpty {
		return "", nil
	}
	return f.channels[name], nil
}

func (f *fakeSlack) PostMessage(_ context.Context, ch, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.scripted("post"); err != nil {
		return err
	}
	f.posts = append(f.posts, slackPost{ch, text})
	return nil
}

func (f *fakeSlack) SetTopic(_ context.Context, _, _ string) error { return nil }

func (f *fakeSlack) postsTo(ch string) (out []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.posts {
		if p.Channel == ch {
			out = append(out, p.Text)
		}
	}
	return
}

// roomEnv turns incident channels on for the test server and returns a timer worker that runs them.
func (e *env) roomEnv(api slackroom.API) (*fakeSlack, func()) {
	e.t.Helper()
	e.s.SlackRooms = true
	f, _ := api.(*fakeSlack)
	tw := e.timerWorker()
	tw.Handlers[slackroom.TimerKind] = slackroom.Handler(slackroom.Config{API: api, BaseURL: "https://od.test"})
	return f, func() { e.drain(tw) }
}

func (e *env) enableRoom(svc, urgency string) {
	e.t.Helper()
	body := map[string]any{"incident_room": true}
	if urgency != "" {
		body["incident_room_urgency"] = urgency
	}
	e.call("PATCH", "/api/v1/services/"+svc, e.token, body, 200, nil)
}

// page opens an incident through the native alert API.
func (e *env) page(tok, title, urgency string) string {
	e.t.Helper()
	var out struct {
		IncidentID string `json:"incident_id"`
	}
	e.call("POST", "/api/v1/alerts", tok, map[string]any{"action": "trigger", "dedup_key": uniq("k"), "summary": title, "severity": "critical", "urgency": urgency}, 202, &out)
	if out.IncidentID == "" {
		e.t.Fatal("no incident opened")
	}
	return out.IncidentID
}

type roomView struct {
	State   string `json:"state"`
	Channel string `json:"channel"`
	URL     string `json:"url"`
	Error   string `json:"error"`
}

func (e *env) roomOf(id string) *roomView {
	e.t.Helper()
	var v struct {
		Room *roomView `json:"room"`
	}
	e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, &v)
	return v.Room
}

func (e *env) timelineKinds(id string) (kinds []string) {
	e.t.Helper()
	var v struct {
		Timeline []struct{ Kind string } `json:"timeline"`
	}
	e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, &v)
	for _, t := range v.Timeline {
		kinds = append(kinds, t.Kind)
	}
	return
}

// pagingStarted: the incident's first escalation step is armed, or its notifications already exist.
func (e *env) pagingStarted(id string) bool {
	return e.count(`SELECT count(*) FROM timer WHERE kind = 'escalate' AND subject_id = $1::uuid`, id)+e.notifications(id) > 0
}

func (e *env) roomTimersDue() {
	e.t.Helper()
	e.fastForward(slackroom.TimerKind)
}

func TestAnIncidentGetsOneChannelWithTheLinksAndItsResolutionIsPostedThere(t *testing.T) {
	e := newEnv(t)
	f, run := e.roomEnv(newFakeSlack())
	e.call("PATCH", "/api/v1/services/"+e.svc, e.token, map[string]any{"runbook_url": "https://wiki.example/runbooks/db"}, 200, nil)
	e.enableRoom(e.svc, "")

	id := e.page(e.svcTok, "Checkout is down", "high")
	if r := e.roomOf(id); r == nil || r.State != "pending" || r.Channel != "" {
		t.Fatalf("queued, not yet made: %+v", r)
	}
	if !e.pagingStarted(id) {
		t.Fatal("paging did not start")
	}
	run()
	r := e.roomOf(id)
	if r == nil || r.State != "created" || !strings.HasPrefix(r.Channel, "inc-"+strings.ReplaceAll(id, "-", "")[:8]) || !strings.HasPrefix(r.URL, "https://slack.com/app_redirect?channel=C") {
		t.Fatalf("%+v", r)
	}
	ch := f.channels[r.Channel]
	intro := f.postsTo(ch)
	if len(intro) != 1 || !strings.Contains(intro[0], "Checkout is down") || !strings.Contains(intro[0], "https://od.test/app/incidents/detail/?id="+id) ||
		!strings.Contains(intro[0], "https://wiki.example/runbooks/db") || !strings.Contains(intro[0], "HIGH") {
		t.Fatalf("%q", intro)
	}
	if k := e.timelineKinds(id); !contains(k, "room_created") {
		t.Fatalf("timeline %v", k)
	}

	e.call("POST", "/api/v1/incidents/"+id+"/resolve", e.token, map[string]any{"note": "secret remediation detail"}, 200, nil)
	run()
	run()
	posts := f.postsTo(ch)
	if len(posts) != 2 || !strings.Contains(posts[1], "Resolved") || strings.Contains(posts[1], "secret remediation") {
		t.Fatalf("resolution goes to the same channel, once, without the note: %q", posts)
	}
	if f.creates != 1 {
		t.Fatalf("channels made: %d", f.creates)
	}
	// A late duplicate timer changes nothing: the room remembers what it has already said.
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `INSERT INTO timer (org_id, kind, subject_id, dedupe_key, due_at, max_attempts) VALUES ($1::uuid, 'incident_room', $2::uuid, 'late', now(), 5)`, e.org, id); err != nil {
			t.Fatal(err)
		}
	})
	run()
	if got := f.postsTo(ch); len(got) != 2 {
		t.Fatalf("a duplicate timer posted again: %q", got)
	}
}

func TestAFailedPostKeepsTheChannelAndCarriesOnFromThere(t *testing.T) {
	e := newEnv(t)
	f, run := e.roomEnv(newFakeSlack())
	e.enableRoom(e.svc, "")
	f.fail("post", &slackroom.Error{Code: "http_502"})
	id := e.page(e.svcTok, "post fails once", "high")
	run()
	r := e.roomOf(id)
	if r == nil || r.State != "created" || r.Channel == "" || r.Error == "" || len(f.posts) != 0 {
		t.Fatalf("the channel is made and kept while the post is retried: %+v", r)
	}
	e.roomTimersDue()
	run()
	if r := e.roomOf(id); r == nil || r.State != "created" || r.Error != "" || f.creates != 1 || len(f.posts) != 1 {
		t.Fatalf("%+v creates %d posts %d", r, f.creates, len(f.posts))
	}
}

func TestARateLimitIsWaitedOutForAsLongAsSlackSays(t *testing.T) {
	e := newEnv(t)
	f, run := e.roomEnv(newFakeSlack())
	e.enableRoom(e.svc, "")
	f.fail("create", &slackroom.Error{Code: "ratelimited", RetryAfter: 2 * time.Hour})
	e.page(e.svcTok, "rate limited", "high")
	run()
	if e.count(`SELECT count(*) FROM timer WHERE kind = 'incident_room' AND due_at > now() + interval '1 hour'`) != 1 || f.calls["create"] != 1 {
		t.Fatal("the retry was not pushed out by Retry-After")
	}
}

func TestANameThatIsTakenButCannotBeFoundFailsInsteadOfLooping(t *testing.T) {
	e := newEnv(t)
	f, run := e.roomEnv(newFakeSlack())
	e.enableRoom(e.svc, "")
	id := e.page(e.svcTok, "name taken", "high")
	slug := "web"
	f.channels[slackroom.ChannelName(id, slug)] = "C999"
	f.findEmpty = true
	run()
	if r := e.roomOf(id); r == nil || r.State != "failed" || !strings.Contains(r.Error, "name_taken") {
		t.Fatalf("%+v", r)
	}
}

func TestOnlyServicesThatOptInAndUrgenciesThatQualifyGetAChannel(t *testing.T) {
	e := newEnv(t)
	f, run := e.roomEnv(newFakeSlack())
	other, otherTok := e.newService(uniq("plain"))

	// Not opted in: nothing is queued at all.
	id := e.page(e.svcTok, "no opt in", "high")
	if e.roomOf(id) != nil || e.count(`SELECT count(*) FROM timer WHERE kind = 'incident_room'`) != 0 {
		t.Fatal("a room was queued for a service that did not opt in")
	}

	e.enableRoom(e.svc, "") // default: high urgency only
	low := e.page(e.svcTok, "low one", "low")
	if e.roomOf(low) != nil {
		t.Fatal("a low-urgency incident qualified on the default")
	}
	hi := e.page(e.svcTok, "high one", "high")
	if e.roomOf(hi) == nil {
		t.Fatal("a high-urgency incident did not qualify")
	}
	e.enableRoom(e.svc, "any")
	low2 := e.page(e.svcTok, "low two", "low")
	if e.roomOf(low2) == nil {
		t.Fatal("any urgency should qualify")
	}
	// Another service in the same organization did not opt in.
	if o := e.page(otherTok, "other service", "high"); e.roomOf(o) != nil {
		t.Fatal("a different service got a room")
	}
	_ = other
	run()
	if f.creates != 2 {
		t.Fatalf("channels: %d", f.creates)
	}
	// Opting out stops new rooms, and bad values are refused.
	e.call("PATCH", "/api/v1/services/"+e.svc, e.token, map[string]any{"incident_room": false}, 200, nil)
	if e.roomOf(e.page(e.svcTok, "after opt-out", "high")) != nil {
		t.Fatal("a room after opting out")
	}
	if body := e.call("PATCH", "/api/v1/services/"+e.svc, e.token, map[string]any{"incident_room_urgency": "medium"}, 400, nil); !strings.Contains(string(body), "incident_room_urgency") {
		t.Fatalf("%s", body)
	}
	if e.count(`SELECT count(*) FROM audit_log WHERE subject = $1::text AND action = 'service.incident_room'`, e.svc) < 3 {
		t.Fatal("opt-in changes were not audited")
	}
}

func TestOptingInNeedsASlackTokenAndAnAdministrator(t *testing.T) {
	e := newEnv(t)
	e.call("PATCH", "/api/v1/services/"+e.svc, e.token, map[string]any{"incident_room": true}, 409, nil)
	e.roomEnv(newFakeSlack())
	_, _, responder := e.newMember("responder")
	e.call("PATCH", "/api/v1/services/"+e.svc, responder, map[string]any{"incident_room": true}, 403, nil)
	e.enableRoom(e.svc, "any")
	var l struct {
		Services []struct {
			ID      string
			Room    bool   `json:"incident_room"`
			Urgency string `json:"incident_room_urgency"`
		}
		Available bool `json:"slack_rooms_available"`
	}
	e.call("GET", "/api/v1/services", e.token, nil, 200, &l)
	ok := false
	for _, s := range l.Services {
		if s.ID == e.svc {
			ok = s.Room && s.Urgency == "any"
		}
	}
	if !ok || !l.Available {
		t.Fatalf("%+v", l)
	}
}

func TestASlackOutageNeverDelaysPagingAndTheRoomCatchesUpWhenSlackReturns(t *testing.T) {
	e := newEnv(t)
	f, run := e.roomEnv(newFakeSlack())
	e.enableRoom(e.svc, "")
	f.fail("create", &slackroom.Error{Code: "network"}, &slackroom.Error{Code: "http_503"})

	id := e.page(e.svcTok, "Slack is down", "high")
	if !e.pagingStarted(id) {
		t.Fatal("paging waited for Slack")
	}
	for i := 0; i < 2; i++ {
		run()
		r := e.roomOf(id)
		if r == nil || r.State != "pending" || r.Error == "" {
			t.Fatalf("attempt %d: %+v", i, r)
		}
		e.roomTimersDue()
	}
	run()
	if r := e.roomOf(id); r == nil || r.State != "created" || r.Error != "" {
		t.Fatalf("after Slack returned: %+v", r)
	}
	if f.creates != 1 || len(f.posts) != 1 {
		t.Fatalf("creates %d posts %d", f.creates, len(f.posts))
	}
}

func TestAMissingPermissionFailsOnceAndVisiblyWithWhatToDo(t *testing.T) {
	e := newEnv(t)
	f, run := e.roomEnv(newFakeSlack())
	e.enableRoom(e.svc, "")
	f.fail("create", &slackroom.Error{Code: "missing_scope", Permanent: true})

	id := e.page(e.svcTok, "no scope", "high")
	if !e.pagingStarted(id) {
		t.Fatal("paging was affected")
	}
	run()
	r := e.roomOf(id)
	if r == nil || r.State != "failed" || !strings.Contains(r.Error, "missing_scope") || !strings.Contains(r.Error, "channels:manage") {
		t.Fatalf("%+v", r)
	}
	if f.calls["create"] != 1 {
		t.Fatalf("a permanent error was retried: %d", f.calls["create"])
	}
	if k := e.timelineKinds(id); !contains(k, "room_failed") {
		t.Fatalf("the failure is not on the timeline: %v", k)
	}

	// The administrator fixes the app and asks again; a viewer may not, and a healthy room cannot be retried.
	_, _, viewer := e.newMember("viewer")
	e.call("POST", "/api/v1/incidents/"+id+"/room/retry", viewer, nil, 403, nil)
	e.s.SlackRooms = false
	e.call("POST", "/api/v1/incidents/"+id+"/room/retry", e.token, nil, 409, nil) // no token on this server
	e.s.SlackRooms = true
	e.call("POST", "/api/v1/incidents/"+id+"/room/retry", e.token, nil, 202, nil)
	run()
	if r := e.roomOf(id); r == nil || r.State != "created" || r.Error != "" {
		t.Fatalf("after retry: %+v", r)
	}
	e.call("POST", "/api/v1/incidents/"+id+"/room/retry", e.token, nil, 409, nil)
	plain := e.page(e.svcTok, "x", "low")
	e.call("POST", "/api/v1/incidents/"+plain+"/room/retry", e.token, nil, 404, nil)
}

func TestARoomThatKeepsFailingGivesUpAfterSixTriesAndIsShownAsFailed(t *testing.T) {
	e := newEnv(t)
	f, run := e.roomEnv(newFakeSlack())
	e.enableRoom(e.svc, "")
	for i := 0; i < 10; i++ {
		f.fail("create", &slackroom.Error{Code: "http_500"})
	}
	id := e.page(e.svcTok, "always down", "high")
	for i := 0; i < 8; i++ {
		run()
		e.roomTimersDue()
	}
	if r := e.roomOf(id); r == nil || r.State != "failed" {
		t.Fatalf("%+v", r)
	}
	if f.calls["create"] != 6 {
		t.Fatalf("attempts: %d", f.calls["create"])
	}
	if e.count(`SELECT count(*) FROM timer WHERE kind = 'incident_room'`) != 0 {
		t.Fatal("a timer is left running for a failed room")
	}
}

func TestALostAnswerDoesNotMakeASecondChannelOrRepeatThePost(t *testing.T) {
	e := newEnv(t)
	f, run := e.roomEnv(newFakeSlack())
	e.enableRoom(e.svc, "")
	f.lostCreate = true // Slack makes the channel, the answer never arrives

	id := e.page(e.svcTok, "lost answer", "high")
	run()
	if r := e.roomOf(id); r == nil || r.State != "pending" {
		t.Fatalf("%+v", r)
	}
	e.roomTimersDue()
	run()
	r := e.roomOf(id)
	if r == nil || r.State != "created" || f.creates != 1 || len(f.channels) != 1 {
		t.Fatalf("%+v creates %d channels %d", r, f.creates, len(f.channels))
	}
	if got := f.postsTo(f.channels[r.Channel]); len(got) != 1 {
		t.Fatalf("posts: %q", got)
	}
}

func TestTwoWorkersRacingForTheSameRoomMakeOneChannelAndPostOnce(t *testing.T) {
	e := newEnv(t)
	f, _ := e.roomEnv(newFakeSlack())
	e.enableRoom(e.svc, "")
	id := e.page(e.svcTok, "race", "high")
	// A second timer for the same incident, as a retry or a resolution would add.
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `INSERT INTO timer (org_id, kind, subject_id, dedupe_key, due_at, max_attempts) VALUES ($1::uuid, 'incident_room', $2::uuid, 'dup', now(), 5)`, e.org, id); err != nil {
			t.Fatal(err)
		}
	})
	e.fastForward(slackroom.TimerKind)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tw := e.timerWorker()
			tw.ID = fmt.Sprintf("racer-%d", i)
			tw.Handlers[slackroom.TimerKind] = slackroom.Handler(slackroom.Config{API: f, BaseURL: "https://od.test"})
			_, _ = tw.RunOnce(context.Background())
		}()
	}
	wg.Wait()
	tw := e.timerWorker()
	tw.Handlers[slackroom.TimerKind] = slackroom.Handler(slackroom.Config{API: f, BaseURL: "https://od.test"})
	e.drain(tw)
	r := e.roomOf(id)
	if r == nil || r.State != "created" || f.creates != 1 || len(f.posts) != 1 {
		t.Fatalf("%+v creates %d posts %d", r, f.creates, len(f.posts))
	}
}

func TestAnIncidentResolvedBeforeItsRoomWasMadeNeverGetsOne(t *testing.T) {
	e := newEnv(t)
	f, run := e.roomEnv(newFakeSlack())
	e.enableRoom(e.svc, "")
	id := e.page(e.svcTok, "blip", "high")
	e.call("POST", "/api/v1/incidents/"+id+"/resolve", e.token, nil, 200, nil)
	run()
	if r := e.roomOf(id); r == nil || r.State != "skipped" || f.creates != 0 || len(f.posts) != 0 {
		t.Fatalf("%+v creates %d", r, f.creates)
	}
}

func TestIncidentTextIsEscapedAndTheChannelNameCarriesNothingFromTheAlert(t *testing.T) {
	e := newEnv(t)
	f, run := e.roomEnv(newFakeSlack())
	e.enableRoom(e.svc, "")
	id := e.page(e.svcTok, "<!channel> db & <http://evil|click> password=hunter2", "high")
	run()
	r := e.roomOf(id)
	if r == nil || r.State != "created" {
		t.Fatalf("%+v", r)
	}
	text := f.postsTo(f.channels[r.Channel])[0]
	if strings.Contains(text, "<!channel>") || strings.Contains(text, "<http://evil") || !strings.Contains(text, "&lt;!channel&gt; db &amp;") {
		t.Fatalf("markup was not escaped: %q", text)
	}
	if strings.Contains(r.Channel, "hunter2") || strings.Contains(r.Channel, "password") || strings.Contains(r.Channel, "channel") {
		t.Fatalf("alert text in the channel name: %s", r.Channel)
	}
}

func TestAFailingRoomQueueNeverFailsTheIncident(t *testing.T) {
	e := newEnv(t)
	e.roomEnv(newFakeSlack())
	e.enableRoom(e.svc, "")
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `ALTER TABLE incident_room ADD CONSTRAINT room_broken CHECK (false) NOT VALID`); err != nil {
			t.Fatal(err)
		}
	})
	t.Cleanup(func() {
		e.ownerExec(func(c *pgx.Conn) {
			_, _ = c.Exec(context.Background(), `ALTER TABLE incident_room DROP CONSTRAINT IF EXISTS room_broken`)
		})
	})
	id := e.page(e.svcTok, "the room table is broken", "high")
	if !e.pagingStarted(id) || e.incidentState(id) != "triggered" {
		t.Fatal("a fault in the room queue stopped the incident")
	}
	if e.roomOf(id) != nil {
		t.Fatal("a room appeared although its insert must have failed")
	}
}

func TestRoomsAreInvisibleToOtherOrganizations(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	e.roomEnv(newFakeSlack())
	e.enableRoom(e.svc, "")
	id := e.page(e.svcTok, "mine", "high")
	other.s.SlackRooms = true
	other.call("GET", "/api/v1/incidents/"+id, other.token, nil, 404, nil)
	other.call("POST", "/api/v1/incidents/"+id+"/room/retry", other.token, nil, 404, nil)
}
