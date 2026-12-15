package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/openduty/openduty/internal/webpush"
)

// AddressGone is a permanent failure that also says the contact method itself is dead (a web push
// subscription the push service no longer knows). The worker removes the contact method.
type AddressGone struct{ Err error }

func (g AddressGone) Error() string { return g.Err.Error() }
func (g AddressGone) Unwrap() error { return Permanent{g.Err} }

// WebPush delivers a page to a browser the person subscribed from the web app. The message is encrypted
// for that browser alone, so the push service sees only that something was sent.
//
// What it carries: the incident id, its title (cut to 140 characters), the urgency, a link into the app
// and, when this instance signs links, the acknowledge and snooze paths. The service worker cannot hold a
// login, so one tap on "Acknowledge" posts to the same signed link a chat message would carry.
//
// Like every push channel it is never a person's only way of being reached (the API enforces that for
// rules), and a failure is an ordinary delivery failure that the next rule in their plan covers.
type WebPush struct {
	WP *webpush.Config
}

func (WebPush) Kind() string { return "webpush" }

// Payload is the JSON the service worker (web/public/sw.js) reads.
type webPushPayload struct {
	V        int    `json:"v"`
	Incident string `json:"incident"`
	Urgency  string `json:"urgency"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	Ack      string `json:"ack,omitempty"`
	Snooze   string `json:"snooze,omitempty"`
}

const maxPushTitle = 140

func cutTitle(s string) string {
	if utf8.RuneCountInString(s) <= maxPushTitle {
		return s
	}
	r := []rune(s)
	return string(r[:maxPushTitle-1]) + "…"
}

func (w WebPush) Send(ctx context.Context, d Delivery) (string, error) {
	if w.WP == nil {
		return "", Permanent{errors.New("web push is not configured")}
	}
	m := d.Message
	if m.IncidentID == "" {
		return "", Permanent{errors.New("web push only carries incident pages")}
	}
	sub, err := w.WP.ParseAddress(d.Address)
	if err != nil {
		return "", Permanent{fmt.Errorf("stored web push subscription is not valid: %w", err)}
	}
	p := webPushPayload{V: 1, Incident: m.IncidentID, Urgency: m.Urgency, Title: cutTitle(m.Title),
		URL: "/app/incidents/detail/?id=" + m.IncidentID}
	if d.Notification.OrgID != "" {
		p.URL += "&org=" + d.Notification.OrgID
	}
	if m.AckToken != "" {
		p.Ack = "/a/" + m.AckToken
	}
	if m.Snooze1hToken != "" {
		p.Snooze = "/a/" + m.Snooze1hToken
	}
	body, _ := json.Marshal(p)
	urgency, ttl := "normal", 6*time.Hour
	if m.Urgency == "high" {
		urgency, ttl = "high", time.Hour // a page that arrives hours late is worse than none
	}
	switch err := w.WP.Send(ctx, sub, body, urgency, ttl); {
	case err == nil:
		return "", nil
	case errors.Is(err, webpush.ErrGone):
		if !sub.Settled(w.WP.Clock()) {
			// Not believed yet: a push service can say "gone" about a subscription made moments ago.
			// An ordinary, retryable failure: the worker tries again with backoff and keeps the device.
			return "", errors.New("the push service does not recognise this new subscription yet")
		}
		return "", AddressGone{errors.New("the browser's push subscription has expired; it was removed")}
	case errors.Is(err, webpush.ErrRejected):
		return "", Permanent{err}
	default:
		return "", err
	}
}
