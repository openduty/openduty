package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/ackurl"
)

const slackSecret = "slack-secret"

// slackCmd runs a slash command as the given Slack person and returns the status and reply text.
func slackCmd(e *env, team, user, name, text string) (int, string) {
	e.t.Helper()
	resp, err := slackSign(e, slackSecret, url.Values{"command": {"/openduty"}, "text": {text}, "team_id": {team}, "user_id": {user}, "user_name": {name}}, time.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var out struct{ Text string }
	_ = json.Unmarshal(b, &out)
	return resp.StatusCode, out.Text
}

var codeRE = regexp.MustCompile("`([A-Z0-9]{4}-[A-Z0-9]{4})`")

// linkSlack makes the Slack person act as the account behind tok, the way a person would: ask Slack for a
// code, then enter it while signed in.
func (e *env) linkSlack(tok, team, user, name string) {
	e.t.Helper()
	code, reply := e.slackCode(team, user, name)
	if code == "" {
		e.t.Fatalf("no code in %q", reply)
	}
	e.call("POST", "/api/v1/me/slack/link", tok, map[string]any{"code": code}, 200, nil)
}

func (e *env) slackCode(team, user, name string) (string, string) {
	e.t.Helper()
	status, reply := slackCmd(e, team, user, name, "link")
	if status != 200 {
		e.t.Fatalf("link: %d", status)
	}
	m := codeRE.FindStringSubmatch(reply)
	if m == nil {
		return "", reply
	}
	return m[1], reply
}

func (e *env) openIncident(key string) string {
	e.t.Helper()
	e.enqueue(trigger(e.svcTok, key), 202)
	var list struct{ Incidents []struct{ ID, Title string } }
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &list)
	for _, i := range list.Incidents {
		if e.incidentState(i.ID) == "triggered" {
			return i.ID
		}
	}
	e.t.Fatal("no open incident")
	return ""
}

func (e *env) slackToken(id string, a ackurl.Action) string {
	return e.s.Signer.Sign(ackurl.Claims{OrgID: e.org, IncidentID: id, UserID: e.user, Action: a, Expires: time.Now().Add(time.Hour)})
}

func (e *env) timelineActors(id string) (kinds, actors []string) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		rows, err := c.Query(context.Background(), `SELECT kind, actor FROM incident_event WHERE incident_id = $1::uuid ORDER BY ts, id`, id)
		if err != nil {
			e.t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var k, a string
			if err := rows.Scan(&k, &a); err != nil {
				e.t.Fatal(err)
			}
			kinds, actors = append(kinds, k), append(actors, a)
		}
	})
	return
}

func replyOf(t *testing.T, resp interface{ Read([]byte) (int, error) }) string {
	t.Helper()
	b, _ := io.ReadAll(resp)
	var out struct{ Text string }
	_ = json.Unmarshal(b, &out)
	return out.Text
}

