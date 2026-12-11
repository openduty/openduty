package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/tenancy"
)

// Slack chat-ops. One endpoint, /webhooks/slack, serves both of Slack's callbacks: interactivity (a button
// pressed on an incident message) and the /openduty slash command. Every request is signed by Slack and
// accepted once. Who is acting comes from a link the person made between their Slack and OpenDuty accounts,
// never from the request: the Slack user id is only a key into that link, and the actions then run with
// that account's role in the incident's organization.

func (s *Server) slackRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/me/slack", s.with(tenancy.ActionRead, s.slackStatus))
	mux.HandleFunc("POST /api/v1/me/slack/link", s.with(tenancy.ActionRead, s.slackLinkComplete))
	mux.HandleFunc("DELETE /api/v1/me/slack/{team}/{user}", s.with(tenancy.ActionRead, s.slackUnlink))
}

func slackReply(w http.ResponseWriter, text string) {
	writeJSON(w, http.StatusOK, map[string]any{"response_type": "ephemeral", "text": text})
}

// slackText makes untrusted text safe to show: Slack treats &, < and > as markup (links and mentions).
func slackText(v string, max int) string {
	v = strings.Map(func(r rune) rune {
		if r < 0x20 {
			return ' '
		}
		return r
	}, v)
	if utf8.RuneCountInString(v) > max {
		v = string([]rune(v)[:max-1]) + "…"
	}
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(v)
}

const slackNotLinked = "Your Slack account is not linked to OpenDuty yet. Type `/openduty link`, then enter the code it gives you in OpenDuty under Settings."

func (s *Server) handleSlack(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.maxBody()))
	if err != nil || !s.verifySlack(r, body) {
		httpErr(w, http.StatusUnauthorized, "invalid signature")
		return
	}
	// Signed and fresh, but a captured copy would be too: each signature works once.
	fresh, err := s.Store.SlackFirstSeen(r.Context(), r.Header.Get("X-Slack-Signature"))
	if err != nil {
		s.log().Error("slack replay check", "err", err)
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !fresh {
		httpErr(w, http.StatusUnauthorized, "request already handled")
		return
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		httpErr(w, http.StatusBadRequest, "bad form")
		return
	}
	switch {
	case form.Get("payload") != "":
		s.slackButton(w, r, form.Get("payload"))
	case form.Get("command") != "":
		s.slackCommand(w, r, form)
	default:
		httpErr(w, http.StatusBadRequest, "unsupported request")
	}
}

// slackActor resolves the Slack person to an account, or says how to link.
func (s *Server) slackActor(ctx context.Context, team, user string) (string, string, error) {
	if team == "" || user == "" {
		return "", "", errors.New("missing workspace or user")
	}
	uid, err := s.Store.SlackUser(ctx, team, user)
	if err != nil {
		return "", "", err
	}
	if uid == "" {
		return "", slackNotLinked, nil
	}
	return uid, "", nil
}

func (s *Server) slackButton(w http.ResponseWriter, r *http.Request, payload string) {
	var p struct {
		Type string `json:"type"`
		User struct {
			ID       string `json:"id"`
			Username string `json:"username"`
			Name     string `json:"name"`
			TeamID   string `json:"team_id"`
		} `json:"user"`
		Team struct {
			ID string `json:"id"`
		} `json:"team"`
		Actions []struct {
			ActionID string `json:"action_id"`
			Value    string `json:"value"`
		} `json:"actions"`
	}
	if err := json.Unmarshal([]byte(payload), &p); err != nil {
		httpErr(w, http.StatusBadRequest, "bad payload")
		return
	}
	if len(p.Actions) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	act := p.Actions[0]
	// The token says which incident and which action. Who it was issued to does not matter: a message in a
	// channel is pressed by whoever is there, so the person pressing is what counts.
	c, err := s.Signer.Verify(act.Value, s.now())
	if err != nil || string(c.Action) != act.ActionID || c.Action == ackurl.ViewOnly {
		slackReply(w, "That button has expired. Open the incident in OpenDuty.")
		return
	}
	team := p.Team.ID
	if team == "" {
		team = p.User.TeamID
	}
	uid, hint, err := s.slackActor(r.Context(), team, p.User.ID)
	if err != nil {
		s.log().Warn("slack link lookup", "err", err)
		slackReply(w, "Could not complete that. Open the incident in OpenDuty.")
		return
	}
	if uid == "" {
		slackReply(w, hint)
		return
	}
	name := p.User.Username
	if name == "" {
		name = p.User.Name
	}
	msg, err := s.performAction(r.Context(), c.OrgID, uid, "slack:"+name, c.IncidentID, c.Action)
	switch {
	case errors.Is(err, errForbidden):
		msg = "Your OpenDuty role does not allow responding to incidents in that organization."
	case err != nil:
		s.log().Warn("slack action failed", "err", err)
		msg = "Could not complete that. Open the incident in OpenDuty."
	}
	slackReply(w, msg)
}

