// Package api is core's HTTP surface: ingest, acknowledgement callbacks and
// the REST API. Everything here runs through tenancy.Store, so every query is
// scoped by row-level security.
package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/openduty/openduty/internal/relay"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/github"
	"github.com/openduty/openduty/internal/hosted"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/investigate"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/webpush"
)

type Server struct {
	spec    []byte // the OpenAPI description, built with the route table
	agentRL agentLimiter
	streams streamCounter
	settle  atomic.Int64 // event release delay in nanoseconds; zero means the default

	// EventPoll is how often an open event stream looks for new events; a second when zero.
	EventPoll time.Duration

	Store           *tenancy.Store
	PingStore       *tenancy.Store
	PingTimeout     time.Duration
	Engine          *incident.Engine
	Signer          ackurl.Signer
	BroadcastSecret []byte
	Log             *slog.Logger

	// Push is the relay client (nil = push not configured).
	Push *relay.Client
	// WebPush is this instance's Web Push identity (nil = web push not configured).
	WebPush *webpush.Config
	// TwilioAuthToken verifies inbound SMS/voice webhooks (Twilio-compatible providers).
	TwilioAuthToken string
	// Vonage inbound SMS and voice webhooks (account signature secret and the
	// method chosen in the dashboard: md5hash, md5, sha1, sha256 or sha512).
	VonageSignatureSecret, VonageSignatureMethod string
	// Secrets encrypts check credentials (nil: checks cannot carry credentials).
	Secrets *checks.Box
	// StatusSingleOrg is true when public pages are served at /status/<slug>
	// (single-org mode); otherwise only custom hostnames resolve.
	StatusSingleOrg bool
	// StatusSubscribers is true when subscriber links can be signed (a signing secret is set), which
	// subscribing to a status page needs. The admin screens say so when it is not.
	StatusSubscribers bool
	// SlackRooms is true when a Slack bot token is configured, so services can opt in to an incident channel.
	SlackRooms bool

	// SSO is OpenID Connect single sign-on (zero value: off).
	SSO SSO
	// DisablePasswordLogin turns password sign-in off, leaving single sign-on. Only set it
	// when SSO works, or nobody can sign in.
	DisablePasswordLogin bool
	// RegistrationOpen is the startup default for whether visitors may create accounts. An administrator can change
	// it in the app; the stored choice then wins. Off unless the operator asks for it.
	RegistrationOpen bool
	// RegistrationVerifyEmail is the startup default for whether a person who registers must confirm their email
	// address before they can sign in. An administrator can change it in the app; the stored choice then wins. It needs
	// a signing secret and working email delivery, which is why it is off unless the operator asks for it.
	RegistrationVerifyEmail bool
	// RegistrationBlockedDomains are email domains that cannot register (disposable-mail services, for example),
	// in addition to any the administrator adds in the app. A domain also blocks its subdomains.
	RegistrationBlockedDomains []string
	// Captcha, when set, makes sign-up require a token the service accepts (see Captcha).
	Captcha *Captcha
	// TrustProxy makes limits use the last X-Forwarded-For entry (the one a reverse proxy added) as the client address.
	// Set it only behind a proxy you control that sets that header; otherwise anyone could choose their own address.
	TrustProxy bool

	BaseURL         string
	SessionTTL      time.Duration // default 7 days
	WorkflowTargets github.Targets
	GitHub          *github.Handler // nil disables /webhooks/github
	SlackSecret     string          // Slack signing secret for interactivity callbacks

	EmailDomain, EmailBridgeSecret string

	// HostedVerify requires a verified domain before a check may run from a hosted location.
	HostedVerify bool

	// SlackResponseURLOK, when set, also accepts these Slack response URLs (tests point it at a local server).
	SlackResponseURLOK func(*url.URL) bool
	// LookupTXT is for tests; nil uses the system resolver.
	LookupTXT      func(ctx context.Context, name string) ([]string, error)
	RCA            *investigate.LLM // when set, people who can respond may ask for a root-cause draft
	HostedSource   *hosted.Source   // when set, the catalog is read from here and follows edits to its file
	HostedLimits   hosted.Limits    // per-organization caps; zero fields mean the defaults
	Hosted         hosted.Catalog   // shared check locations this instance offers (none by default)
	TelegramSecret string           // value Telegram sends in X-Telegram-Bot-Api-Secret-Token
	TelegramBot    string           // the bot's username without the @, for the one-tap link; empty hides the button
	MaxBody        int64            // default 1 MiB
	Now            func() time.Time
	Extra          func(mux *http.ServeMux) // optional: extra routes (heartbeats, GitHub, ...)
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}
func (s *Server) maxBody() int64 {
	if s.MaxBody > 0 {
		return s.MaxBody
	}
	return 1 << 20
}
func (s *Server) sessionTTL() int {
	if s.SessionTTL > 0 {
		return int(s.SessionTTL.Seconds())
	}
	return 7 * 24 * 3600
}
func (s *Server) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Handler returns the full route table.
func (s *Server) Handler() http.Handler {
	std := http.NewServeMux()
	mux := &routeMux{ServeMux: std}
	s.inboxRoutes(mux)
	// Ingest
	mux.HandleFunc("POST /v2/enqueue", s.handleEnqueue)
	mux.HandleFunc("POST /v1/traces", s.handleOTLP)
	mux.HandleFunc("POST /v1/metrics", s.handleOTLP)
	mux.HandleFunc("POST /api/v1/inbound-email", s.handleInboundEmail)
	mux.HandleFunc("POST /api/v1/alerts", s.handleNativeAlert)
	mux.HandleFunc("POST /api/v1/alertmanager", s.handleAlertmanager)
	// Acknowledgement from the notification itself
	mux.HandleFunc("GET /a/{token}", s.handleActionPage)
	mux.HandleFunc("POST /a/{token}", s.handleActionPerform)
	mux.HandleFunc("POST /webhooks/slack", s.handleSlack)
	mux.HandleFunc("POST /webhooks/telegram", s.handleTelegram)
	mux.HandleFunc("POST /webhooks/github", s.handleGitHub)
	// REST
	s.restRoutes(mux)
	s.authRoutes(mux)
	s.registerRoutes(mux)
	s.pingRoutes(mux)
	s.githubRoutes(mux)
	s.workflowRoutes(mux)
	s.statusRoutes(mux)
	s.agentRoutes(mux)
	s.contactRoutes(mux)
	s.deviceRoutes(mux)
	s.webPushRoutes(mux)
	s.slackRoutes(mux)
	s.changeRoutes(mux)
	s.hostedRoutes(mux)
	s.externalRoutes(mux)
	s.lifecycleRoutes(mux)
	s.rcaRoutes(mux)
	s.telegramRoutes(mux)
	s.exportRoutes(mux)
	s.smsRoutes(mux)
	s.meRoutes(mux)
	s.accountRoutes(mux)
	s.hookRoutes(mux)
	s.broadcastRoutes(mux)
	s.inboundRoutes(mux)
	s.langfuseRoutes(mux)
	s.maintenanceRoutes(mux)
	s.alertRuleRoutes(mux)
	s.sloRoutes(mux)
	s.analyticsRoutes(mux)
	s.onCallRoutes(mux)
	s.icalRoutes(mux)
	s.reminderRoutes(mux)
	s.reliabilityRoutes(mux)
	s.automationRoutes(mux)
	s.mcpRoutes(mux)
	s.contextRoutes(mux)
	s.proposalRoutes(mux)
	s.similarRoutes(mux)
	s.relatedRoutes(mux)
	s.policyUpdateRoutes(mux)
	s.eventRoutes(mux)
	s.evidenceRoutes(mux)
	s.latencyPreviewRoutes(mux)
	s.openAPIRoutes(mux)
	if s.Extra != nil {
		s.Extra(std) // routes added by the caller are not in the API description
	}
	s.spec = buildSpec(mux.patterns)
	return securityHeaders(browserSessions(std))
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func httpErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// decode reads a size-limited JSON body. Unknown fields are allowed because
// compatible senders include many we ignore.
func (s *Server) decode(w http.ResponseWriter, r *http.Request, v any) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.maxBody()))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			httpErr(w, http.StatusRequestEntityTooLarge, "request body too large")
		} else {
			httpErr(w, http.StatusBadRequest, "could not read body")
		}
		return false
	}
	if err := json.Unmarshal(body, v); err != nil {
		httpErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	return true
}