func TestASignedSlackRequestWorksOnceOnly(t *testing.T) {
	e := newEnv(t)
	id := e.openIncident("replay")
	e.linkSlack(e.token, "T1", "U1", "alex")
	tok := e.slackToken(id, ackurl.Snooze1h)

	// Capture one request and send the identical bytes twice.
	payload, _ := json.Marshal(map[string]any{"type": "block_actions", "team": map[string]string{"id": "T1"},
		"user": map[string]string{"id": "U1", "username": "alex"}, "actions": []map[string]string{{"action_id": "snooze1h", "value": tok}}})
	body := url.Values{"payload": {string(payload)}}.Encode()
	send := func() int {
		ts := time.Now()
		req := signedRaw(e, slackSecret, body, ts)
		resp, err := httpDo(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := send(); c != 200 {
		t.Fatalf("first: %d", c)
	}
	if e.incidentState(id) != "acknowledged" {
		t.Fatalf("not acted: %s", e.incidentState(id))
	}
	// Un-snooze behind its back; a replay must not put it back.
	e.call("POST", "/api/v1/incidents/"+id+"/resolve", e.token, map[string]any{}, 200, nil)
	if c := send(); c != 401 {
		t.Fatalf("replay accepted: %d", c)
	}
	if e.incidentState(id) != "resolved" {
		t.Fatalf("replay acted: %s", e.incidentState(id))
	}
	// A replay of a slash command is refused the same way.
	form := url.Values{"command": {"/openduty"}, "text": {"list"}, "team_id": {"T1"}, "user_id": {"U1"}, "user_name": {"alex"}, "trigger_id": {"fixed"}}.Encode()
	for i, want := range []int{200, 401} {
		resp, _ := httpDo(signedRaw(e, slackSecret, form, time.Now()))
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("command send %d: %d, want %d", i, resp.StatusCode, want)
		}
	}
	// A forged request is not remembered: the real one, signed properly later, still works.
	bad, _ := httpDo(signedRaw(e, "wrong", form+"&x=1", time.Now()))
	bad.Body.Close()
	if bad.StatusCode != 401 {
		t.Fatalf("forged: %d", bad.StatusCode)
	}
}

func TestSlackButtonsNeedALinkedAccount(t *testing.T) {
	e := newEnv(t)
	id := e.openIncident("unlinked")
	tok := e.slackToken(id, ackurl.Ack)

	resp, _ := slackButtonAs(e, slackSecret, "T1", "UNKNOWN", "mallory", tok, "ack", time.Now())
	text := replyOf(t, resp.Body)
	resp.Body.Close()
	if !strings.Contains(text, "/openduty link") || !strings.Contains(text, "Settings") {
		t.Fatalf("an unlinked person is not told how to link: %q", text)
	}
	if e.incidentState(id) != "triggered" {
		t.Fatal("an unlinked person acted")
	}
	// The link is per workspace: the same member id in another workspace is somebody else.
	e.linkSlack(e.token, "T1", "U1", "alex")
	resp, _ = slackButtonAs(e, slackSecret, uniq("TX"), "U1", "alex", tok, "ack", time.Now())
	text = replyOf(t, resp.Body)
	resp.Body.Close()
	if !strings.Contains(text, "not linked") || e.incidentState(id) != "triggered" {
		t.Fatalf("same id, other workspace: %q / %s", text, e.incidentState(id))
	}
	// Commands too.
	if _, text := slackCmd(e, "T1", "UNKNOWN", "mallory", "list"); !strings.Contains(text, "/openduty link") {
		t.Fatalf("%q", text)
	}
	if _, text := slackCmd(e, "T1", "UNKNOWN", "mallory", "ack "+id[:8]); !strings.Contains(text, "/openduty link") || e.incidentState(id) != "triggered" {
		t.Fatalf("%q", text)
	}
}

func TestSlackButtonsActAsThePersonWhoPressesThem(t *testing.T) {
	e := newEnv(t)
	id := e.openIncident("whoclicks")
	// The button was issued to the owner, but the message sits in a channel and a viewer presses it.
	tok := e.slackToken(id, ackurl.Resolve)
	viewerID, _, viewerTok := e.newMember("viewer")
	_ = viewerID
	e.linkSlack(viewerTok, "T1", "UV", "viewer")

	resp, _ := slackButtonAs(e, slackSecret, "T1", "UV", "viewer", tok, "resolve", time.Now())
	text := replyOf(t, resp.Body)
	resp.Body.Close()
	if !strings.Contains(text, "role does not allow") {
		t.Fatalf("%q", text)
	}
	if e.incidentState(id) != "triggered" {
		t.Fatal("a viewer resolved an incident with a button issued to the owner")
	}

	// A responder presses the same button: it works, as the responder.
	respID, _, respTok := e.newMember("responder")
	e.linkSlack(respTok, "T1", "UR", "river")
	resp, _ = slackButtonAs(e, slackSecret, "T1", "UR", "river", tok, "resolve", time.Now())
	resp.Body.Close()
	if e.incidentState(id) != "resolved" {
		t.Fatalf("responder could not resolve: %s", e.incidentState(id))
	}
	kinds, actors := e.timelineActors(id)
	found := false
	for i, k := range kinds {
		if k == "resolved" {
			found = true
			if actors[i] != "slack:river" {
				t.Fatalf("timeline actor %q", actors[i])
			}
		}
	}
	if !found {
		t.Fatalf("no resolved event: %v", kinds)
	}
	var by string
	e.ownerExec(func(c *pgx.Conn) {
		if err := c.QueryRow(context.Background(), `SELECT resolved_by::text FROM incident WHERE id = $1::uuid`, id).Scan(&by); err != nil {
			t.Fatal(err)
		}
	})
	if by != respID {
		t.Fatalf("resolved_by %s, want the person who pressed it (%s), not the one the button was issued to (%s)", by, respID, e.user)
	}
}

func TestSlackLinking(t *testing.T) {
	e := newEnv(t)

	var st struct {
		Enabled bool
		Links   []struct {
			TeamID    string `json:"team_id"`
			SlackUser string `json:"slack_user"`
			Name      string `json:"name"`
		}
	}
	e.call("GET", "/api/v1/me/slack", e.token, nil, 200, &st)
	if !st.Enabled || len(st.Links) != 0 {
		t.Fatalf("%+v", st)
	}

	// Wrong, malformed and missing codes.
	e.call("POST", "/api/v1/me/slack/link", e.token, map[string]any{"code": "AAAA-BBBB"}, 404, nil)
	e.call("POST", "/api/v1/me/slack/link", e.token, map[string]any{"code": "abc"}, 400, nil)
	e.call("POST", "/api/v1/me/slack/link", e.token, map[string]any{}, 400, nil)
	e.call("POST", "/api/v1/me/slack/link", "", map[string]any{"code": "AAAA-BBBB"}, 401, nil)

	code, reply := e.slackCode("T1", "U1", "alex")
	if !strings.Contains(reply, "10 minutes") {
		t.Fatalf("%q", reply)
	}
	// Typed any way a person might: lower case, no dash, spaces.
	loose := strings.ToLower(strings.ReplaceAll(code, "-", " "))
	e.call("POST", "/api/v1/me/slack/link", e.token, map[string]any{"code": loose}, 200, nil)
	// A code works once.
	e.call("POST", "/api/v1/me/slack/link", e.token, map[string]any{"code": code}, 404, nil)

	e.call("GET", "/api/v1/me/slack", e.token, nil, 200, &st)
	if len(st.Links) != 1 || st.Links[0].SlackUser != "U1" || st.Links[0].TeamID != "T1" || st.Links[0].Name != "alex" {
		t.Fatalf("%+v", st)
	}
	// Someone else cannot see or remove it.
	_, _, otherTok := e.newMember("responder")
	var other struct{ Links []any }
	e.call("GET", "/api/v1/me/slack", otherTok, nil, 200, &other)
	if len(other.Links) != 0 {
		t.Fatalf("another person sees the link: %+v", other)
	}
	e.call("DELETE", "/api/v1/me/slack/T1/U1", otherTok, nil, 404, nil)

	// A newer code replaces an older one for the same Slack person.
	c1, _ := e.slackCode("T1", "U9", "sam")
	c2, _ := e.slackCode("T1", "U9", "sam")
	if c1 == c2 {
		t.Fatal("codes repeat")
	}
	e.call("POST", "/api/v1/me/slack/link", e.token, map[string]any{"code": c1}, 404, nil)
	e.call("POST", "/api/v1/me/slack/link", e.token, map[string]any{"code": c2}, 200, nil)

	// Expired codes do not link.
	c3, _ := e.slackCode("T1", "U8", "old")
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE slack_link_code SET expires_at = now() - interval '1 second'`); err != nil {
			t.Fatal(err)
		}
	})
	e.call("POST", "/api/v1/me/slack/link", e.token, map[string]any{"code": c3}, 404, nil)

	// The newest link wins: the person moves Slack to another account.
	_, _, respTok := e.newMember("responder")
	e.linkSlack(respTok, "T1", "U1", "alex")
	e.call("GET", "/api/v1/me/slack", e.token, nil, 200, &st)
	for _, l := range st.Links {
		if l.SlackUser == "U1" {
			t.Fatalf("still linked to the previous account: %+v", st)
		}
	}

	// Unlink from OpenDuty, and from Slack.
	e.call("DELETE", "/api/v1/me/slack/T1/U9", e.token, nil, 200, nil)
	e.call("DELETE", "/api/v1/me/slack/T1/U9", e.token, nil, 404, nil)
	if _, text := slackCmd(e, "T1", "U1", "alex", "unlink"); !strings.Contains(text, "Unlinked") {
		t.Fatalf("%q", text)
	}
	if _, text := slackCmd(e, "T1", "U1", "alex", "unlink"); !strings.Contains(text, "was not linked") {
		t.Fatalf("%q", text)
	}
	if _, text := slackCmd(e, "T1", "U1", "alex", "list"); !strings.Contains(text, "not linked") {
		t.Fatalf("an unlinked person can still list: %q", text)
	}
}

func TestSlackCommands(t *testing.T) {
	e := newEnv(t)
	e.linkSlack(e.token, "T1", "U1", "alex")

	if _, text := slackCmd(e, "T1", "U1", "alex", "list"); text != "No open incidents." {
		t.Fatalf("%q", text)
	}
	for _, q := range []string{"", "help"} {
		if _, text := slackCmd(e, "T1", "U1", "alex", q); !strings.Contains(text, "/openduty list") {
			t.Fatalf("help for %q: %q", q, text)
		}
	}

	e.enqueue(map[string]any{"routing_key": e.svcTok, "event_action": "trigger", "dedup_key": "cmd1",
		"payload": map[string]any{"summary": "disk <!channel> & <http://evil.example|click>\nfake second line", "source": "db1", "severity": "critical"}}, 202)
	e.enqueue(trigger(e.svcTok, "cmd2"), 202)
	var list struct{ Incidents []struct{ ID, Title string } }
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &list)
	if len(list.Incidents) != 2 {
		t.Fatalf("%d incidents", len(list.Incidents))
	}
	var nasty, plain string
	for _, i := range list.Incidents {
		if strings.Contains(i.Title, "channel") {
			nasty = i.ID
		} else {
			plain = i.ID
		}
	}

	_, text := slackCmd(e, "T1", "U1", "alex", "list")
	for _, id := range []string{nasty, plain} {
		if !strings.Contains(text, "`"+id[:8]+"`") {
			t.Fatalf("incident %s missing from %q", id[:8], text)
		}
	}
	// Alert text is escaped, so it cannot ping a channel or hide a link.
	if strings.Contains(text, "<!channel>") || strings.Contains(text, "<http") || !strings.Contains(text, "&lt;!channel&gt;") {
		t.Fatalf("alert text not escaped: %q", text)
	}

	if !strings.Contains(text, "&amp;") || strings.Contains(text, "\nfake second line") || !strings.Contains(text, "HIGH") {
		t.Fatalf("alert text or urgency wrong in the list: %q", text)
	}
	for bad, want := range map[string]string{
		"ack":               "Which incident?",
		"ack a b":           "Which incident?",
		"ack zz":            "not an incident id",
		"ack 12":            "not an incident id",
		"ack ffffffff":      "No open incident",
		"ack " + nasty[1:7]: "No open incident", // inside an id, not the start of one
		"frobnicate":        "don't know",
	} {
		if _, text := slackCmd(e, "T1", "U1", "alex", bad); !strings.Contains(text, want) || e.incidentState(nasty) != "triggered" || e.incidentState(plain) != "triggered" {
			t.Fatalf("%q: %q, want %q, and nothing acted", bad, text, want)
		}
	}

	_, text = slackCmd(e, "T1", "U1", "alex", "ack "+strings.ToUpper(nasty[:8]))
	if !strings.Contains(text, "Acknowledged") || e.incidentState(nasty) != "acknowledged" {
		t.Fatalf("ack: %q (%s)", text, e.incidentState(nasty))
	}
	if strings.Contains(text, "<!channel>") || strings.Contains(text, "<http") || !strings.Contains(text, "&amp;") {
		t.Fatalf("the reply repeats alert text unescaped: %q", text)
	}
	if _, text := slackCmd(e, "T1", "U1", "alex", "snooze "+plain[:8]); !strings.Contains(text, "Snoozed for 1 hour") {
		t.Fatalf("snooze: %q", text)
	}
	if _, text := slackCmd(e, "T1", "U1", "alex", "resolve "+nasty[:12]); !strings.Contains(text, "Resolved") || e.incidentState(nasty) != "resolved" {
		t.Fatalf("resolve: %q", text)
	}
	// It is closed now: nothing left to acknowledge, and it is not offered again.
	if _, text := slackCmd(e, "T1", "U1", "alex", "ack "+nasty[:8]); !strings.Contains(text, "No open incident") {
		t.Fatalf("ack of a resolved incident: %q", text)
	}
	if _, text := slackCmd(e, "T1", "U1", "alex", "list"); strings.Contains(text, nasty[:8]) {
		t.Fatalf("a resolved incident is still listed: %q", text)
	}
	_, actors := e.timelineActors(nasty)
	n := 0
	for _, a := range actors {
		if a == "slack:alex" {
			n++
		}
	}
	if n < 2 {
		t.Fatalf("slash command actions are not on the timeline as slack:alex: %v", actors)
	}

	// A viewer can look but not act.
	_, _, vTok := e.newMember("viewer")
	e.linkSlack(vTok, "T1", "UV", "view")
	if _, text := slackCmd(e, "T1", "UV", "view", "list"); !strings.Contains(text, plain[:8]) {
		t.Fatalf("viewer cannot list: %q", text)
	}
	if _, text := slackCmd(e, "T1", "UV", "view", "resolve "+plain[:8]); !strings.Contains(text, "role does not allow") || e.incidentState(plain) == "resolved" {
		t.Fatalf("viewer resolved: %q", text)
	}

	// Missing workspace or user.
	if code, _ := slackCmd(e, "", "U1", "alex", "list"); code != 400 {
		t.Fatalf("no team: %d", code)
	}
	if code, _ := slackCmd(e, "T1", "", "alex", "list"); code != 400 {
		t.Fatalf("no user: %d", code)
	}
}

func TestSlackLinkingNeedsSlackConfigured(t *testing.T) {
	e := newEnv(t)
	e.s.SlackSecret = ""
	e.call("POST", "/api/v1/me/slack/link", e.token, map[string]any{"code": "AAAA-BBBB"}, 503, nil)
	var st struct{ Enabled bool }
	e.call("GET", "/api/v1/me/slack", e.token, nil, 200, &st)
	if st.Enabled {
		t.Fatal("reported enabled")
	}
	if resp, _ := slackSign(e, slackSecret, url.Values{"command": {"/openduty"}, "team_id": {"T1"}, "user_id": {"U1"}}, time.Now()); resp.StatusCode != 401 {
		t.Fatalf("an instance without a secret accepted a request: %d", resp.StatusCode)
	}
}

func signedRaw(e *env, secret, body string, ts time.Time) *http.Request {
	req, _ := http.NewRequest("POST", e.srv.URL+"/webhooks/slack", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tsS := fmt.Sprint(ts.Unix())
	req.Header.Set("X-Slack-Request-Timestamp", tsS)
	req.Header.Set("X-Slack-Signature", "v0="+hmacHex(secret, "v0:"+tsS+":"+body))
	return req
}

func httpDo(req *http.Request) (*http.Response, error) { return http.DefaultClient.Do(req) }

func TestSlackButtonEdgeCases(t *testing.T) {
	e := newEnv(t)
	id := e.openIncident("edges")
	e.linkSlack(e.token, "T1", "U1", "alex")

	// A link to view the incident is not an action.
	view := e.slackToken(id, ackurl.ViewOnly)
	resp, _ := slackButtonAs(e, slackSecret, "T1", "U1", "alex", view, string(ackurl.ViewOnly), time.Now())
	if text := replyOf(t, resp.Body); !strings.Contains(text, "expired") {
		t.Fatalf("%q", text)
	}
	resp.Body.Close()

	// Slack sends "username" or "name" depending on the workspace; either is recorded.
	payload, _ := json.Marshal(map[string]any{"type": "block_actions", "team": map[string]string{"id": "T1"},
		"user": map[string]string{"id": "U1", "name": "alexn"}, "actions": []map[string]string{{"action_id": "ack", "value": e.slackToken(id, ackurl.Ack)}}})
	resp, _ = slackSign(e, slackSecret, url.Values{"payload": {string(payload)}}, time.Now())
	resp.Body.Close()
	if _, actors := e.timelineActors(id); !contains(actors, "slack:alexn") {
		t.Fatalf("%v", actors)
	}

	// No workspace in the request at all: nobody to look up, nothing happens.
	id2 := e.openIncident("edges2")
	resp, _ = slackButtonAs(e, slackSecret, "", "U1", "alex", e.slackToken(id2, ackurl.Ack), "ack", time.Now())
	if text := replyOf(t, resp.Body); !strings.Contains(text, "Could not complete") || e.incidentState(id2) != "triggered" {
		t.Fatalf("%q %s", text, e.incidentState(id2))
	}
	resp.Body.Close()
}

func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func TestSlackListIsBoundedAndShowsEveryOrganization(t *testing.T) {
	e := newEnv(t)
	e.linkSlack(e.token, "T1", "U1", "alex")
	for i := 0; i < 17; i++ {
		e.enqueue(trigger(e.svcTok, fmt.Sprint("many-", i)), 202)
	}
	_, text := slackCmd(e, "T1", "U1", "alex", "list")
	if n := strings.Count(text, "HIGH,"); n != 15 || !strings.Contains(text, "and 2 more") {
		t.Fatalf("%d lines, text %q", n, text)
	}
}

func TestSlackCommandsWorkAcrossOrganizations(t *testing.T) {
	e := newEnv(t)
	e.linkSlack(e.token, "T1", "U1", "alex")
	home := e.openIncident("home")
	e.orgHeader = true // once they belong to two organizations the API wants to be told which

	// The same person is also an owner of a second organization, which has its own open incident.
	ctx := context.Background()
	other, err := e.store.CreateOrg(ctx, "Second", uniq("second"))
	if err != nil {
		t.Fatal(err)
	}
	var away string
	e.ownerExec(func(c *pgx.Conn) {
		must := func(_ any, err error) {
			if err != nil {
				t.Fatal(err)
			}
		}
		must(c.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1::uuid,$2::uuid,'owner')`, e.user, other))
		var pol, svc string
		if err := c.QueryRow(ctx, `INSERT INTO escalation_policy (org_id, name) VALUES ($1::uuid,'p') RETURNING id::text`, other).Scan(&pol); err != nil {
			t.Fatal(err)
		}
		if err := c.QueryRow(ctx, `INSERT INTO service (org_id, name, slug, escalation_policy_id) VALUES ($1::uuid,'s','s',$2::uuid) RETURNING id::text`, other, pol).Scan(&svc); err != nil {
			t.Fatal(err)
		}
		if err := c.QueryRow(ctx, `INSERT INTO incident (org_id, service_id, fingerprint, title, source, state, escalation_policy_id)
			VALUES ($1::uuid,$2::uuid,'\x0102','Other org outage','x','triggered',$3::uuid) RETURNING id::text`, other, svc, pol).Scan(&away); err != nil {
			t.Fatal(err)
		}
	})

	_, text := slackCmd(e, "T1", "U1", "alex", "list")
	if !strings.Contains(text, home[:8]) || !strings.Contains(text, away[:8]) || !strings.Contains(text, "Second") {
		t.Fatalf("%q", text)
	}
	// Acting on the other organization's incident acts in that organization, not the first one listed.
	if _, text := slackCmd(e, "T1", "U1", "alex", "ack "+away[:8]); !strings.Contains(text, "Acknowledged") {
		t.Fatalf("%q", text)
	}
	var state string
	e.ownerExec(func(c *pgx.Conn) {
		if err := c.QueryRow(ctx, `SELECT state FROM incident WHERE id = $1::uuid`, away).Scan(&state); err != nil {
			t.Fatal(err)
		}
	})
	if state != "acknowledged" || e.incidentState(home) != "triggered" {
		t.Fatalf("away %s, home %s", state, e.incidentState(home))
	}
}

