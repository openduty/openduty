package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/tenancy"
)

// Telegram chat-ops. One webhook serves the bot's messages (/link, /unlink, /help) and the buttons on incident
// messages. Who is acting comes from a link the person made between their Telegram and OpenDuty accounts, never
// from the chat: Telegram's user id is only a key into that link, and the action then runs with that account's role
// in the incident's own organization. Anyone else who can see the message can press the button and is told how to
// link. Replies use Telegram's webhook-response form, so core makes no outbound call to Telegram at all.

func (s *Server) telegramRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/me/telegram", s.with(tenancy.ActionRead, s.telegramStatus))
	mux.HandleFunc("POST /api/v1/me/telegram/link", s.with(tenancy.ActionRead, s.telegramLinkComplete))
	mux.HandleFunc("POST /api/v1/me/telegram/invite", s.with(tenancy.ActionRead, s.telegramInvite))
	mux.HandleFunc("POST /api/v1/me/telegram/contact", s.with(tenancy.ActionRead, s.telegramContact))
	mux.HandleFunc("DELETE /api/v1/me/telegram/{user}", s.with(tenancy.ActionRead, s.telegramUnlink))
}

const (
	telegramNotLinked = "Your Telegram account is not linked to OpenDuty yet. Send /link to this bot in a private chat, then enter the code it gives you in OpenDuty under Settings."
	telegramHelp      = "OpenDuty\n/link - connect this Telegram account to your OpenDuty account (private chat only)\n/unlink - disconnect it\n\nOnce linked, the Acknowledge, Snooze and Resolve buttons on incident messages act as you, with your role."
)

type tgPerson struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	IsBot    bool   `json:"is_bot"`
}

// tgName is what the timeline shows: the @username when there is one, else the numeric id. A display name is never
// used, because it can hold anything.
func (p tgPerson) name() string {
	if p.Username != "" {
		return p.Username
	}
	return strconv.FormatInt(p.ID, 10)
}

type tgUpdate struct {
	CallbackQuery *struct {
		ID   string   `json:"id"`
		From tgPerson `json:"from"`
		Data string   `json:"data"`
	} `json:"callback_query"`
	Message *struct {
		Chat struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		} `json:"chat"`
		From tgPerson `json:"from"`
		Text string   `json:"text"`
	} `json:"message"`
}

func (s *Server) handleTelegram(w http.ResponseWriter, r *http.Request) {
	if s.TelegramSecret == "" ||
		subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Telegram-Bot-Api-Secret-Token")), []byte(s.TelegramSecret)) != 1 {
		httpErr(w, http.StatusUnauthorized, "invalid secret")
		return
	}
	var u tgUpdate
	if !s.decode(w, r, &u) {
		return
	}
	switch {
	case u.CallbackQuery != nil:
		s.telegramButton(w, r, u)
	case u.Message != nil:
		s.telegramMessage(w, r, u)
	default:
		writeJSON(w, http.StatusOK, map[string]any{})
	}
}

func (s *Server) telegramButton(w http.ResponseWriter, r *http.Request, u tgUpdate) {
	cq := u.CallbackQuery
	// alert shows the answer as a pop-up the person has to dismiss, for the cases where they must do something.
	reply := func(text string, alert bool) {
		writeJSON(w, http.StatusOK, map[string]any{"method": "answerCallbackQuery", "callback_query_id": cq.ID, "text": text, "show_alert": alert})
	}
	incidentID, action, err := s.Signer.ShortVerify(cq.Data)
	if err != nil {
		reply("Invalid button", false)
		return
	}
	org, err := s.Store.IncidentOrg(r.Context(), incidentID)
	if err != nil {
		reply("Incident not found", false)
		return
	}
	uid, err := s.Store.TelegramUser(r.Context(), cq.From.ID)
	if err != nil {
		s.log().Warn("telegram link lookup", "err", err)
		reply("Could not complete that. Open the incident in OpenDuty.", false)
		return
	}
	if uid == "" {
		reply(telegramNotLinked, true)
		return
	}
	msg, err := s.performAction(r.Context(), org, uid, "telegram:"+cq.From.name(), incidentID, action)
	switch {
	case errors.Is(err, errForbidden):
		reply("Your OpenDuty role does not allow responding to incidents in that organization.", true)
	case err != nil:
		s.log().Warn("telegram action failed", "err", err)
		reply("Could not complete that. Open the incident in OpenDuty.", false)
	default:
		reply(msg, false)
	}
}