func hashToken(tok string) []byte { h := sha256.Sum256([]byte(tok)); return h[:] }

// bearer extracts a token from Authorization (Bearer or "Token token=") or
// the X-OpenDuty-Token header.
func bearer(r *http.Request) string {
	if h := r.Header.Get("Authorization"); h != "" {
		h = strings.TrimSpace(h)
		switch {
		case strings.HasPrefix(strings.ToLower(h), "bearer "):
			return strings.TrimSpace(h[7:])
		case strings.HasPrefix(strings.ToLower(h), "token token="):
			return strings.TrimSpace(h[12:])
		}
	}
	return r.Header.Get("X-OpenDuty-Token")
}

// resolveService authenticates an ingest token. The org comes from the token,
// never from the payload: an alert cannot assert its own tenant.
func (s *Server) resolveService(ctx context.Context, token string) (org, svc string, ok bool, err error) {
	if token == "" {
		return "", "", false, nil
	}
	return s.Store.ResolveIngestToken(ctx, hashToken(token))
}

func hmacHex(secret, msg string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(msg))
	return hex.EncodeToString(m.Sum(nil))
}

// decodeBody is decode for handlers that already have the request but no
// ResponseWriter (REST handlers run inside the tenant-transaction wrapper).
func decodeBody(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	if len(b) == 0 {
		return errors.New("empty body")
	}
	return json.Unmarshal(b, v)
}