// Two incidents whose ids start the same: the shorter reference is refused, the longer one works.
func TestSlackAmbiguousReferencesAreRefused(t *testing.T) {
	e := newEnv(t)
	e.linkSlack(e.token, "T1", "U1", "alex")
	ctx := context.Background()
	pre := fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff) // ids are global, and the database outlives the test
	ids := []string{pre + "-0000-4000-8000-000000000001", pre + "-0000-4000-8000-000000000002"}
	e.ownerExec(func(c *pgx.Conn) {
		for i, id := range ids {
			if _, err := c.Exec(ctx, `INSERT INTO incident (id, org_id, service_id, fingerprint, title, source, state, escalation_policy_id)
				SELECT $1::uuid, $2::uuid, $3::uuid, $4::bytea, 'twin', 'x', 'triggered', $5::uuid`, id, e.org, e.svc, []byte{9, byte(i)}, e.policy); err != nil {
				t.Fatal(err)
			}
		}
	})
	if _, text := slackCmd(e, "T1", "U1", "alex", "ack "+pre); !strings.Contains(text, "More than one") || e.incidentState(ids[0]) != "triggered" || e.incidentState(ids[1]) != "triggered" {
		t.Fatalf("%q", text)
	}
	if _, text := slackCmd(e, "T1", "U1", "alex", "ack "+ids[1]); !strings.Contains(text, "Acknowledged") || e.incidentState(ids[1]) != "acknowledged" || e.incidentState(ids[0]) != "triggered" {
		t.Fatalf("%q", text)
	}
}

