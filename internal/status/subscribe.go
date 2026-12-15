package status

import (
	"context"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/clientip"
	"github.com/openduty/openduty/internal/subtoken"
	"github.com/openduty/openduty/internal/tenancy"
)

// Subscriptions: a visitor asks for updates, is sent a confirmation link, and every
// update afterwards carries an unsubscribe link. Confirm and unsubscribe links show a button first
// and act only on POST, so a mail scanner that opens links cannot confirm or cancel anyone. Limits
// against abuse (clients, addresses, pages, spend) live in the database functions.

func (s *Server) subscribeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /status/{slug}/subscribe", func(w http.ResponseWriter, r *http.Request) { s.subscribe(w, r, r.PathValue("slug"), "") })
	for _, act := range []string{"confirm", "unsubscribe"} {
		act := act
		h := func(w http.ResponseWriter, r *http.Request) {
			s.act(w, r, act, r.PathValue("slug"), "", r.PathValue("token"))
		}
		mux.HandleFunc("GET /status/{slug}/"+act+"/{token}", h)
		mux.HandleFunc("POST /status/{slug}/"+act+"/{token}", h)
	}
}

// hostSubscribe serves the subscription paths of a custom domain. It reports whether it did: a
// host that is not a published page's domain is left to the next handler.
func (s *Server) hostSubscribe(w http.ResponseWriter, r *http.Request, host string) bool {
	p := r.URL.Path
	var kind, token string
	switch {
	case p == "/subscribe" && r.Method == http.MethodPost:
		kind = "subscribe"
	case strings.HasPrefix(p, "/confirm/") && (r.Method == http.MethodGet || r.Method == http.MethodPost):
		kind, token = "confirm", strings.TrimPrefix(p, "/confirm/")
	case strings.HasPrefix(p, "/unsubscribe/") && (r.Method == http.MethodGet || r.Method == http.MethodPost):
		kind, token = "unsubscribe", strings.TrimPrefix(p, "/unsubscribe/")
	default:
		return false
	}
	var email, sms bool
	if err := s.Pool.QueryRow(r.Context(), `SELECT email, sms FROM public_subscribe_options('', $1)`, host).Scan(&email, &sms); err != nil {
		return false // not a published page's domain
	}
	if kind == "subscribe" {
		s.subscribe(w, r, "", host)
	} else {
		s.act(w, r, kind, "", host, token)
	}
	return true
}

type msgPage struct {
	Title, Text, Button, Action, Back string
}

