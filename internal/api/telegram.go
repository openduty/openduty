package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/openduty/openduty/internal/tenancy"
)

// Telegram chat-ops. One webhook serves the bot's messages (/link, /unlink, /help) and the buttons on incident
// messages. Who is acting comes from a link the person made between their Telegram and OpenDuty accounts, never
// from the chat: Telegram's user id is only a key into that link, and the action then runs with that account's role
// in the incident's own organization. Anyone else who can see the message can press the button and is told how to
// link. Replies use Telegram's webhook-response form, so core makes no outbound call to Telegram at all.

func (s *Server) telegramRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/me/telegram", s.with(tenancy.ActionRead, s.telegramStatus))
	mux.HandleFunc("POST /api/v1/me/telegram/link", s.with(tenancy.ActionRead, s.telegramLinkComplete))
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

func (s *Server) telegramStatus(ctx context.Context, _ tenancy.TenantTx, userID string, _ *http.Request) (any, int, error) {
	links, err := s.Store.TelegramLinks(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	return map[string]any{"enabled": s.TelegramSecret != "", "links": links}, http.StatusOK, nil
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