const slackHelp = "*OpenDuty*\n" +
	"`/openduty list` — open incidents\n" +
	"`/openduty ack <id>` · `/openduty snooze <id>` (1 hour) · `/openduty resolve <id>`\n" +
	"`/openduty link` — connect this Slack account to your OpenDuty account\n" +
	"`/openduty unlink` — disconnect it"

type slackIncident struct {
	Org, OrgName, ID, Title, State, Urgency string
}

var refRE = regexp.MustCompile(`^[0-9a-f-]{4,36}$`)

// slackOpen lists the open incidents in every organization the account belongs to.
func (s *Server) slackOpen(ctx context.Context, userID string) ([]slackIncident, int, error) {
	orgs, err := s.Store.ListUserOrgs(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	var out []slackIncident
	for _, o := range orgs {
		err := s.Store.InTenant(ctx, o.ID, userID, func(tx tenancy.TenantTx) error {
			rows, err := tx.Query(ctx, `SELECT id::text, title, state, urgency FROM incident
				WHERE state IN ('triggered','acknowledged')
				ORDER BY (state = 'triggered') DESC, triggered_at DESC LIMIT 25`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				i := slackIncident{Org: o.ID, OrgName: o.Name}
				if err := rows.Scan(&i.ID, &i.Title, &i.State, &i.Urgency); err != nil {
					return err
				}
				out = append(out, i)
			}
			return rows.Err()
		})
		if err != nil {
			return nil, 0, err
		}
	}
	return out, len(orgs), nil
}

func (s *Server) slackCommand(w http.ResponseWriter, r *http.Request, f url.Values) {
	ctx := r.Context()
	team, user := f.Get("team_id"), f.Get("user_id")
	fields := strings.Fields(f.Get("text"))
	sub := ""
	if len(fields) > 0 {
		sub = strings.ToLower(fields[0])
	}
	if team == "" || user == "" {
		httpErr(w, http.StatusBadRequest, "missing workspace or user")
		return
	}
	switch sub {
	case "", "help":
		slackReply(w, slackHelp)
		return
	case "link":
		code, err := s.Store.SlackLinkBegin(ctx, team, user, f.Get("user_name"))
		if err != nil {
			s.log().Error("slack link", "err", err)
			slackReply(w, "Could not start linking. Try again.")
			return
		}
		slackReply(w, fmt.Sprintf("Your code is `%s`. In OpenDuty, open *Settings*, find *Slack*, and enter it within %d minutes. Only you can see this message.",
			code, int(tenancy.SlackLinkTTL.Minutes())))
		return
	case "unlink":
		ok, err := s.Store.SlackUnlinkFromSlack(ctx, team, user)
		switch {
		case err != nil:
			slackReply(w, "Could not unlink. Try again.")
		case ok:
			slackReply(w, "Unlinked. Buttons and commands no longer act for you until you link again.")
		default:
			slackReply(w, "This Slack account was not linked.")
		}
		return
	}

	uid, hint, err := s.slackActor(ctx, team, user)
	if err != nil {
		s.log().Warn("slack link lookup", "err", err)
		slackReply(w, "Could not complete that. Try again.")
		return
	}
	if uid == "" {
		slackReply(w, hint)
		return
	}
	list, norgs, err := s.slackOpen(ctx, uid)
	if err != nil {
		s.log().Warn("slack list", "err", err)
		slackReply(w, "Could not read incidents. Try again.")
		return
	}
	switch sub {
	case "list":
		if len(list) == 0 {
			slackReply(w, "No open incidents.")
			return
		}
		var b strings.Builder
		b.WriteString("*Open incidents*\n")
		for n, i := range list {
			if n == 15 {
				fmt.Fprintf(&b, "…and %d more. Open OpenDuty to see them all.\n", len(list)-n)
				break
			}
			where := ""
			if norgs > 1 {
				where = " · " + slackText(i.OrgName, 30)
			}
			fmt.Fprintf(&b, "`%s` %s, %s: %s%s\n", i.ID[:8], strings.ToUpper(i.Urgency), i.State, slackText(i.Title, 100), where)
		}
		b.WriteString("Act with `/openduty ack <id>`, `snooze <id>` or `resolve <id>`.")
		slackReply(w, b.String())
	case "ack", "acknowledge", "snooze", "resolve":
		if len(fields) != 2 {
			slackReply(w, fmt.Sprintf("Which incident? `/openduty %s <id>`, with the id from `/openduty list`.", sub))
			return
		}
		ref := strings.ToLower(fields[1])
		if !refRE.MatchString(ref) {
			slackReply(w, "That is not an incident id. Use the id shown by `/openduty list`.")
			return
		}
		var hit []slackIncident
		for _, i := range list {
			if strings.HasPrefix(i.ID, ref) {
				hit = append(hit, i)
			}
		}
		switch len(hit) {
		case 0:
			slackReply(w, "No open incident with that id. See `/openduty list`.")
			return
		case 1:
		default:
			slackReply(w, "More than one incident starts with that. Use more of the id.")
			return
		}
		action := map[string]ackurl.Action{"ack": ackurl.Ack, "acknowledge": ackurl.Ack, "snooze": ackurl.Snooze1h, "resolve": ackurl.Resolve}[sub]
		name := f.Get("user_name")
		msg, err := s.performAction(ctx, hit[0].Org, uid, "slack:"+name, hit[0].ID, action)
		switch {
		case errors.Is(err, errForbidden):
			msg = "Your OpenDuty role does not allow responding to incidents in that organization."
		case err != nil:
			s.log().Warn("slack command failed", "err", err)
			msg = "Could not complete that. Open the incident in OpenDuty."
		}
		slackReply(w, msg+": "+slackText(hit[0].Title, 100))
	default:
		slackReply(w, "I don't know that one.\n"+slackHelp)
	}
}

// ---- linking, from the OpenDuty side ----

func (s *Server) slackStatus(ctx context.Context, _ tenancy.TenantTx, userID string, _ *http.Request) (any, int, error) {
	links, err := s.Store.SlackLinks(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	return map[string]any{"enabled": s.SlackSecret != "", "links": links}, http.StatusOK, nil
}

func (s *Server) slackLinkComplete(ctx context.Context, _ tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	if s.SlackSecret == "" {
		return nil, 0, apiError{http.StatusServiceUnavailable, "slack is not configured on this instance"}
	}
	var in struct {
		Code string `json:"code"`
	}
	if err := decodeBody(r, &in); err != nil || len(tenancy.NormalizeSlackCode(in.Code)) != 8 {
		return nil, 0, bad("enter the 8-character code from /openduty link")
	}
	name, ok, err := s.Store.SlackLinkComplete(ctx, userID, in.Code)
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, notFound("that code is wrong or has expired: type /openduty link in Slack for a new one")
	}
	return map[string]any{"linked": name}, http.StatusOK, nil
}

func (s *Server) slackUnlink(ctx context.Context, _ tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	ok, err := s.Store.SlackUnlink(ctx, userID, r.PathValue("team"), r.PathValue("user"))
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, notFound("no such link")
	}
	return map[string]any{"ok": true}, http.StatusOK, nil
}