// telegramMessage handles what people send the bot. Only commands are answered; anything else is ignored.
func (s *Server) telegramMessage(w http.ResponseWriter, r *http.Request, u tgUpdate) {
	m := u.Message
	send := func(text string) {
		writeJSON(w, http.StatusOK, map[string]any{"method": "sendMessage", "chat_id": m.Chat.ID, "text": text})
	}
	if m.From.IsBot || m.From.ID == 0 || !strings.HasPrefix(m.Text, "/") {
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	cmd, _, _ := strings.Cut(strings.TrimPrefix(strings.Fields(m.Text)[0], "/"), "@") // "/link@MyBot" in a group
	switch strings.ToLower(cmd) {
	case "start", "help":
		// "/start <token>" comes from the one-tap link in OpenDuty's settings. Like /link, it only works in a private
		// chat: the token links whoever redeems it, and a group would let anyone in it press the same link.
		if arg := strings.Join(strings.Fields(m.Text)[1:], ""); strings.ToLower(cmd) == "start" && arg != "" {
			if m.Chat.Type != "private" || m.Chat.ID != m.From.ID {
				send("Open that link in a private chat with me, not in a group.")
				return
			}
			ok, err := s.Store.TelegramInviteRedeem(r.Context(), m.From.ID, m.From.Username, arg)
			switch {
			case err != nil:
				s.log().Error("telegram invite", "err", err)
				send("Could not link this account. Try again.")
			case !ok:
				send("That link has expired or was already used. In OpenDuty, open Settings and press Connect Telegram again.")
			default:
				send("Linked. The Acknowledge, Snooze and Resolve buttons now act as you. Back in OpenDuty, use this Telegram for pages with one click.")
			}
			return
		}
		send(telegramHelp)
	case "link":
		// A code shown in a group would be visible to everyone in it, and whoever entered it first would link this
		// Telegram person to their own account. Codes are only given in a private chat with the bot.
		if m.Chat.Type != "private" || m.Chat.ID != m.From.ID {
			send("Send /link to me in a private chat, not here: the code would be visible to everyone in this chat.")
			return
		}
		code, err := s.Store.TelegramLinkBegin(r.Context(), m.From.ID, m.From.Username)
		if err != nil {
			s.log().Error("telegram link", "err", err)
			send("Could not start linking. Try again.")
			return
		}
		send(fmt.Sprintf("Your code is %s. In OpenDuty, open Settings, find Telegram, and enter it within %d minutes.", code, int(tenancy.TelegramLinkTTL.Minutes())))
	case "unlink":
		ok, err := s.Store.TelegramUnlinkFromTelegram(r.Context(), m.From.ID)
		switch {
		case err != nil:
			send("Could not unlink. Try again.")
		case ok:
			send("Unlinked. The buttons no longer act for you until you link again.")
		default:
			send("This Telegram account was not linked.")
		}
	default:
		writeJSON(w, http.StatusOK, map[string]any{})
	}
}

// ---- linking, from the OpenDuty side ----

var botUsernameRE = regexp.MustCompile(`^[A-Za-z0-9_]{3,32}$`)

func (s *Server) telegramStatus(ctx context.Context, tx tenancy.TenantTx, userID string, _ *http.Request) (any, int, error) {
	links, err := s.Store.TelegramLinks(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	// has_contact: pages already go to this Telegram account, so the settings screen can show that instead of a button.
	type row struct {
		tenancy.TelegramLink
		HasContact bool `json:"has_contact"`
	}
	out := make([]row, 0, len(links))
	for _, l := range links {
		var has bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM contact_method WHERE user_id = $1::uuid AND kind = 'telegram' AND address = $2)`,
			userID, strconv.FormatInt(l.TgUser, 10)).Scan(&has); err != nil {
			return nil, 0, err
		}
		out = append(out, row{l, has})
	}
	bot := ""
	if botUsernameRE.MatchString(s.TelegramBot) {
		bot = s.TelegramBot
	}
	return map[string]any{"enabled": s.TelegramSecret != "", "bot": bot, "links": out}, http.StatusOK, nil
}

// telegramInvite makes the one-tap link: t.me/<bot>?start=<one-time token>. It needs the bot's username so the link
// can be built without core calling Telegram.
func (s *Server) telegramInvite(ctx context.Context, _ tenancy.TenantTx, userID string, _ *http.Request) (any, int, error) {
	if s.TelegramSecret == "" || !botUsernameRE.MatchString(s.TelegramBot) {
		return nil, 0, apiError{http.StatusServiceUnavailable, "the Telegram bot's username is not configured on this instance"}
	}
	tok, err := s.Store.TelegramInviteBegin(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	return map[string]any{"url": "https://t.me/" + s.TelegramBot + "?start=" + tok, "expires_in": int(tenancy.TelegramLinkTTL.Seconds())}, http.StatusOK, nil
}

// telegramContact makes a Telegram account the person has linked a way of being paged, with no chat id typed. A
// private chat's id is the person's Telegram user id, and the link proves this person controls that account (and
// that they have started the bot, which Telegram requires before a bot may message them). Idempotent.
func (s *Server) telegramContact(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in struct {
		TgUser int64 `json:"tg_user"`
	}
	if err := decodeBody(r, &in); err != nil || in.TgUser <= 0 {
		return nil, 0, bad("tg_user is required")
	}
	links, err := s.Store.TelegramLinks(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	linked := false
	for _, l := range links {
		linked = linked || l.TgUser == in.TgUser
	}
	if !linked {
		return nil, 0, notFound("that Telegram account is not linked to you")
	}
	addr := strconv.FormatInt(in.TgUser, 10)
	var id string
	err = tx.QueryRow(ctx, `SELECT id::text FROM contact_method WHERE user_id = $1::uuid AND kind = 'telegram' AND address = $2`, userID, addr).Scan(&id)
	if err == nil {
		return map[string]any{"id": id, "created": false}, http.StatusOK, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, err
	}
	if err := tx.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address) VALUES ($1::uuid,'telegram',$2) RETURNING id::text`, userID, addr).Scan(&id); err != nil {
		return nil, 0, err
	}
	return map[string]any{"id": id, "created": true}, http.StatusCreated, nil
}

func (s *Server) telegramLinkComplete(ctx context.Context, _ tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	if s.TelegramSecret == "" {
		return nil, 0, apiError{http.StatusServiceUnavailable, "telegram is not configured on this instance"}
	}
	var in struct {
		Code string `json:"code"`
	}
	if err := decodeBody(r, &in); err != nil || len(tenancy.NormalizeSlackCode(in.Code)) != 8 {
		return nil, 0, bad("enter the 8-character code from /link")
	}
	name, ok, err := s.Store.TelegramLinkComplete(ctx, userID, in.Code)
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, notFound("that code is wrong or has expired: send /link to the bot for a new one")
	}
	return map[string]any{"linked": name}, http.StatusOK, nil
}

func (s *Server) telegramUnlink(ctx context.Context, _ tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	id, err := strconv.ParseInt(r.PathValue("user"), 10, 64)
	if err != nil {
		return nil, 0, bad("not a Telegram user id")
	}
	ok, err := s.Store.TelegramUnlink(ctx, userID, id)
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, notFound("no such link")
	}
	return map[string]any{"ok": true}, http.StatusOK, nil
}