var msgTmpl = template.Must(template.New("msg").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}}</title><style>:root{color-scheme:light dark}body{font:16px/1.5 system-ui,sans-serif;max-width:32rem;margin:3rem auto;padding:0 1rem}button{font:inherit;padding:.5rem 1rem}</style>
<body><h1>{{.Title}}</h1><p>{{.Text}}</p>{{if .Action}}<form method="post" action="{{.Action}}"><button type="submit">{{.Button}}</button></form>{{end}}{{if .Back}}<p><a href="{{.Back}}">Back to the status page</a></p>{{end}}</body></html>`))

func (s *Server) message(w http.ResponseWriter, code int, p msgPage) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	// Links to these pages carry a secret, and what they show is for one person.
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	w.WriteHeader(code)
	_ = msgTmpl.Execute(w, p)
}

func back(slug string) string {
	if slug == "" {
		return "/"
	}
	return "/status/" + slug
}

// clientIP is the address limits are counted against; see clientip.Of.
func (s *Server) clientIP(r *http.Request) string { return clientip.Of(r, s.TrustProxy) }

func normalizeAddress(channel, in string) string {
	in = strings.TrimSpace(in)
	if channel == "webhook" || channel == "slack" {
		return in
	}
	if channel == "sms" {
		return strings.NewReplacer(" ", "", "-", "", ".", "", "(", "", ")", "").Replace(in)
	}
	return strings.ToLower(in)
}

func (s *Server) subscribe(w http.ResponseWriter, r *http.Request, slug, host string) {
	if len(s.Secret) == 0 || s.Store == nil {
		s.message(w, http.StatusServiceUnavailable, msgPage{Title: "Subscriptions are not available", Text: "This status page cannot send updates right now."})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		s.message(w, http.StatusBadRequest, msgPage{Title: "Something is wrong with that request", Text: "Please go back and try again.", Back: back(slug)})
		return
	}
	channel := r.PostForm.Get("channel")
	if channel != "email" && channel != "sms" && channel != "webhook" && channel != "slack" {
		s.message(w, http.StatusBadRequest, msgPage{Title: "Choose a subscription method", Text: "Please go back and pick how you want to be told.", Back: back(slug)})
		return
	}
	sent := msgPage{Title: "Check your " + map[string]string{"email": "inbox", "sms": "phone", "webhook": "webhook receiver", "slack": "Slack channel"}[channel],
		Text: "If that address can be subscribed, we have sent a message with a link to confirm. Nothing is sent to you until you confirm.", Back: back(slug)}
	// A hidden field that people never see and bots fill in. They get the same answer, and nothing happens.
	if r.PostForm.Get("website") != "" {
		s.message(w, http.StatusOK, sent)
		return
	}
	addr := normalizeAddress(channel, r.PostForm.Get("address"))
	addrHash := subtoken.Hash(s.Secret, "addr", channel+"|"+addr)
	var endpoint []byte
	if channel == "webhook" || channel == "slack" {
		if !subtoken.ValidEndpoint(channel, addr) {
			// Count invalid attempts against the same rate limit without passing the URL to SQL.
			addr = ""
		} else {
			var err error
			addr, endpoint, err = subtoken.SealEndpoint(s.Secret, channel, addr)
			if err != nil {
				http.Error(w, "unavailable", 503)
				return
			}
		}
	}
	components := append([]string{}, r.PostForm["component"]...)
	var outcome, orgID, subID, title *string
	err := s.Pool.QueryRow(r.Context(), `SELECT outcome, subscriber_id::text, org_id::text, page_title FROM status_subscribe($1,$2,$3,$4,$5,$6,$7,$8)`,
		slug, host, channel, addr, subtoken.Hash(s.Secret, "ip", s.clientIP(r)), addrHash, components, endpoint).
		Scan(&outcome, &subID, &orgID, &title)
	if err != nil || outcome == nil {
		slog.Error("status subscribe", "err", err)
		s.message(w, http.StatusServiceUnavailable, msgPage{Title: "Please try again later", Text: "We could not process that just now."})
		return
	}
	switch *outcome {
	case "unavailable":
		s.message(w, http.StatusNotFound, msgPage{Title: "Subscriptions are not available", Text: "This status page does not offer that way of subscribing."})
	case "invalid":
		if len(components) > 0 || channel == "webhook" || channel == "slack" {
			s.message(w, http.StatusBadRequest, msgPage{Title: "Check your subscription", Text: "Check the address and choose components from this page.", Back: back(slug)})
			return
		}
		what := "an email address"
		if channel == "sms" {
			what = "a mobile number with its country code, such as +15551234567"
		}
		s.message(w, http.StatusBadRequest, msgPage{Title: "That does not look right", Text: "Please enter " + what + ".", Back: back(slug)})
	case "limited":
		w.Header().Set("Retry-After", "3600")
		s.message(w, http.StatusTooManyRequests, msgPage{Title: "Too many requests", Text: "Please wait a while and try again.", Back: back(slug)})
	case "exists":
		s.message(w, http.StatusOK, sent) // the same answer as for a new address: nobody can probe who is subscribed
	case "sent":
		if err := s.queueConfirmation(r.Context(), *orgID, *subID, channel, *title); err != nil {
			slog.Error("status subscribe: queue confirmation", "err", err)
			s.message(w, http.StatusServiceUnavailable, msgPage{Title: "Please try again later", Text: "We could not send the confirmation just now."})
			return
		}
		s.message(w, http.StatusOK, sent)
	default:
		s.message(w, http.StatusServiceUnavailable, msgPage{Title: "Please try again later", Text: "We could not process that just now."})
	}
}

// queueConfirmation puts the confirmation message on the delivery queue. The link itself is added
// when it is sent, by the delivery worker, which holds the signing secret.
func (s *Server) queueConfirmation(ctx context.Context, orgID, subID, channel, pageTitle string) error {
	subject := "Confirm your subscription to " + trim(pageTitle, 200)
	text := "Someone, hopefully you, asked to get updates from " + trim(pageTitle, 200) + ". If that was you, confirm below. If not, ignore this: nothing will be sent."
	if channel == "sms" {
		text = trim(pageTitle, 60) + " updates: confirm your subscription (ignore this if it was not you)."
	}
	return s.Store.InTenant(ctx, orgID, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO notification (org_id, subscriber_id, kind, urgency, idempotency_key, send_after, purpose, subject, message)
		    VALUES ($1::uuid, $2::uuid, $3, 'low', $4, now(), 'status_confirm', $5, $6)`,
			orgID, subID, channel, fmt.Sprintf("statusconfirm:%s:%d", subID, time.Now().UnixNano()), subject, text)
		return err
	})
}

func trim(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// act handles a confirm or unsubscribe link. GET only shows a button; POST (the button, or a mail
// client's one-click unsubscribe) does the work.
func (s *Server) act(w http.ResponseWriter, r *http.Request, kind, slug, host, token string) {
	purpose, verb, doing := subtoken.Confirm, "Confirm subscription", "confirm"
	if kind == "unsubscribe" {
		purpose, verb, doing = subtoken.Unsubscribe, "Unsubscribe", "unsubscribe"
	}
	id, ok := subtoken.Verify(s.Secret, purpose, token)
	if !ok {
		s.message(w, http.StatusNotFound, msgPage{Title: "This link is not valid", Text: "It may have been copied incompletely."})
		return
	}
	self := r.URL.Path
	if r.Method == http.MethodGet {
		text := "Press the button to " + doing + "."
		s.message(w, http.StatusOK, msgPage{Title: verb, Text: text, Button: verb, Action: self})
		return
	}
	var title string
	fn := "status_confirm"
	if kind == "unsubscribe" {
		fn = "status_unsubscribe"
	}
	err := s.Pool.QueryRow(r.Context(), `SELECT page_title FROM `+fn+`($1,$2,$3::uuid)`, slug, host, id).Scan(&title)
	switch {
	case err == nil && kind == "confirm":
		s.message(w, http.StatusOK, msgPage{Title: "You are subscribed", Text: "You will get a message when " + title + " posts an update. Every message has a link to unsubscribe.", Back: back(slug)})
	case err == nil:
		s.message(w, http.StatusOK, msgPage{Title: "You are unsubscribed", Text: "You will not get any more updates from " + title + ".", Back: back(slug)})
	case err == pgx.ErrNoRows && kind == "unsubscribe":
		// Already gone: unsubscribing twice is fine.
		s.message(w, http.StatusOK, msgPage{Title: "You are unsubscribed", Text: "You will not get any more updates.", Back: back(slug)})
	case err == pgx.ErrNoRows:
		s.message(w, http.StatusGone, msgPage{Title: "This link has expired", Text: "Please subscribe again from the status page.", Back: back(slug)})
	default:
		slog.Error("status subscription link", "kind", kind, "err", err)
		s.message(w, http.StatusServiceUnavailable, msgPage{Title: "Please try again later", Text: "We could not process that just now."})
	}
}