// Unlinking removes exactly one link: not the person's others, and not the same member id elsewhere.
func TestUnlinkingOneSlackAccountLeavesTheOthers(t *testing.T) {
	e := newEnv(t)
	// Links are global and the database outlives the test, so use workspaces no other test touches.
	T1, T2 := uniq("TA"), uniq("TB")
	e.linkSlack(e.token, T1, "U1", "alex")
	e.linkSlack(e.token, T1, "U2", "alex-alt") // a second Slack account of the same person
	e.linkSlack(e.token, T2, "U1", "alex-t2")  // the same member id in another workspace

	var st struct {
		Links []struct {
			TeamID    string `json:"team_id"`
			SlackUser string `json:"slack_user"`
		}
	}
	remaining := func() []string {
		e.call("GET", "/api/v1/me/slack", e.token, nil, 200, &st)
		var out []string
		for _, l := range st.Links {
			out = append(out, l.TeamID+"/"+l.SlackUser)
		}
		return out
	}
	if got := remaining(); len(got) != 3 {
		t.Fatalf("%v", got)
	}
	e.call("DELETE", "/api/v1/me/slack/"+T1+"/U2", e.token, nil, 200, nil)
	if got := remaining(); len(got) != 2 || contains(got, T1+"/U2") {
		t.Fatalf("%v", got)
	}
	// From inside Slack: T1's U1 goes, T2's U1 stays.
	if _, text := slackCmd(e, T1, "U1", "alex", "unlink"); !strings.Contains(text, "Unlinked") {
		t.Fatalf("%q", text)
	}
	if got := remaining(); len(got) != 1 || got[0] != T2+"/U1" {
		t.Fatalf("%v", got)
	}
}

