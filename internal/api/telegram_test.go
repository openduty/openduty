package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/ackurl"
)

const tgSecret = "tg-secret"

// tgPost sends one update to the Telegram webhook and returns the status and the reply body.
func (e *env) tgPost(secret string, update map[string]any) (int, map[string]any) {
	e.t.Helper()
	b, _ := json.Marshal(update)
	req, _ := http.NewRequest("POST", e.srv.URL+"/webhooks/telegram", bytes.NewReader(b))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// tgSay is a person sending the bot a message. chatType "private" is a one-to-one chat with the bot.
func (e *env) tgSay(tgID int64, username, chatType, text string) map[string]any {
	e.t.Helper()
	chat := tgID
	if chatType != "private" {
		chat = -1000000 - tgID%1000
	}
	_, out := e.tgPost(tgSecret, map[string]any{"message": map[string]any{
		"chat": map[string]any{"id": chat, "type": chatType}, "from": map[string]any{"id": tgID, "username": username}, "text": text}})
	return out
}

// tgPress is a person pressing a button.
func (e *env) tgPress(tgID int64, username, data string) map[string]any {
	e.t.Helper()
	_, out := e.tgPost(tgSecret, map[string]any{"callback_query": map[string]any{"id": "cq", "from": map[string]any{"id": tgID, "username": username}, "data": data}})
	return out
}

var tgCodeRE = regexp.MustCompile(`code is ([A-Z0-9]{4}-[A-Z0-9]{4})`)

func (e *env) tgCode(tgID int64, username string) string {
	e.t.Helper()
	out := e.tgSay(tgID, username, "private", "/link")
	m := tgCodeRE.FindStringSubmatch(str(out["text"]))
	if m == nil {
		e.t.Fatalf("no code in %v", out)
	}
	return m[1]
}

func (e *env) linkTelegram(tok string, tgID int64, username string) {
	e.t.Helper()
	e.call("POST", "/api/v1/me/telegram/link", tok, map[string]any{"code": e.tgCode(tgID, username)}, 200, nil)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func str(v any) string { s, _ := v.(string); return s }

func TestTelegramButtonsNeedALinkedAccount(t *testing.T) {
	e := newEnv(t)
	id := e.openIncident(uniq("tg"))
	tag := e.s.Signer.ShortSign(id, ackurl.Ack)
	tgID := uniqN()

	if code, _ := e.tgPost("wrong", map[string]any{"callback_query": map[string]any{"id": "x", "from": map[string]any{"id": 1}, "data": tag}}); code != 401 {
		t.Fatalf("wrong secret: %d", code)
	}
	if out := e.tgPress(tgID, "ann", tag[:len(tag)-2]+"zz"); out["text"] != "Invalid button" {
		t.Fatalf("forged tag: %v", out)
	}
	// Anyone who can see the message can press the button, and nothing happens: they are told how to link, as a
	// pop-up they have to read.
	out := e.tgPress(tgID, "ann", tag)
	if out["method"] != "answerCallbackQuery" || out["show_alert"] != true || !strings.Contains(str(out["text"]), "/link") || e.incidentState(id) != "triggered" {
		t.Fatalf("%v state=%s", out, e.incidentState(id))
	}
	// An unknown incident.
	if out := e.tgPress(tgID, "ann", e.s.Signer.ShortSign("00000000-0000-0000-0000-000000000000", ackurl.Ack)); out["text"] != "Incident not found" {
		t.Fatalf("%v", out)
	}
}

func TestTelegramButtonsActAsTheMemberWhoPressesThemAndRespectTheirRole(t *testing.T) {
	e := newEnv(t)
	id := e.openIncident(uniq("tgrole"))
	tag := e.s.Signer.ShortSign(id, ackurl.Ack)

	// A viewer who has linked is refused, whoever the message was sent to.
	viewerID, _, viewerTok := e.newMember("viewer")
	_ = viewerID
	vTG := uniqN()
	e.linkTelegram(viewerTok, vTG, "vera")
	out := e.tgPress(vTG, "vera", tag)
	if !strings.Contains(str(out["text"]), "role does not allow") || out["show_alert"] != true || e.incidentState(id) != "triggered" {
		t.Fatalf("%v state=%s", out, e.incidentState(id))
	}

	// A responder who has linked acts, and the incident records them, not the chat.
	rID, _, rTok := e.newMember("responder")
	rTG := uniqN()
	e.linkTelegram(rTok, rTG, "rita")
	out = e.tgPress(rTG, "rita", tag)
	if out["text"] != "Acknowledged" || out["show_alert"] != false || e.incidentState(id) != "acknowledged" {
		t.Fatalf("%v state=%s", out, e.incidentState(id))
	}
	kinds, actors := e.timelineActors(id)
	found := false
	for i, k := range kinds {
		if k == "acknowledged" && actors[i] == "telegram:rita" {
			found = true
		}
	}
	if !found {
		t.Fatalf("timeline: %v %v", kinds, actors)
	}
	var by string
	e.ownerExec(func(c *pgx.Conn) {
		if err := c.QueryRow(context.Background(), `SELECT acked_by::text FROM incident WHERE id = $1::uuid`, id).Scan(&by); err != nil {
			t.Fatal(err)
		}
	})
	if by != rID {
		t.Fatalf("acked_by %s, want the linked member %s", by, rID)
	}
	// The audit log attributes it too.
	var l struct {
		Entries []struct{ Actor, Action, Subject string }
	}
	e.call("GET", "/api/v1/audit", e.token, nil, 200, &l)
	audited := false
	for _, a := range l.Entries {
		if a.Actor == "telegram:rita" && a.Action == "incident.ack" && a.Subject == id {
			audited = true
		}
	}
	if !audited {
		t.Fatalf("no audit entry for the press: %+v", l.Entries)
	}

	// Someone with no username is shown by id, never by display name.
	id2 := e.openIncident(uniq("tgnoname"))
	nTG := uniqN()
	e.linkTelegram(e.token, nTG, "")
	e.tgPress(nTG, "", e.s.Signer.ShortSign(id2, ackurl.Ack))
	_, actors = e.timelineActors(id2)
	if !contains(actors, "telegram:"+itoa(nTG)) {
		t.Fatalf("actors %v", actors)
	}
}

func TestATelegramLinkOnlyActsInOrganizationsTheAccountBelongsTo(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	idB := b.openIncident(uniq("other-org"))
	tg := uniqN()
	a.linkTelegram(a.token, tg, "alex") // alex is an owner of org A only
	out := a.tgPress(tg, "alex", a.s.Signer.ShortSign(idB, ackurl.Ack))
	if !strings.Contains(str(out["text"]), "role does not allow") || b.incidentState(idB) != "triggered" {
		t.Fatalf("%v state=%s", out, b.incidentState(idB))
	}
}

func TestTelegramLinking(t *testing.T) {
	e := newEnv(t)
	tg := uniqN()

	// A group chat never gets a code: everyone in it would see it.
	out := e.tgSay(tg, "ann", "group", "/link")
	if out["method"] != "sendMessage" || strings.Contains(str(out["text"]), "code is") || !strings.Contains(str(out["text"]), "private chat") {
		t.Fatalf("%v", out)
	}
	out = e.tgSay(tg, "ann", "supergroup", "/link@OpenDutyBot")
	if strings.Contains(str(out["text"]), "code is") {
		t.Fatalf("%v", out)
	}
	// Each half of "private chat" is checked on its own: a group whose id happens to equal the person's, and a
	// private-typed chat that is not the person's own.
	for _, chat := range []map[string]any{{"id": tg, "type": "group"}, {"id": tg + 1, "type": "private"}} {
		_, out := e.tgPost(tgSecret, map[string]any{"message": map[string]any{"chat": chat, "from": map[string]any{"id": tg, "username": "ann"}, "text": "/link"}})
		if strings.Contains(str(out["text"]), "code is") {
			t.Fatalf("%v gave out a code: %v", chat, out)
		}
	}
	// A private chat does, including when the command carries the bot's name.
	out = e.tgSay(tg, "ann", "private", "/link@OpenDutyBot")
	if m := tgCodeRE.FindStringSubmatch(str(out["text"])); m == nil || out["chat_id"] != float64(tg) || !strings.Contains(str(out["text"]), "10 minutes") {
		t.Fatalf("%v", out)
	}

	// Wrong, malformed and expired codes do nothing.
	e.call("POST", "/api/v1/me/telegram/link", e.token, map[string]any{"code": "AAAA-BBBB"}, 404, nil)
	e.call("POST", "/api/v1/me/telegram/link", e.token, map[string]any{"code": "abc"}, 400, nil)
	e.call("POST", "/api/v1/me/telegram/link", e.token, map[string]any{}, 400, nil)
	e.call("POST", "/api/v1/me/telegram/link", "", map[string]any{"code": "AAAA-BBBB"}, 401, nil)
	expired := e.tgCode(tg, "ann")
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE telegram_link_code SET expires_at = now() - interval '1 minute' WHERE tg_user = $1`, tg); err != nil {
			t.Fatal(err)
		}
	})
	e.call("POST", "/api/v1/me/telegram/link", e.token, map[string]any{"code": expired}, 404, nil)

	// A new /link replaces the old code; a code works once; case, spaces and dashes do not matter.
	first := e.tgCode(tg, "ann")
	second := e.tgCode(tg, "ann")
	e.call("POST", "/api/v1/me/telegram/link", e.token, map[string]any{"code": first}, 404, nil)
	var done struct{ Linked string }
	e.call("POST", "/api/v1/me/telegram/link", e.token, map[string]any{"code": strings.ToLower(strings.ReplaceAll(second, "-", " "))}, 200, &done)
	if done.Linked != "ann" {
		t.Fatalf("%+v", done)
	}
	e.call("POST", "/api/v1/me/telegram/link", e.token, map[string]any{"code": second}, 404, nil)

	// It shows in settings.
	var st struct {
		Enabled bool
		Links   []struct {
			TgUser int64 `json:"tg_user"`
			Name   string
		}
	}
	e.call("GET", "/api/v1/me/telegram", e.token, nil, 200, &st)
	if !st.Enabled || len(st.Links) != 1 || st.Links[0].TgUser != tg || st.Links[0].Name != "ann" {
		t.Fatalf("%+v", st)
	}

	// Linking the same Telegram person again moves the link: the newest account wins.
	_, _, otherTok := e.newMember("responder")
	e.linkTelegram(otherTok, tg, "ann")
	e.call("GET", "/api/v1/me/telegram", e.token, nil, 200, &st)
	if len(st.Links) != 0 {
		t.Fatalf("the old account still holds the link: %+v", st)
	}
	e.call("GET", "/api/v1/me/telegram", otherTok, nil, 200, &st)
	if len(st.Links) != 1 {
		t.Fatalf("%+v", st)
	}

	// Unlinking from OpenDuty: only your own link, and a bad id is a 400.
	e.call("DELETE", "/api/v1/me/telegram/"+itoa(tg), e.token, nil, 404, nil)
	e.call("DELETE", "/api/v1/me/telegram/nope", e.token, nil, 400, nil)
	e.call("DELETE", "/api/v1/me/telegram/"+itoa(tg), "", nil, 401, nil)
	e.call("DELETE", "/api/v1/me/telegram/"+itoa(tg), otherTok, nil, 200, nil)
	e.call("DELETE", "/api/v1/me/telegram/"+itoa(tg), otherTok, nil, 404, nil)

	// Unlinking from Telegram.
	e.linkTelegram(e.token, tg, "ann")
	if out := e.tgSay(tg, "ann", "private", "/unlink"); !strings.Contains(str(out["text"]), "Unlinked") {
		t.Fatalf("%v", out)
	}
	if out := e.tgSay(tg, "ann", "private", "/unlink"); !strings.Contains(str(out["text"]), "was not linked") {
		t.Fatalf("%v", out)
	}
	// After that the buttons refuse again.
	id := e.openIncident(uniq("tgafter"))
	if out := e.tgPress(tg, "ann", e.s.Signer.ShortSign(id, ackurl.Ack)); !strings.Contains(str(out["text"]), "not linked") || e.incidentState(id) != "triggered" {
		t.Fatalf("%v", out)
	}
}

func TestTelegramIgnoresWhatItShouldNot(t *testing.T) {
	e := newEnv(t)
	tg := uniqN()
	// Chatter, unknown commands and other bots get no reply at all.
	for _, upd := range []map[string]any{
		{"message": map[string]any{"chat": map[string]any{"id": tg, "type": "private"}, "from": map[string]any{"id": tg}, "text": "hello there"}},
		{"message": map[string]any{"chat": map[string]any{"id": tg, "type": "private"}, "from": map[string]any{"id": tg}, "text": "/dance"}},
		{"message": map[string]any{"chat": map[string]any{"id": tg, "type": "private"}, "from": map[string]any{"id": tg, "is_bot": true}, "text": "/link"}},
		{"message": map[string]any{"chat": map[string]any{"id": tg, "type": "private"}, "from": map[string]any{"id": 0}, "text": "/link"}},
		{"edited_message": map[string]any{}},
		{},
	} {
		if code, out := e.tgPost(tgSecret, upd); code != 200 || len(out) != 0 {
			t.Errorf("%v: %d %v", upd, code, out)
		}
	}
	if out := e.tgSay(tg, "x", "private", "/help"); !strings.Contains(str(out["text"]), "/link") {
		t.Fatalf("%v", out)
	}
	if out := e.tgSay(tg, "x", "private", "/start"); !strings.Contains(str(out["text"]), "/link") {
		t.Fatalf("%v", out)
	}
	// With the secret missing, the webhook is closed, and linking says so.
	e.s.TelegramSecret = ""
	if code, _ := e.tgPost("", map[string]any{"message": map[string]any{}}); code != 401 {
		t.Fatalf("%d", code)
	}
	var st struct{ Enabled bool }
	e.call("GET", "/api/v1/me/telegram", e.token, nil, 200, &st)
	e.call("POST", "/api/v1/me/telegram/link", e.token, map[string]any{"code": "AAAA-BBBB"}, 503, nil)
	if st.Enabled {
		t.Fatal("telegram shown as enabled without a webhook secret")
	}
}

var tgInviteRE = regexp.MustCompile(`^https://t\.me/OpenDutyBot\?start=([A-Za-z0-9_-]{22})$`)

func (e *env) tgInvite(tok string) string {
	e.t.Helper()
	var out struct {
		URL       string `json:"url"`
		ExpiresIn int    `json:"expires_in"`
	}
	e.call("POST", "/api/v1/me/telegram/invite", tok, nil, 200, &out)
	m := tgInviteRE.FindStringSubmatch(out.URL)
	if m == nil || out.ExpiresIn != 600 {
		e.t.Fatalf("%+v", out)
	}
	return m[1]
}

func TestTelegramOneTapLinkAndPagesWithoutTypingAChatID(t *testing.T) {
	e := newEnv(t)
	e.s.TelegramBot = "OpenDutyBot"
	tg := uniqN()
	start := func(chatType, token string) string {
		return str(e.tgSay(tg, "ann", chatType, "/start "+token)["text"])
	}

	// Needs a signed-in person, and the bot's username.
	e.call("POST", "/api/v1/me/telegram/invite", "", nil, 401, nil)
	tok := e.tgInvite(e.token)

	// Pressing the link in a group does nothing: the token would link whoever pressed it.
	if r := start("group", tok); !strings.Contains(r, "private chat") {
		t.Fatalf("%q", r)
	}
	// A private chat that is not the person's own is refused the same way /link refuses it.
	_, out := e.tgPost(tgSecret, map[string]any{"message": map[string]any{"chat": map[string]any{"id": tg + 1, "type": "private"}, "from": map[string]any{"id": tg, "username": "ann"}, "text": "/start " + tok}})
	if !strings.Contains(str(out["text"]), "private chat") {
		t.Fatalf("%v", out)
	}
	var st struct {
		Bot   string
		Links []struct {
			TgUser     int64 `json:"tg_user"`
			HasContact bool  `json:"has_contact"`
		}
	}
	e.call("GET", "/api/v1/me/telegram", e.token, nil, 200, &st)
	if st.Bot != "OpenDutyBot" || len(st.Links) != 0 {
		t.Fatalf("a refused press must not link: %+v", st)
	}

	// A wrong token does nothing; the real one links, once.
	if r := start("private", "AAAAAAAAAAAAAAAAAAAAAA"); !strings.Contains(r, "expired or was already used") {
		t.Fatalf("%q", r)
	}
	if r := start("private", tok); !strings.HasPrefix(r, "Linked.") {
		t.Fatalf("%q", r)
	}
	if r := start("private", tok); !strings.Contains(r, "expired or was already used") {
		t.Fatalf("a token must work once: %q", r)
	}
	e.call("GET", "/api/v1/me/telegram", e.token, nil, 200, &st)
	if len(st.Links) != 1 || st.Links[0].TgUser != tg || st.Links[0].HasContact {
		t.Fatalf("%+v", st)
	}

	// An expired token and a replaced one do nothing.
	old := e.tgInvite(e.token)
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE telegram_link_invite SET expires_at = now() - interval '1 minute'`); err != nil {
			t.Fatal(err)
		}
	})
	if r := start("private", old); !strings.Contains(r, "expired or was already used") {
		t.Fatalf("%q", r)
	}
	first := e.tgInvite(e.token)
	e.tgInvite(e.token)
	if r := start("private", first); !strings.Contains(r, "expired or was already used") {
		t.Fatalf("asking again must replace the earlier link: %q", r)
	}

	// Pages: one call makes the linked Telegram a contact method, with no chat id typed. Twice makes one.
	var c struct {
		ID      string
		Created bool
	}
	e.call("POST", "/api/v1/me/telegram/contact", e.token, map[string]any{"tg_user": tg}, 201, &c)
	if c.ID == "" || !c.Created {
		t.Fatalf("%+v", c)
	}
	var again struct {
		ID      string
		Created bool
	}
	e.call("POST", "/api/v1/me/telegram/contact", e.token, map[string]any{"tg_user": tg}, 200, &again)
	if again.ID != c.ID || again.Created {
		t.Fatalf("%+v vs %+v", again, c)
	}
	e.call("GET", "/api/v1/me/telegram", e.token, nil, 200, &st)
	if !st.Links[0].HasContact {
		t.Fatalf("%+v", st)
	}
	var cms struct {
		ContactMethods []struct{ Kind, ID string } `json:"contact_methods"`
	}
	e.call("GET", "/api/v1/me/contact-methods", e.token, nil, 200, &cms)
	n := 0
	for _, m := range cms.ContactMethods {
		if m.Kind == "telegram" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("want exactly one telegram contact method, got %d: %+v", n, cms)
	}

	// Someone else cannot point pages at a Telegram account they have not linked.
	_, _, other := e.newMember("responder")
	e.call("POST", "/api/v1/me/telegram/contact", other, map[string]any{"tg_user": tg}, 404, nil)
	e.call("POST", "/api/v1/me/telegram/contact", other, map[string]any{"tg_user": tg + 1}, 404, nil)
	e.call("POST", "/api/v1/me/telegram/contact", other, map[string]any{}, 400, nil)
	e.call("POST", "/api/v1/me/telegram/contact", "", map[string]any{"tg_user": tg}, 401, nil)

	// Without a configured bot username there is no link to give.
	e.s.TelegramBot = ""
	e.call("POST", "/api/v1/me/telegram/invite", e.token, nil, 503, nil)
	e.s.TelegramBot = "bad name!"
	e.call("POST", "/api/v1/me/telegram/invite", e.token, nil, 503, nil)
}
