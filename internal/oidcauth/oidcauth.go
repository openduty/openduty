// Package oidcauth signs people in through an OpenID Connect identity provider using the
// authorization code flow with PKCE. It does the protocol (redirect, state, nonce, code
// exchange, ID token verification, domain allow-list) and nothing else: deciding which
// account the identity is belongs to the tenancy store.
//
// Everything a browser carries between the redirect and the callback sits in one
// sealed, short-lived cookie, so the server keeps no per-login state.
package oidcauth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/openduty/openduty/internal/sealed"
	"github.com/openduty/openduty/internal/tenancy"
	"golang.org/x/oauth2"
)

// CookieName is the state cookie; it exists only between the redirect and the callback.
const CookieName = "od_oidc"

// TicketCookie carries the one-time ticket from the callback to the page that exchanges it for
// a session. A cookie rather than an address, so the ticket is not in history or a Referer, and
// only the browser that signed in can redeem it (a ticket in a link could be planted on someone else).
const TicketCookie = "od_sso"

const (
	cookiePurpose = "oidc-state"
	cookieTTL     = 10 * time.Minute
	// CallbackPath is where the identity provider sends people back; register this
	// path, joined to the server's base address, as the redirect URI.
	CallbackPath = "/api/v1/auth/oidc/callback"
)

// Config is the operator's settings. Issuer, ClientID and RedirectURL are required.
type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string // empty for a public client (PKCE still applies)
	RedirectURL  string
	Scopes       []string // added to openid, email and profile
	Label        string   // button text; default "Sign in with SSO"

	// AllowedDomains, when set, limits sign-in to email addresses at exactly these domains.
	AllowedDomains []string
	// TrustUnverifiedEmail accepts an email address the provider did not mark as verified.
	// Some providers never send the claim. It lets whoever controls an address at the
	// provider take over the account with that address, so it is off unless chosen.
	TrustUnverifiedEmail bool
	// SigningAlgs limits accepted ID token algorithms; default is the asymmetric ones.
	SigningAlgs []string

	// HTTPClient and Now are for tests.
	HTTPClient *http.Client
	Now        func() time.Time
}

// Error kinds the callback reports; they are the only reasons shown to the browser, so
// nothing the provider (or an attacker) sent is ever echoed back.
var (
	ErrNotConfigured = errors.New("single sign-on is not set up")
	ErrState         = errors.New("sign-in expired or was not started here")
	ErrProvider      = errors.New("the identity provider refused or failed")
	ErrToken         = errors.New("the identity provider's token was not acceptable")
	ErrDomain        = errors.New("that email domain is not allowed")
)

// Provider runs the flow for one configured identity provider.
type Provider struct {
	cfg Config
	key []byte

	mu       sync.Mutex
	prov     *oidc.Provider
	verifier *oidc.IDTokenVerifier
	oauth    oauth2.Config
	failedAt time.Time
}

// New checks the settings. It does not contact the provider, so the server starts even
// when the provider is down; discovery happens on first use and is retried.
func New(cfg Config, signingSecret []byte) (*Provider, error) {
	key := sealed.Key(signingSecret)
	switch {
	case cfg.Issuer == "" || cfg.ClientID == "" || cfg.RedirectURL == "":
		return nil, errors.New("oidc: issuer, client id and redirect url are required")
	case key == nil:
		return nil, errors.New("oidc: OPENDUTY_SIGNING_SECRET is required (it protects the sign-in state cookie)")
	}
	if u, err := url.Parse(cfg.Issuer); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("oidc: issuer %q is not an http(s) address", cfg.Issuer)
	}
	if u, err := url.Parse(cfg.RedirectURL); err != nil || u.Host == "" {
		return nil, fmt.Errorf("oidc: redirect url %q is not an address", cfg.RedirectURL)
	}
	if cfg.Label == "" {
		cfg.Label = "Sign in with SSO"
	}
	if len(cfg.SigningAlgs) == 0 {
		cfg.SigningAlgs = []string{"RS256", "RS384", "RS512", "ES256", "ES384", "ES512", "PS256", "PS384", "PS512", "EdDSA"}
	}
	for i, d := range cfg.AllowedDomains {
		cfg.AllowedDomains[i] = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(d), "@"))
	}
	return &Provider{cfg: cfg, key: key}, nil
}

// Label is the sign-in button text.
func (p *Provider) Label() string { return p.cfg.Label }

func (p *Provider) now() time.Time {
	if p.cfg.Now != nil {
		return p.cfg.Now()
	}
	return time.Now()
}

func (p *Provider) ctx(ctx context.Context) context.Context {
	c := p.cfg.HTTPClient
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Second}
	}
	return oidc.ClientContext(ctx, c)
}

// ready performs discovery once it can. A failure is remembered for ten seconds so a
// down provider does not make every sign-in page wait for a timeout.
func (p *Provider) ready(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.prov != nil {
		return nil
	}
	if !p.failedAt.IsZero() && time.Since(p.failedAt) < 10*time.Second {
		return ErrProvider
	}
	prov, err := oidc.NewProvider(p.ctx(ctx), p.cfg.Issuer)
	if err != nil {
		p.failedAt = time.Now()
		return fmt.Errorf("%w: %v", ErrProvider, err)
	}
	p.prov = prov
	p.verifier = prov.Verifier(&oidc.Config{ClientID: p.cfg.ClientID, SupportedSigningAlgs: p.cfg.SigningAlgs, Now: p.cfg.Now})
	p.oauth = oauth2.Config{
		ClientID: p.cfg.ClientID, ClientSecret: p.cfg.ClientSecret, Endpoint: prov.Endpoint(), RedirectURL: p.cfg.RedirectURL,
		Scopes: append([]string{oidc.ScopeOpenID, "email", "profile"}, p.cfg.Scopes...),
	}
	return nil
}