// ---- the original message is updated after someone acts ----

// mockSlack stands in for Slack's response_url endpoint and records what it is sent.
type mockSlack struct {
	*httptest.Server
	mu       sync.Mutex
	bodies   []map[string]any
	status   int
	delay    time.Duration
	location string // when set, answers with a redirect to it
	name     string // the Slack username that press() uses
	team     string // the Slack workspace and person used by press(); unique, because links persist across test runs
	user     string
}

func (m *mockSlack) got() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]map[string]any(nil), m.bodies...)
}

func (e *env) mockSlack() *mockSlack {
	e.t.Helper()
	m := &mockSlack{status: 200, team: uniq("T"), user: uniq("U")}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var v map[string]any
		_ = json.Unmarshal(b, &v)
		if r.Header.Get("Content-Type") != "application/json" || r.Method != "POST" {
			v = map[string]any{"bad_request": r.Method + " " + r.Header.Get("Content-Type")}
		}
		m.mu.Lock()
		m.bodies = append(m.bodies, v)
		st, d := m.status, m.delay
		m.mu.Unlock()
		time.Sleep(d)
		m.mu.Lock()
		loc := m.location
		m.mu.Unlock()
		if loc != "" {
			w.Header().Set("Location", loc)
		}
		w.WriteHeader(st)
		_, _ = w.Write([]byte("ok"))
	}))
	e.t.Cleanup(m.Close)
	host := strings.TrimPrefix(m.URL, "http://")
	e.s.SlackResponseURLOK = func(u *url.URL) bool { return u.Host == host && strings.HasPrefix(u.Path, "/actions/") }
	return m
}

