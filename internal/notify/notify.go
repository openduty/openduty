// Package notify is the delivery side: a worker that claims due notification
// rows and dispatches them through adapters. Every vendor-facing adapter lives
// here and nowhere else. It never imports the incident engine; it reads and
// writes the notification queue and incident timeline through SQL only.
package notify

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/openduty/openduty/internal/ackurl"
)

// Notification is a claimed queue row.
type Notification struct {
	ID, OrgID, IncidentID, UserID, ContactMethodID, Kind, Urgency string
	// Purpose is "incident" (a page), "shift_reminder", or "status_confirm" / "status_update" for
	// status page subscribers. Everything but a page has no incident and carries its own Message;
	// a subscriber message has a SubscriberID instead of a person, and a Subject.
	Purpose, Message, SubscriberID, Subject string
	StepIndex, Attempts                     int
	LeaseToken                              string
}

// Message is what a human sees. It carries no more than the incident needs.
type Message struct {
	Title, Body, Urgency, IncidentID string
	ViewURL                          string
	// Subject, when set, is the whole subject line of an email (instead of the "[OpenDuty ...]" form),
	// and UnsubscribeURL turns on the one-click unsubscribe headers. Both are for status subscribers.
	Subject, UnsubscribeURL, ConfirmURL string
	// Action tokens for one-tap ack/snooze/resolve (signed, expiring).
	AckToken, Snooze1hToken, ResolveToken string
	AckURL, Snooze1hURL, ResolveURL       string // confirm-page links (GET shows a button; POST acts)
	ShortAck, ShortSnooze, ShortResolve   string // compact tags for tiny payload limits
}

// Delivery is one send attempt.
type Delivery struct {
	Notification Notification
	Address      string // resolved at delivery time, never stored on the queue row
	Message      Message
}

// Notifier sends one notification through one channel.
type Notifier interface {
	Kind() string
	Send(ctx context.Context, d Delivery) (providerRef string, err error)
}

// Permanent wraps an error that retrying cannot fix (bad address, no adapter).
type Permanent struct{ Err error }

func (p Permanent) Error() string { return p.Err.Error() }
func (p Permanent) Unwrap() error { return p.Err }

// Config is shared by adapters and the message builder.
type Config struct {
	BaseURL      string // public base URL of core, used for links
	Signer       ackurl.Signer
	LinkTTL      time.Duration // default 24h
	HTTP         *http.Client  // default: safe client with 15s timeout
	BlockPrivate bool          // refuse connections to private/loopback addresses (hosted multi-tenant)
	// StatusSingleOrg is true when public status pages live at BaseURL/status/<slug> (single-org
	// mode); otherwise a page is reached only through its custom domain.
	StatusSingleOrg bool
}

func (c Config) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return NewHTTPClient(c.BlockPrivate)
}

func (c Config) linkTTL() time.Duration {
	if c.LinkTTL > 0 {
		return c.LinkTTL
	}
	return 24 * time.Hour
}

// BuildMessage assembles the message and its signed action links.
// ReminderMessage is the text of a shift reminder: low urgency (so nothing rings or repeats), no
// incident and no acknowledge links, with a link to the on-call page.
func (c Config) ReminderMessage(n Notification) Message {
	return Message{Title: "On-call shift starting soon", Body: n.Message, Urgency: "low",
		ViewURL: strings.TrimRight(c.BaseURL, "/") + "/app/oncall/"}
}

func (c Config) BuildMessage(n Notification, title string, now time.Time) Message {
	tok := func(a ackurl.Action) string {
		return c.Signer.Sign(ackurl.Claims{OrgID: n.OrgID, IncidentID: n.IncidentID, UserID: n.UserID, Action: a, Expires: now.Add(c.linkTTL())})
	}
	m := Message{Title: title, Urgency: n.Urgency, IncidentID: n.IncidentID}
	m.Body = fmt.Sprintf("[%s] %s", n.Urgency, title)
	m.ViewURL = c.BaseURL + "/incidents/" + n.IncidentID
	if len(c.Signer.Secret) > 0 {
		m.AckToken, m.Snooze1hToken, m.ResolveToken = tok(ackurl.Ack), tok(ackurl.Snooze1h), tok(ackurl.Resolve)
		m.AckURL, m.Snooze1hURL, m.ResolveURL = c.BaseURL+"/a/"+m.AckToken, c.BaseURL+"/a/"+m.Snooze1hToken, c.BaseURL+"/a/"+m.ResolveToken
		m.ShortAck = c.Signer.ShortSign(n.IncidentID, ackurl.Ack)
		m.ShortSnooze = c.Signer.ShortSign(n.IncidentID, ackurl.Snooze1h)
		m.ShortResolve = c.Signer.ShortSign(n.IncidentID, ackurl.Resolve)
	}
	return m
}

// NewHTTPClient returns an outbound client with timeouts. With blockPrivate it
// refuses to connect to loopback, private, link-local and unspecified
// addresses (checked at dial time, so DNS rebinding cannot bypass it).
func NewHTTPClient(blockPrivate bool) *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second}
	if blockPrivate {
		d.Control = func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
				ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
				return errors.New("notify: destination address is not allowed")
			}
			return nil
		}
	}
	return &http.Client{
		Timeout:       15 * time.Second,
		Transport:     &http.Transport{DialContext: d.DialContext, MaxIdleConns: 20, IdleConnTimeout: 60 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
