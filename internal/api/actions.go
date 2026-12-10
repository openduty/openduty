package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/tenancy"
)

var errForbidden = errors.New("not allowed")

// performAction applies an ack/snooze/resolve. userID may be empty for
// channel-authenticated callbacks (e.g. a Telegram chat), in which case the
// actor string records who it was.
func (s *Server) performAction(ctx context.Context, orgID, userID, actor, incidentID string, a ackurl.Action) (string, error) {
	var msg string
	err := s.Store.InTenant(ctx, orgID, userID, func(tx tenancy.TenantTx) error {
		if userID != "" {
			role, err := tx.RoleOf(ctx, userID)
			if err != nil {
				return err
			}
			if !tenancy.Can(role, tenancy.ActionRespond) {
				return errForbidden
			}
		}
		var err error
		switch a {
		case ackurl.Ack:
			err, msg = s.Engine.Ack(ctx, tx, incidentID, userID, actor), "Acknowledged"
		case ackurl.Snooze1h:
			err, msg = s.Engine.Snooze(ctx, tx, incidentID, userID, actor, time.Hour), "Snoozed for 1 hour"
		case ackurl.Snooze2h:
			err, msg = s.Engine.Snooze(ctx, tx, incidentID, userID, actor, 2*time.Hour), "Snoozed for 2 hours"
		case ackurl.Resolve:
			err, msg = s.Engine.Resolve(ctx, tx, incidentID, userID, actor, ""), "Resolved"
		default:
			err = fmt.Errorf("unsupported action %q", a)
		}
		if err != nil {
			return err
		}
		return tx.Audit(ctx, actor, "incident."+string(a), incidentID, nil)
	})
	switch {
	case errors.Is(err, incident.ErrInvalidState):
		return "This incident is already handled", nil
	case errors.Is(err, incident.ErrNotFound):
		return "", errors.New("incident not found")
	}
	return msg, err
}

var pageTmpl = template.Must(template.New("p").Parse(`<!doctype html><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>OpenDuty</title>
<style>body{font:16px system-ui;max-width:28rem;margin:3rem auto;padding:0 1rem}button{font:inherit;padding:.8rem 1.4rem}</style>
<h2>{{.Heading}}</h2><p>{{.Body}}</p>
{{if .Confirm}}<form method="post"><button type="submit">{{.Confirm}}</button></form>{{end}}`))

type page struct{ Heading, Body, Confirm string }

func render(w http.ResponseWriter, code int, p page) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = pageTmpl.Execute(w, p)
}

var actionLabels = map[ackurl.Action]string{
	ackurl.Ack: "Acknowledge", ackurl.Snooze1h: "Snooze 1 hour", ackurl.Snooze2h: "Snooze 2 hours", ackurl.Resolve: "Resolve",
}

func (s *Server) claims(w http.ResponseWriter, r *http.Request) (ackurl.Claims, bool) {
	c, err := s.Signer.Verify(r.PathValue("token"), s.now())
	switch {
	case errors.Is(err, ackurl.ErrExpired):
		render(w, http.StatusGone, page{Heading: "Link expired", Body: "Open the incident in OpenDuty to act on it."})
	case err != nil:
		render(w, http.StatusBadRequest, page{Heading: "Invalid link"})
	default:
		return c, true
	}
	return c, false
}

// handleActionPage (GET) only shows a confirmation button. Mail scanners and
// link previewers fetch URLs with GET; acting on GET would acknowledge
// incidents nobody has looked at.
func (s *Server) handleActionPage(w http.ResponseWriter, r *http.Request) {
	c, ok := s.claims(w, r)
	if !ok {
		return
	}
	if c.Action == ackurl.ViewOnly {
		http.Redirect(w, r, s.BaseURL+"/incidents/"+url.PathEscape(c.IncidentID), http.StatusSeeOther)
		return
	}
	var title string
	_ = s.Store.InTenant(r.Context(), c.OrgID, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(r.Context(), `SELECT title FROM incident WHERE id = $1::uuid`, c.IncidentID).Scan(&title)
	})
	render(w, http.StatusOK, page{Heading: actionLabels[c.Action] + "?", Body: title, Confirm: actionLabels[c.Action]})
}