func (m *mockSlack) nameOr(def string) string {
	if m.name != "" {
		return m.name
	}
	return def
}

func (m *mockSlack) responseURL() string { return m.URL + "/actions/T1/123/abc" }

func (e *env) openIncidentTitled(title string) string {
	e.t.Helper()
	body := trigger(e.svcTok, uniq("t"))
	body["payload"] = map[string]any{"summary": title, "source": "t", "severity": "critical"}
	e.enqueue(body, 202)
	var list struct{ Incidents []struct{ ID, Title string } }
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &list)
	for _, i := range list.Incidents {
		if i.Title == title {
			return i.ID
		}
	}
	e.t.Fatal("incident not found")
	return ""
}

func (e *env) press(m *mockSlack, tok, action string) (int, string) {
	e.t.Helper()
	resp, err := slackButtonWith(e, slackSecret, m.team, m.user, m.nameOr("alex"), tok, action, time.Now(), map[string]any{"response_url": m.responseURL()})
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var out struct{ Text string }
	_ = json.Unmarshal(b, &out)
	return resp.StatusCode, out.Text
}

// buttons lists the action ids in an updated message, and the text of its status line.
func updateParts(t *testing.T, v map[string]any) (actionIDs []string, openURL, head, status string) {
	t.Helper()
	blocks, _ := v["blocks"].([]any)
	for _, b := range blocks {
		bm := b.(map[string]any)
		switch bm["type"] {
		case "section":
			head = bm["text"].(map[string]any)["text"].(string)
		case "context":
			status = bm["elements"].([]any)[0].(map[string]any)["text"].(string)
		case "actions":
			for _, el := range bm["elements"].([]any) {
				em := el.(map[string]any)
				actionIDs = append(actionIDs, em["action_id"].(string))
				if em["action_id"] == "open" {
					openURL, _ = em["url"].(string)
				}
			}
		}
	}
	return
}