type flowState struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Next     string `json:"x"`
	Client   string `json:"c"`
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// SafeNext keeps only same-site paths, so a crafted link cannot send a person off-site after signing in.
func SafeNext(next string) string {
	if next == "" || len(next) > 300 || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, "\\") || strings.ContainsAny(next, "\r\n") {
		return ""
	}
	return next
}

// Start returns the provider's address to send the browser to, and sets the state cookie.
// client is "app" (the single-page app) or "web" (the server-rendered pages) and decides where Callback sends the result.
func (p *Provider) Start(ctx context.Context, w http.ResponseWriter, secure bool, next, client string) (string, error) {
	if err := p.ready(ctx); err != nil {
		return "", err
	}
	if client != "web" {
		client = "app"
	}
	st := flowState{State: random(24), Nonce: random(24), Verifier: oauth2.GenerateVerifier(), Next: SafeNext(next), Client: client}
	raw, _ := json.Marshal(st)
	box, err := sealed.Seal(p.key, cookiePurpose, raw, cookieTTL, p.now())
	if err != nil {
		return "", err
	}
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: base64.RawURLEncoding.EncodeToString(box), Path: "/api/v1/auth/oidc/",
		MaxAge: int(cookieTTL.Seconds()), HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode})
	return p.oauth.AuthCodeURL(st.State, oauth2.S256ChallengeOption(st.Verifier), oidc.Nonce(st.Nonce)), nil
}

// Result is a completed, verified sign-in.
type Result struct {
	Profile tenancy.SSOProfile
	Next    string
	Client  string
}

// Callback finishes the flow from the provider's redirect. It clears the state cookie
// whatever the outcome, so a stale one cannot be replayed.
func (p *Provider) Callback(ctx context.Context, w http.ResponseWriter, r *http.Request, secure bool) (Result, error) {
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/api/v1/auth/oidc/", MaxAge: -1, HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode})
	st, err := p.readState(r)
	if err != nil {
		return Result{}, err
	}
	res := Result{Next: st.Next, Client: st.Client}
	q := r.URL.Query()
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(st.State)) != 1 {
		return res, ErrState
	}
	if q.Get("error") != "" || q.Get("code") == "" {
		return res, ErrProvider
	}
	if err := p.ready(ctx); err != nil {
		return res, err
	}
	ctx = p.ctx(ctx)
	tok, err := p.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(st.Verifier))
	if err != nil {
		return res, fmt.Errorf("%w: %v", ErrProvider, err)
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return res, ErrToken
	}
	idt, err := p.verifier.Verify(ctx, raw)
	if err != nil {
		return res, fmt.Errorf("%w: %v", ErrToken, err)
	}
	if subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(st.Nonce)) != 1 {
		return res, fmt.Errorf("%w: nonce", ErrToken)
	}
	var c claims
	if err := idt.Claims(&c); err != nil {
		return res, fmt.Errorf("%w: %v", ErrToken, err)
	}
	if c.Email == "" {
		// Some providers keep the address out of the ID token and serve it from the userinfo endpoint.
		if ui, err := p.prov.UserInfo(ctx, oauth2.StaticTokenSource(tok)); err == nil && ui.Subject == idt.Subject {
			var u claims
			if ui.Claims(&u) == nil {
				c.Email, c.EmailVerified, c.Name = u.Email, u.EmailVerified, firstNonEmpty(c.Name, u.Name)
			}
		}
	}
	prof := tenancy.SSOProfile{Issuer: idt.Issuer, Subject: idt.Subject, Email: strings.TrimSpace(c.Email),
		Name: firstNonEmpty(c.Name, c.PreferredUsername), EmailVerified: bool(c.EmailVerified) || p.cfg.TrustUnverifiedEmail}
	if prof.Subject == "" {
		return res, ErrToken
	}
	if len(p.cfg.AllowedDomains) > 0 && !p.domainAllowed(prof.Email) {
		return res, ErrDomain
	}
	res.Profile = prof
	return res, nil
}

func (p *Provider) domainAllowed(email string) bool {
	at := strings.LastIndex(email, "@")
	if at < 1 {
		return false
	}
	d := strings.ToLower(email[at+1:])
	for _, a := range p.cfg.AllowedDomains {
		if d == a {
			return true
		}
	}
	return false
}

func (p *Provider) readState(r *http.Request) (flowState, error) {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return flowState{}, ErrState
	}
	box, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return flowState{}, ErrState
	}
	raw, err := sealed.Open(p.key, cookiePurpose, box, p.now())
	if err != nil {
		return flowState{}, ErrState
	}
	var st flowState
	if json.Unmarshal(raw, &st) != nil || st.State == "" || st.Nonce == "" || st.Verifier == "" {
		return flowState{}, ErrState
	}
	return st, nil
}

// claims reads the ID token claims this server cares about. Some providers send
// email_verified as the string "true", so it accepts both.
type claims struct {
	Email             string   `json:"email"`
	EmailVerified     flexBool `json:"email_verified"`
	Name              string   `json:"name"`
	PreferredUsername string   `json:"preferred_username"`
}

type flexBool bool

func (b *flexBool) UnmarshalJSON(d []byte) error {
	switch strings.Trim(string(d), `"`) {
	case "true":
		*b = true
	default:
		*b = false
	}
	return nil
}

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}