// handleActionPerform (POST) performs the action. One-tap clients (ntfy http
// actions, buttons) POST straight to the link.
func (s *Server) handleActionPerform(w http.ResponseWriter, r *http.Request) {
	c, ok := s.claims(w, r)
	if !ok {
		return
	}
	msg, err := s.performAction(r.Context(), c.OrgID, c.UserID, "link:"+c.UserID, c.IncidentID, c.Action)
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, errForbidden) {
			code = http.StatusForbidden
		}
		s.log().Warn("action failed", "err", err)
		render(w, code, page{Heading: "Could not complete that", Body: "Open the incident in OpenDuty."})
		return
	}
	render(w, http.StatusOK, page{Heading: msg})
}

// verifySlack checks Slack's request signature and rejects stale timestamps.
func (s *Server) verifySlack(r *http.Request, body []byte) bool {
	if s.SlackSecret == "" {
		return false
	}
	ts := r.Header.Get("X-Slack-Request-Timestamp")
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	if d := s.now().Sub(time.Unix(n, 0)); d > 5*time.Minute || d < -5*time.Minute {
		return false
	}
	want := "v0=" + hmacHex(s.SlackSecret, "v0:"+ts+":"+string(body))
	return subtle.ConstantTimeCompare([]byte(want), []byte(r.Header.Get("X-Slack-Signature"))) == 1
}

func (s *Server) handleSlack(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.maxBody()))
	if err != nil || !s.verifySlack(r, body) {
		httpErr(w, http.StatusUnauthorized, "invalid signature")
		return
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		httpErr(w, http.StatusBadRequest, "bad form")
		return
	}
	var p struct {
		User    struct{ ID, Username string } `json:"user"`
		Actions []struct {
			ActionID string `json:"action_id"`
			Value    string `json:"value"`
		} `json:"actions"`
	}
	if err := json.Unmarshal([]byte(form.Get("payload")), &p); err != nil || len(p.Actions) == 0 {
		httpErr(w, http.StatusBadRequest, "bad payload")
		return
	}
	act := p.Actions[0]
	c, err := s.Signer.Verify(act.Value, s.now())
	if err != nil || string(c.Action) != act.ActionID {
		writeJSON(w, http.StatusOK, map[string]any{"response_type": "ephemeral", "text": "That button has expired. Open the incident in OpenDuty."})
		return
	}
	msg, err := s.performAction(r.Context(), c.OrgID, c.UserID, "slack:"+p.User.Username, c.IncidentID, c.Action)
	if err != nil {
		s.log().Warn("slack action failed", "err", err)
		msg = "Could not complete that. Open the incident in OpenDuty."
	}
	writeJSON(w, http.StatusOK, map[string]any{"response_type": "ephemeral", "text": msg})
}

// handleTelegram answers callback queries from inline-keyboard buttons. It
// replies using Telegram's webhook-response form, so core makes no outbound
// call to Telegram at all.
func (s *Server) handleTelegram(w http.ResponseWriter, r *http.Request) {
	if s.TelegramSecret == "" ||
		subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Telegram-Bot-Api-Secret-Token")), []byte(s.TelegramSecret)) != 1 {
		httpErr(w, http.StatusUnauthorized, "invalid secret")
		return
	}
	var u struct {
		CallbackQuery *struct {
			ID   string             `json:"id"`
			From struct{ ID int64 } `json:"from"`
			Data string             `json:"data"`
		} `json:"callback_query"`
	}
	if !s.decode(w, r, &u) {
		return
	}
	if u.CallbackQuery == nil {
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	cq := u.CallbackQuery
	reply := func(text string) {
		writeJSON(w, http.StatusOK, map[string]any{"method": "answerCallbackQuery", "callback_query_id": cq.ID, "text": text})
	}
	incidentID, action, err := s.Signer.ShortVerify(cq.Data)
	if err != nil {
		reply("Invalid button")
		return
	}
	org, err := s.Store.IncidentOrg(r.Context(), incidentID)
	if err != nil {
		reply("Incident not found")
		return
	}
	msg, err := s.performAction(r.Context(), org, "", "telegram:"+strconv.FormatInt(cq.From.ID, 10), incidentID, action)
	if err != nil {
		s.log().Warn("telegram action failed", "err", err)
		msg = "Could not complete that"
	}
	reply(msg)
}