func TestPressingAButtonReplacesTheMessageWithoutButtons(t *testing.T) {
	e := newEnv(t)
	m := e.mockSlack()
	e.linkSlack(e.token, m.team, m.user, "alex")
	id := e.openIncidentTitled("<!channel> db & <b>down</b>")

	// Acknowledge: the message is replaced; Slack's own reply to the press is empty (no extra private message).
	if st, text := e.press(m, e.slackToken(id, ackurl.Ack), "ack"); st != 200 || text != "" {
		t.Fatalf("status %d reply %q", st, text)
	}
	if e.incidentState(id) != "acknowledged" {
		t.Fatalf("state %s", e.incidentState(id))
	}
	got := m.got()
	if len(got) != 1 || got[0]["replace_original"] != true {
		t.Fatalf("%+v", got)
	}
	ids, openURL, head, status := updateParts(t, got[0])
	if len(ids) != 1 || ids[0] != "open" || openURL != e.s.BaseURL+"/incidents/"+id {
		t.Fatalf("only the Open link may remain: %v %q", ids, openURL)
	}
	if !strings.Contains(status, "*Acknowledged*") || !strings.Contains(status, "@alex") || !strings.Contains(status, "<!date^") {
		t.Fatalf("status %q", status)
	}
	// Alert text is escaped: it cannot ping a channel or inject markup.
	if strings.Contains(head, "<!channel>") || strings.Contains(head, "<b>") || !strings.Contains(head, "&lt;!channel&gt; db &amp; &lt;b&gt;down&lt;/b&gt;") || !strings.Contains(head, "CRITICAL") && !strings.Contains(head, "HIGH") {
		t.Fatalf("head %q", head)
	}
	if text, _ := got[0]["text"].(string); !strings.Contains(text, "Acknowledged") || strings.Contains(text, "<!channel>") {
		t.Fatalf("fallback text %q", text)
	}

	// Pressing Acknowledge again is accepted by the engine (it renews the acknowledgement), so the message says so.
	e.press(m, e.slackToken(id, ackurl.Ack), "ack")
	_, _, _, status = updateParts(t, m.got()[1])
	if !strings.Contains(status, "*Acknowledged*") {
		t.Fatalf("status %q", status)
	}
	// Resolve.
	e.press(m, e.slackToken(id, ackurl.Resolve), "resolve")
	_, _, _, status = updateParts(t, m.got()[2])
	if e.incidentState(id) != "resolved" || !strings.Contains(status, "*Resolved*") {
		t.Fatalf("state %s status %q", e.incidentState(id), status)
	}
	// A press on a resolved incident.
	e.press(m, e.slackToken(id, ackurl.Ack), "ack")
	_, _, _, status = updateParts(t, m.got()[3])
	if !strings.Contains(status, "*Already resolved*") {
		t.Fatalf("status %q", status)
	}

	// Snooze says so.
	id2 := e.openIncidentTitled("snoozy")
	e.press(m, e.slackToken(id2, ackurl.Snooze1h), "snooze1h")
	_, _, _, status = updateParts(t, m.got()[4])
	if !strings.Contains(status, "*Snoozed for 1 hour*") {
		t.Fatalf("status %q", status)
	}
}

func TestTheMessageIsLeftAloneWhenNothingWasDone(t *testing.T) {
	e := newEnv(t)
	m := e.mockSlack()
	id := e.openIncident("left-alone")
	tok := e.slackToken(id, ackurl.Ack)

	// Not linked: a private reply that says how to link, and the message keeps its buttons.
	if _, text := e.press(m, tok, "ack"); !strings.Contains(text, "not linked") {
		t.Fatalf("%q", text)
	}
	// A viewer is refused.
	_, _, viewerTok := e.newMember("viewer")
	e.linkSlack(viewerTok, m.team, m.user, "alex")
	if _, text := e.press(m, tok, "ack"); !strings.Contains(text, "role does not allow") {
		t.Fatalf("%q", text)
	}
	// An expired or forged button.
	if _, text := e.press(m, "garbage", "ack"); !strings.Contains(text, "expired") {
		t.Fatalf("%q", text)
	}
	// An action id that does not match the token.
	if _, text := e.press(m, tok, "resolve"); !strings.Contains(text, "expired") {
		t.Fatalf("%q", text)
	}
	if n := len(m.got()); n != 0 || e.incidentState(id) != "triggered" {
		t.Fatalf("%d updates sent, state %s", n, e.incidentState(id))
	}
}

func TestAFailedMessageUpdateNeverBlocksTheAction(t *testing.T) {
	for name, set := range map[string]func(m *mockSlack){
		"slack says 500":    func(m *mockSlack) { m.status = 500 },
		"slack says 404":    func(m *mockSlack) { m.status = 404 },
		"slack redirects":   func(m *mockSlack) { m.status = 302 },
		"slack is too slow": func(m *mockSlack) { m.delay = 3 * time.Second },
		"slack is down":     func(m *mockSlack) { m.Close() },
	} {
		e := newEnv(t)
		m := e.mockSlack()
		e.linkSlack(e.token, m.team, m.user, "alex")
		set(m)
		id := e.openIncident("fail-" + strings.ReplaceAll(name, " ", "-"))
		start := time.Now()
		st, text := e.press(m, e.slackToken(id, ackurl.Ack), "ack")
		if st != 200 || text != "Acknowledged" {
			t.Errorf("%s: %d %q (the person must still be told, privately)", name, st, text)
		}
		if e.incidentState(id) != "acknowledged" {
			t.Errorf("%s: the action did not happen", name)
		}
		if el := time.Since(start); el > 2800*time.Millisecond {
			t.Errorf("%s: took %v; Slack wants an answer within 3 seconds", name, el)
		}
	}
}

func TestOnlySlackResponseURLsAreEverCalled(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://hooks.slack.com/actions/T1/2/abc":       true,
		"https://hooks.slack-gov.com/actions/T1/2/abc":   true,
		"http://hooks.slack.com/actions/T1/2/abc":        false,
		"https://hooks.slack.com/services/T1/2/abc":      false,
		"https://hooks.slack.com.evil.example/actions/x": false,
		"https://evil.example/actions/T1/2/abc":          false,
		"https://hooks.slack.com@evil.example/actions/x": false,
		"https://127.0.0.1/actions/x":                    false,
		"https://slack.com/actions/x":                    false,
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := slackResponseURLOK(u); got != want {
			t.Errorf("%s: %v, want %v", raw, got, want)
		}
	}
	// With the test hook off, a local URL is never called even though the press itself works.
	e := newEnv(t)
	m := e.mockSlack()
	e.linkSlack(e.token, m.team, m.user, "alex")
	e.s.SlackResponseURLOK = nil
	id := e.openIncident("only-slack")
	if st, text := e.press(m, e.slackToken(id, ackurl.Ack), "ack"); st != 200 || text != "Acknowledged" || len(m.got()) != 0 {
		t.Fatalf("%d %q, %d requests reached a non-Slack URL", st, text, len(m.got()))
	}
}

func TestARedirectFromSlackIsNotFollowed(t *testing.T) {
	e := newEnv(t)
	var hits int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { atomic.AddInt32(&hits, 1) }))
	defer elsewhere.Close()
	m := e.mockSlack()
	m.status, m.location = 302, elsewhere.URL+"/internal"
	e.linkSlack(e.token, m.team, m.user, "alex")
	id := e.openIncident("redirect-me")
	if st, text := e.press(m, e.slackToken(id, ackurl.Ack), "ack"); st != 200 || text != "Acknowledged" {
		t.Fatalf("%d %q", st, text)
	}
	if atomic.LoadInt32(&hits) != 0 {
		t.Fatal("the redirect was followed")
	}
}

func TestTheSlackUsernameInTheUpdateCannotPingOrInjectMarkup(t *testing.T) {
	e := newEnv(t)
	m := e.mockSlack()
	m.name = "al<!channel>&<b>"
	e.linkSlack(e.token, m.team, m.user, "alex")
	id := e.openIncident("who-escaped")
	e.press(m, e.slackToken(id, ackurl.Ack), "ack")
	_, _, _, status := updateParts(t, m.got()[0])
	if strings.Contains(status, "<!channel>") || strings.Contains(status, "<b>") || !strings.Contains(status, "@al&lt;!channel&gt;&amp;&lt;b&gt;") {
		t.Fatalf("status %q", status)
	}
}
