package api

import (
	"context"
	"encoding/base32"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/oidcauth"
	"github.com/openduty/openduty/internal/oidcauth/oidctest"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/totp"
	"github.com/openduty/openduty/internal/web"
)

const authSecret = "api-auth-test-secret"

// secured gives the env's store a signing secret and a clock the test controls.
func (e *env) secured() *time.Time {
	e.store.SetSigningSecret([]byte(authSecret))
	now := time.Unix(1_800_000_000, 0)
	e.store.SetClock(func() time.Time { return now })
	return &now
}

// newMember adds a member with the given role and signs them in.
func (e *env) newMember(role string) (id, email, token string) {
	e.t.Helper()
	ctx := context.Background()
	email = uniq(role) + "@x.test"
	uid, err := e.store.Register(ctx, e.org, email, strings.ToUpper(role[:1])+role[1:], "correct-horse-1")
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1,$2,$3)`, uid, e.org, role)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	var l struct{ Token string }
	e.call("POST", "/api/v1/auth/login", "", map[string]any{"email": email, "password": "correct-horse-1"}, 200, &l)
	return uid, email, l.Token
}

type tfClient struct {
	e      *env
	now    *time.Time
	token  string
	email  string
	secret []byte
}

func (c *tfClient) code() string { return totp.Code(c.secret, totp.Step(*c.now)) }
func (c *tfClient) next()        { *c.now = c.now.Add(totp.Period * time.Second) }

// enrol turns two-factor on through the API and returns the recovery codes.
func (c *tfClient) enrol() []string {
	c.e.t.Helper()
	var setup struct{ Secret, URI string }
	c.e.call("POST", "/api/v1/me/two-factor/setup", c.token, nil, 200, &setup)
	c.secret, _ = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(setup.Secret)
	var out struct {
		Codes []string `json:"recovery_codes"`
	}
	c.e.call("POST", "/api/v1/me/two-factor/enable", c.token, map[string]any{"code": c.code()}, 200, &out)
	return out.Codes
}

func (c *tfClient) password(wantStatus int, out any) {
	c.e.call("POST", "/api/v1/auth/login", "", map[string]any{"email": c.email, "password": "correct-horse-1"}, wantStatus, out)
}

type errBody struct{ Error, Code string }

func TestTwoFactorLoginOverTheAPI(t *testing.T) {
	e := newEnv(t)
	now := e.secured()
	c := &tfClient{e: e, now: now, token: e.token, email: e.email}

	var st tenancy.TwoFactorStatus
	e.call("GET", "/api/v1/me/two-factor", e.token, nil, 200, &st)
	if !st.Available || st.Enabled {
		t.Fatalf("%+v", st)
	}
	// Setup is private to the signed-in person, and works for any role.
	e.call("GET", "/api/v1/me/two-factor", "", nil, 401, nil)
	e.call("POST", "/api/v1/me/two-factor/setup", "", nil, 401, nil)

	// A wrong code during setup is a 400, and the session survives it (a 401 would sign the person out).
	var setup struct{ Secret, URI string }
	e.call("POST", "/api/v1/me/two-factor/setup", e.token, nil, 200, &setup)
	if !strings.HasPrefix(setup.URI, "otpauth://totp/") || !strings.Contains(setup.URI, setup.Secret) {
		t.Fatalf("%+v", setup)
	}
	c.secret, _ = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(setup.Secret)
	bad := "000000"
	if bad == c.code() {
		bad = "111111"
	}
	var eb errBody
	e.call("POST", "/api/v1/me/two-factor/enable", e.token, map[string]any{"code": bad}, 400, &eb)
	e.call("GET", "/api/v1/me", e.token, nil, 200, nil)
	e.call("POST", "/api/v1/auth/login", "", map[string]any{"email": e.email, "password": "correct-horse-1"}, 200, nil) // not gated yet
	var rc struct {
		Codes []string `json:"recovery_codes"`
	}
	e.call("POST", "/api/v1/me/two-factor/enable", e.token, map[string]any{"code": c.code()}, 200, &rc)
	if len(rc.Codes) != 10 {
		t.Fatalf("%v", rc.Codes)
	}
	e.call("POST", "/api/v1/me/two-factor/setup", e.token, nil, 409, nil) // cannot be restarted while on
	e.call("POST", "/api/v1/me/two-factor/enable", e.token, map[string]any{"code": c.code()}, 409, nil)
	e.call("GET", "/api/v1/me/two-factor", e.token, nil, 200, &st)
	if !st.Enabled || st.RecoveryLeft != 10 {
		t.Fatalf("%+v", st)
	}

	// A correct password now yields a challenge and no session.
	var step struct {
		Required  bool   `json:"two_factor_required"`
		Challenge string `json:"challenge"`
		Token     string `json:"token"`
	}
	c.password(200, &step)
	if !step.Required || step.Challenge == "" || step.Token != "" {
		t.Fatalf("%+v", step)
	}
	// The challenge is not a session.
	e.call("GET", "/api/v1/me", step.Challenge, nil, 401, nil)
	e.call("POST", "/api/v1/auth/login", "", map[string]any{"email": e.email, "password": "wrong"}, 401, nil)

	post := func(challenge, code string, want int, out any) {
		t.Helper()
		e.call("POST", "/api/v1/auth/login/2fa", "", map[string]any{"challenge": challenge, "code": code}, want, out)
	}
	c.next()
	post(step.Challenge, bad, 401, &eb)
	if eb.Code != "invalid_code" {
		t.Fatalf("%+v", eb)
	}
	var sess struct{ Token string }
	post(step.Challenge, c.code(), 200, &sess)
	e.call("GET", "/api/v1/me", sess.Token, nil, 200, nil)
	// Spent challenge, unknown challenge: the screen is told to start again.
	post(step.Challenge, c.code(), 401, &eb)
	if eb.Code != "challenge_expired" {
		t.Fatalf("%+v", eb)
	}
	post("made-up", c.code(), 401, &eb)
	if eb.Code != "challenge_expired" {
		t.Fatalf("%+v", eb)
	}
	// A code works once, even with a fresh challenge.
	c.password(200, &step)
	post(step.Challenge, c.code(), 401, &eb)
	// Recovery codes get in too, once each.
	c.password(200, &step)
	post(step.Challenge, strings.ToLower(rc.Codes[0]), 200, &sess)
	c.password(200, &step)
	post(step.Challenge, rc.Codes[0], 401, nil)

	// Five wrong codes in a row lock attempts, and say when to come back. (The failed recovery code
	// just above already counts as the first.)
	c.password(200, &step)
	for i := 0; i < 3; i++ {
		post(step.Challenge, bad, 401, nil)
	}
	e.call("POST", "/api/v1/auth/login/2fa", "", map[string]any{"challenge": step.Challenge, "code": bad}, 429, &eb)
	if eb.Code != "locked" {
		t.Fatalf("%+v", eb)
	}
	e.ownerExec(func(cn *pgx.Conn) {
		if _, err := cn.Exec(context.Background(), `UPDATE user_totp SET locked_until = now() - interval '1 second' WHERE user_id = $1::uuid`, e.user); err != nil {
			t.Fatal(err)
		}
	})
	c.next()
	c.password(200, &step)
	post(step.Challenge, c.code(), 200, &sess)
}

func TestTwoFactorManagementNeedsACode(t *testing.T) {
	e := newEnv(t)
	now := e.secured()
	_, email, tok := e.newMember("responder")
	c := &tfClient{e: e, now: now, token: tok, email: email}
	rc := c.enrol()
	c.next()

	// Wrong code: 400, and nothing changes. The session stays valid.
	for _, path := range []string{"/api/v1/me/two-factor/recovery-codes", "/api/v1/me/two-factor/disable"} {
		e.call("POST", path, tok, map[string]any{"code": "123456"}, 400, nil)
		e.call("POST", path, tok, map[string]any{}, 400, nil)
		e.call("POST", path, "", map[string]any{"code": c.code()}, 401, nil)
	}
	var st tenancy.TwoFactorStatus
	e.call("GET", "/api/v1/me/two-factor", tok, nil, 200, &st)
	if !st.Enabled {
		t.Fatal("a wrong code changed something")
	}
	var fresh struct {
		Codes []string `json:"recovery_codes"`
	}
	e.call("POST", "/api/v1/me/two-factor/recovery-codes", tok, map[string]any{"code": c.code()}, 200, &fresh)
	if len(fresh.Codes) != 10 || fresh.Codes[0] == rc[0] {
		t.Fatalf("%v", fresh.Codes)
	}
	// Disabling takes a recovery code as well as an app code.
	e.call("POST", "/api/v1/me/two-factor/disable", tok, map[string]any{"code": fresh.Codes[1]}, 200, nil)
	e.call("GET", "/api/v1/me/two-factor", tok, nil, 200, &st)
	if st.Enabled || st.RecoveryLeft != 0 {
		t.Fatalf("%+v", st)
	}
	var l struct{ Token string }
	c.password(200, &l)
	if l.Token == "" {
		t.Fatal("still gated after disabling")
	}
}

func TestTwoFactorUnavailableWithoutASigningSecret(t *testing.T) {
	e := newEnv(t) // no signing secret on this store
	var st tenancy.TwoFactorStatus
	e.call("GET", "/api/v1/me/two-factor", e.token, nil, 200, &st)
	if st.Available {
		t.Fatal("available without a secret")
	}
	e.call("POST", "/api/v1/me/two-factor/setup", e.token, nil, 503, nil)
	var cfg struct {
		TwoFactor bool `json:"two_factor"`
		Password  bool
		SSO       struct{ Enabled bool }
	}
	e.call("GET", "/api/v1/auth/config", "", nil, 200, &cfg)
	if cfg.TwoFactor || !cfg.Password || cfg.SSO.Enabled {
		t.Fatalf("%+v", cfg)
	}
}

func TestPasswordLoginCanBeTurnedOff(t *testing.T) {
	e := newEnv(t)
	e.s.DisablePasswordLogin = true
	var eb errBody
	e.call("POST", "/api/v1/auth/login", "", map[string]any{"email": e.email, "password": "correct-horse-1"}, 403, &eb)
	if eb.Code != "password_disabled" {
		t.Fatalf("%+v", eb)
	}
	e.call("POST", "/api/v1/auth/login/2fa", "", map[string]any{"challenge": "x", "code": "123456"}, 403, nil)
	var cfg struct{ Password bool }
	e.call("GET", "/api/v1/auth/config", "", nil, 200, &cfg)
	if cfg.Password {
		t.Fatal("config still offers passwords")
	}
	// Sessions that exist keep working.
	e.call("GET", "/api/v1/me", e.token, nil, 200, nil)
}

func TestMemberAdministration(t *testing.T) {
	e := newEnv(t)
	e.secured()
	adminID, _, admin := e.newMember("admin")
	respID, _, resp := e.newMember("responder")
	viewID, _, view := e.newMember("viewer")
	type member struct {
		ID, Role  string
		TwoFactor *bool `json:"two_factor"`
	}
	list := func(tok string) (out struct{ Members []member }) {
		e.call("GET", "/api/v1/members", tok, nil, 200, &out)
		return
	}
	role := func(id string) string {
		for _, m := range list(e.token).Members {
			if m.ID == id {
				return m.Role
			}
		}
		return ""
	}

	// Only people who can manage change roles.
	e.call("PATCH", "/api/v1/members/"+viewID, resp, map[string]any{"role": "responder"}, 403, nil)
	e.call("PATCH", "/api/v1/members/"+viewID, view, map[string]any{"role": "admin"}, 403, nil)
	e.call("PATCH", "/api/v1/members/"+viewID, "", map[string]any{"role": "responder"}, 401, nil)
	e.call("PATCH", "/api/v1/members/"+viewID, admin, map[string]any{"role": "responder"}, 200, nil)
	if role(viewID) != "responder" {
		t.Fatal("the role did not change")
	}
	e.call("PATCH", "/api/v1/members/"+viewID, admin, map[string]any{"role": "superuser"}, 400, nil)
	e.call("PATCH", "/api/v1/members/"+viewID, admin, map[string]any{}, 400, nil)
	e.call("PATCH", "/api/v1/members/not-a-uuid", admin, map[string]any{"role": "viewer"}, 400, nil)
	e.call("PATCH", "/api/v1/members/00000000-0000-0000-0000-000000000000", admin, map[string]any{"role": "viewer"}, 404, nil)
	// An administrator cannot make an owner, nor touch one. An owner can.
	e.call("PATCH", "/api/v1/members/"+viewID, admin, map[string]any{"role": "owner"}, 403, nil)
	e.call("PATCH", "/api/v1/members/"+e.user, admin, map[string]any{"role": "viewer"}, 403, nil)
	e.call("DELETE", "/api/v1/members/"+e.user, admin, nil, 403, nil)
	e.call("DELETE", "/api/v1/members/"+e.user+"/two-factor", admin, nil, 403, nil)
	if role(e.user) != "owner" {
		t.Fatal("an administrator changed an owner")
	}
	// The last owner cannot be demoted or removed, and nobody removes themselves.
	e.call("PATCH", "/api/v1/members/"+e.user, e.token, map[string]any{"role": "admin"}, 409, nil)
	e.call("DELETE", "/api/v1/members/"+e.user, e.token, nil, 400, nil)
	e.call("PATCH", "/api/v1/members/"+viewID, e.token, map[string]any{"role": "owner"}, 200, nil)
	e.call("PATCH", "/api/v1/members/"+e.user, e.token, map[string]any{"role": "admin"}, 200, nil) // there is another owner now
	e.call("PATCH", "/api/v1/members/"+e.user, e.token, map[string]any{"role": "owner"}, 403, nil) // no longer an owner themselves
	// Removing a member ends their access.
	e.call("DELETE", "/api/v1/members/"+respID, admin, nil, 200, nil)
	e.call("DELETE", "/api/v1/members/"+respID, admin, nil, 404, nil)
	if role(respID) != "" {
		t.Fatal("member still listed")
	}
	e.call("GET", "/api/v1/incidents", resp, nil, 400, nil) // no organization any more
	_ = adminID
}

func TestResettingSomeonesTwoFactor(t *testing.T) {
	e := newEnv(t)
	now := e.secured()
	admin := func() string { _, _, t := e.newMember("admin"); return t }()
	respID, respEmail, resp := e.newMember("responder")
	_, _, other := e.newMember("responder")
	c := &tfClient{e: e, now: now, token: resp, email: respEmail}
	c.enrol()

	// The team list tells managers who has two-factor, and nobody else.
	type member struct {
		ID        string
		TwoFactor *bool `json:"two_factor"`
	}
	var asAdmin, asResponder struct{ Members []member }
	e.call("GET", "/api/v1/members", admin, nil, 200, &asAdmin)
	e.call("GET", "/api/v1/members", other, nil, 200, &asResponder)
	for _, m := range asAdmin.Members {
		if m.TwoFactor == nil {
			t.Fatal("a manager does not see two-factor state")
		}
		if m.ID == respID && !*m.TwoFactor {
			t.Fatal("two-factor not shown as on")
		}
	}
	for _, m := range asResponder.Members {
		if m.TwoFactor != nil {
			t.Fatal("two-factor state shown to a member who cannot manage")
		}
	}
	// A setup that was started but not finished is not "on".
	pendID, pendEmail, pend := e.newMember("responder")
	pc := &tfClient{e: e, now: now, token: pend, email: pendEmail}
	e.call("POST", "/api/v1/me/two-factor/setup", pend, nil, 200, nil)
	_ = pc
	e.call("GET", "/api/v1/members", admin, nil, 200, &asAdmin)
	for _, m := range asAdmin.Members {
		if m.ID == pendID && *m.TwoFactor {
			t.Fatal("a half-finished setup is shown as two-factor on")
		}
	}
	// Only managers reset it.
	e.call("DELETE", "/api/v1/members/"+respID+"/two-factor", other, nil, 403, nil)
	e.call("DELETE", "/api/v1/members/"+respID+"/two-factor", resp, nil, 403, nil)
	e.call("DELETE", "/api/v1/members/00000000-0000-0000-0000-000000000000/two-factor", admin, nil, 404, nil)
	var step struct {
		Required bool `json:"two_factor_required"`
	}
	c.password(200, &step)
	if !step.Required {
		t.Fatal("not gated")
	}
	e.call("DELETE", "/api/v1/members/"+respID+"/two-factor", admin, nil, 200, nil)
	var l struct{ Token string }
	c.password(200, &l)
	if l.Token == "" {
		t.Fatal("still gated after the reset")
	}

	// Someone who also belongs to another organization is not reset from here.
	c.enrol()
	c.next()
	otherOrg, err := e.store.CreateOrg(context.Background(), "Elsewhere", uniq("else"))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.InTenant(context.Background(), otherOrg, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(context.Background(), `INSERT INTO membership (user_id, org_id, role) VALUES ($1,$2,'viewer')`, respID, otherOrg)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.call("DELETE", "/api/v1/members/"+respID+"/two-factor", admin, nil, 409, nil)
	c.password(200, &step)
	if !step.Required {
		t.Fatal("two-factor was removed for someone who belongs to another organization")
	}
}

// ---- single sign-on ----

type ssoEnv struct {
	e   *env
	idp *oidctest.IdP
	c   *http.Client // a browser: keeps cookies, never follows redirects
	web string
}

// newSSO turns single sign-on on for the env, against a fake provider, and serves the plain pages too.
func newSSO(t *testing.T, e *env, tweak func(*oidcauth.Config)) *ssoEnv {
	t.Helper()
	e.secured()
	idp := oidctest.New(t)
	mux := http.NewServeMux()
	ui := httptest.NewServer(mux)
	t.Cleanup(ui.Close)
	cfg := oidcauth.Config{Issuer: idp.Issuer(), ClientID: "od-client", ClientSecret: idp.Secret, RedirectURL: ui.URL + oidcauth.CallbackPath}
	if tweak != nil {
		tweak(&cfg)
	}
	p, err := oidcauth.New(cfg, []byte(authSecret))
	if err != nil {
		t.Fatal(err)
	}
	e.s.SSO = SSO{Provider: p}
	mux.Handle("/", e.s.Handler())
	(&web.Server{Store: e.store, Engine: e.s.Engine, BaseURL: ui.URL, Classic: true, SSOLabel: p.Label()}).Routes(mux)
	jar, _ := cookiejar.New(nil)
	return &ssoEnv{e: e, idp: idp, web: ui.URL, c: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (s *ssoEnv) get(rawurl string) *http.Response {
	s.e.t.Helper()
	resp, err := s.c.Get(rawurl)
	if err != nil {
		s.e.t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

// signIn runs the whole browser leg and returns the address the callback redirected to.
func (s *ssoEnv) signIn(start string, mutate func(map[string]any, *oidctest.Grant)) *http.Response {
	s.e.t.Helper()
	r := s.get(s.web + start)
	if r.StatusCode != 302 {
		s.e.t.Fatalf("start: %d", r.StatusCode)
	}
	loc := r.Header.Get("Location")
	if !strings.HasPrefix(loc, s.idp.Issuer()+"/authorize") {
		return r // went straight to an error page
	}
	cb := s.idp.Authorize(loc, mutate)
	return s.get(cb.String())
}

func (s *ssoEnv) exchange(want int, out any) {
	s.e.t.Helper()
	req, _ := http.NewRequest("POST", s.web+"/api/v1/auth/oidc/exchange", strings.NewReader(`{}`))
	resp, err := s.c.Do(req)
	if err != nil {
		s.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		s.e.t.Fatalf("exchange: %d, want %d", resp.StatusCode, want)
	}
	if out != nil {
		_ = decodeJSON(resp.Body, out)
	}
}

func TestSingleSignOnEndToEnd(t *testing.T) {
	e := newEnv(t)
	s := newSSO(t, e, nil)
	var cfg struct {
		Password bool
		SSO      struct {
			Enabled  bool
			Label    string
			StartURL string `json:"start_url"`
		}
	}
	e.call("GET", "/api/v1/auth/config", "", nil, 200, &cfg)
	if !cfg.SSO.Enabled || cfg.SSO.Label != "Sign in with SSO" || cfg.SSO.StartURL != "/api/v1/auth/oidc/start" || !cfg.Password {
		t.Fatalf("%+v", cfg)
	}

	// An existing account with the same verified address is matched, then remembered by subject.
	r := s.signIn("/api/v1/auth/oidc/start?next=/oncall/", func(c map[string]any, _ *oidctest.Grant) {
		c["email"] = strings.ToUpper(e.email)
		c["sub"] = "sub-" + e.user
	})
	loc, _ := url.Parse(r.Header.Get("Location"))
	if r.StatusCode != 302 || loc.Path != "/app/login/" || loc.Query().Get("sso") != "1" || loc.Query().Get("next") != "/oncall/" || loc.Query().Get("ticket") != "" {
		t.Fatalf("callback redirect: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	if strings.Contains(r.Header.Get("Location"), "ticket") || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("the ticket must not be in the address")
	}
	var sess struct{ Token string }
	s.exchange(200, &sess)
	var me struct {
		User struct{ ID, Email string }
		Role string
	}
	e.call("GET", "/api/v1/me", sess.Token, nil, 200, &me)
	if me.User.ID != e.user || me.Role != "owner" {
		t.Fatalf("%+v", me)
	}
	// The ticket is gone with the first exchange; there is nothing to replay.
	s.exchange(401, nil)
	// Next time the subject is enough, even if the address changed or is unverified.
	s.signIn("/api/v1/auth/oidc/start", func(c map[string]any, _ *oidctest.Grant) {
		c["email"], c["email_verified"], c["sub"] = "renamed@example.test", false, "sub-"+e.user
	})
	s.exchange(200, &sess)
	e.call("GET", "/api/v1/me", sess.Token, nil, 200, nil)

	// A stranger gets no account when creation is off, and an unverified address links to nothing.
	r = s.signIn("/api/v1/auth/oidc/start", func(c map[string]any, _ *oidctest.Grant) {
		c["email"], c["sub"] = "stranger@example.test", "sub-stranger"
	})
	if l := r.Header.Get("Location"); l != "/app/login/?sso_error=denied" {
		t.Fatalf("%s", l)
	}
	r = s.signIn("/api/v1/auth/oidc/start", func(c map[string]any, _ *oidctest.Grant) {
		c["email"], c["email_verified"], c["sub"] = e.email, false, "sub-impostor"
	})
	if l := r.Header.Get("Location"); l != "/app/login/?sso_error=denied" {
		t.Fatalf("an unverified address matched an account: %s", l)
	}
	s.exchange(401, nil)
}

func TestSingleSignOnRefusals(t *testing.T) {
	e := newEnv(t)
	s := newSSO(t, e, func(c *oidcauth.Config) { c.AllowedDomains = []string{"example.test"} })
	valid := func(c map[string]any, _ *oidctest.Grant) { c["email"], c["sub"] = e.email, "sub-"+e.user }
	_ = valid
	// Domain not allowed.
	if l := s.signIn("/api/v1/auth/oidc/start", func(c map[string]any, _ *oidctest.Grant) { c["email"], c["sub"] = "ann@evil.test", "s1" }).Header.Get("Location"); l != "/app/login/?sso_error=domain" {
		t.Fatalf("%s", l)
	}
	// A forged token is a plain failure; the provider's words are never shown.
	for name, mut := range map[string]func(map[string]any, *oidctest.Grant){
		"wrong audience": func(c map[string]any, _ *oidctest.Grant) { c["aud"] = "other" },
		"forged key":     func(_ map[string]any, g *oidctest.Grant) { g.Mode = "otherkey" },
		"alg none":       func(_ map[string]any, g *oidctest.Grant) { g.Mode = "none" },
	} {
		if l := s.signIn("/api/v1/auth/oidc/start", mut).Header.Get("Location"); l != "/app/login/?sso_error=failed" {
			t.Errorf("%s: %s", name, l)
		}
	}
	s.exchange(401, nil)
	// A callback nobody started in this browser (login CSRF) and one with the provider's error.
	other := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r1 := s.get(s.web + "/api/v1/auth/oidc/start")
	cb := s.idp.Authorize(r1.Header.Get("Location"), nil)
	resp, err := other.Get(cb.String()) // a different browser: no state cookie
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if l := resp.Header.Get("Location"); l != "/app/login/?sso_error=expired" {
		t.Fatalf("%s", l)
	}
	r2 := s.get(s.web + "/api/v1/auth/oidc/start")
	u, _ := url.Parse(r2.Header.Get("Location"))
	if l := s.get(s.web + oidcauth.CallbackPath + "?error=access_denied&state=" + u.Query().Get("state")).Header.Get("Location"); l != "/app/login/?sso_error=provider" {
		t.Fatalf("%s", l)
	}
	// A cookie without a ticket, or someone else's ticket pasted in the body, gets nothing.
	req, _ := http.NewRequest("POST", s.web+"/api/v1/auth/oidc/exchange", strings.NewReader(`{"ticket":"anything"}`))
	if resp, err := other.Do(req); err != nil || resp.StatusCode != 401 {
		t.Fatalf("exchange without the cookie: %v %v", resp, err)
	}
}

func TestSingleSignOnCanCreateAccounts(t *testing.T) {
	e := newEnv(t)
	s := newSSO(t, e, func(c *oidcauth.Config) { c.AllowedDomains = []string{"example.test"} })
	s.e.s.SSO.AutoCreate, s.e.s.SSO.OrgID, s.e.s.SSO.Role = true, e.org, "responder"
	r := s.signIn("/api/v1/auth/oidc/start", func(c map[string]any, _ *oidctest.Grant) {
		c["email"], c["sub"], c["name"] = uniq("new")+"@example.test", "sub-new", "Nia New"
	})
	if r.Header.Get("Location") != "/app/login/?sso=1" {
		t.Fatalf("%s", r.Header.Get("Location"))
	}
	var sess struct{ Token string }
	s.exchange(200, &sess)
	var me struct {
		User struct{ Name string }
		Role string
		Can  struct{ Respond, Manage bool }
	}
	e.call("GET", "/api/v1/me", sess.Token, nil, 200, &me)
	if me.User.Name != "Nia New" || me.Role != "responder" || !me.Can.Respond || me.Can.Manage {
		t.Fatalf("%+v", me)
	}
	// Still bound by the domain list, and by verified addresses.
	if l := s.signIn("/api/v1/auth/oidc/start", func(c map[string]any, _ *oidctest.Grant) { c["email"], c["sub"] = "x@evil.test", "sub-evil" }).Header.Get("Location"); l != "/app/login/?sso_error=domain" {
		t.Fatalf("%s", l)
	}
	if l := s.signIn("/api/v1/auth/oidc/start", func(c map[string]any, _ *oidctest.Grant) {
		c["email"], c["sub"], c["email_verified"] = uniq("u")+"@example.test", "sub-unv", false
	}).Header.Get("Location"); l != "/app/login/?sso_error=denied" {
		t.Fatalf("an unverified address created an account: %s", l)
	}
}

func TestSingleSignOnNextAndOtherPages(t *testing.T) {
	e := newEnv(t)
	s := newSSO(t, e, nil)
	mut := func(c map[string]any, _ *oidctest.Grant) { c["email"], c["sub"] = e.email, "sub-"+e.user }
	// Only same-site paths survive the round trip.
	for in, want := range map[string]string{"/incidents/": "/incidents/", "//evil.example": "", "https://evil.example/": "", "/x\r\nSet-Cookie: a=b": ""} {
		r := s.signIn("/api/v1/auth/oidc/start?next="+url.QueryEscape(in), mut)
		loc, _ := url.Parse(r.Header.Get("Location"))
		if got := loc.Query().Get("next"); got != want {
			t.Errorf("next %q came back as %q", in, got)
		}
		s.exchange(200, nil)
	}
	// The plain pages: the callback lands on /login/sso, which swaps the ticket cookie for a session.
	r := s.signIn("/api/v1/auth/oidc/start?client=web", mut)
	if r.Header.Get("Location") != "/login/sso" {
		t.Fatalf("%s", r.Header.Get("Location"))
	}
	if resp := s.get(s.web + "/login/sso"); resp.StatusCode != 303 || resp.Header.Get("Location") != "/" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp := s.get(s.web + "/"); resp.StatusCode != 200 {
		t.Fatalf("signed in to the plain pages: %d", resp.StatusCode)
	}
	if resp := s.get(s.web + "/login/sso"); resp.StatusCode != 401 {
		t.Fatalf("the ticket worked twice on the plain pages: %d", resp.StatusCode)
	}
	// Errors on the plain pages go to its own login page, and only fixed messages are shown.
	r = s.signIn("/api/v1/auth/oidc/start?client=web", func(c map[string]any, _ *oidctest.Grant) { c["email"], c["sub"] = "who@example.test", "nobody" })
	if r.Header.Get("Location") != "/login?sso_error=denied" {
		t.Fatalf("%s", r.Header.Get("Location"))
	}
	b := newBrowserAt(t, s.web)
	if code, body, _ := b.do("GET", "/login?sso_error=denied", nil, ""); code != 200 || !strings.Contains(body, "no account for that sign-in") || !strings.Contains(body, "Sign in with SSO") {
		t.Fatalf("%d %s", code, body)
	}
	if _, body, _ := b.do("GET", "/login?sso_error=%3Cscript%3Ealert(1)%3C/script%3E", nil, ""); strings.Contains(body, "<script>alert") {
		t.Fatal("an arbitrary error text was shown")
	}
	// SSO that is switched off.
	e.s.SSO = SSO{}
	if l := s.get(s.web + "/api/v1/auth/oidc/start").Header.Get("Location"); l != "/app/login/?sso_error=not_configured" {
		t.Fatalf("%s", l)
	}
}

func newBrowserAt(t *testing.T, base string) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, base: base, c: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// ---- the plain pages ----

func TestPlainLoginPagesAskForTheSecondFactor(t *testing.T) {
	e := newEnv(t)
	now := e.secured()
	c := &tfClient{e: e, now: now, token: e.token, email: e.email}
	c.enrol()
	c.next()
	b := newBrowser(t, e)

	code, body, _ := b.do("POST", "/login", url.Values{"email": {e.email}, "password": {"correct-horse-1"}}, b.base)
	if code != 200 || !strings.Contains(body, `name="challenge"`) || !strings.Contains(body, "authenticator") {
		t.Fatalf("%d %s", code, body)
	}
	if code, _, _ := b.do("GET", "/", nil, ""); code != 303 {
		t.Fatalf("a password alone opened the plain pages: %d", code)
	}
	ch := between(body, `name="challenge" value="`, `"`)
	if code, body, _ := b.do("POST", "/login/2fa", url.Values{"challenge": {ch}, "code": {"123456"}}, "https://evil.example"); code != 403 {
		t.Fatalf("cross-origin second step: %d %s", code, body)
	}
	if code, body, _ := b.do("POST", "/login/2fa", url.Values{"challenge": {ch}, "code": {"000001"}}, b.base); code != 401 || !strings.Contains(body, "not right") || !strings.Contains(body, ch) {
		t.Fatalf("wrong code: %d %s", code, body)
	}
	if code, _, _ := b.do("GET", "/", nil, ""); code != 303 {
		t.Fatalf("a wrong code opened the plain pages: %d", code)
	}
	if code, _, loc := b.do("POST", "/login/2fa", url.Values{"challenge": {ch}, "code": {c.code()}}, b.base); code != 303 || loc != "/" {
		t.Fatalf("right code: %d %s", code, loc)
	}
	if code, _, _ := b.do("GET", "/", nil, ""); code != 200 {
		t.Fatalf("signed in: %d", code)
	}
	if code, body, _ := b.do("POST", "/login/2fa", url.Values{"challenge": {"gone"}, "code": {c.code()}}, b.base); code != 401 || !strings.Contains(body, "expired") {
		t.Fatalf("a made-up challenge: %d %s", code, body)
	}
}

func TestPlainPagesHonourTheSwitchForPasswords(t *testing.T) {
	e := newEnv(t)
	e.s.DisablePasswordLogin = true
	mux := http.NewServeMux()
	ui := httptest.NewServer(mux)
	t.Cleanup(ui.Close)
	mux.Handle("/", e.s.Handler())
	(&web.Server{Store: e.store, Engine: e.s.Engine, BaseURL: ui.URL, Classic: true, DisablePasswordLogin: true, SSOLabel: "Sign in with Acme"}).Routes(mux)
	b := newBrowserAt(t, ui.URL)
	if _, body, _ := b.do("GET", "/login", nil, ""); strings.Contains(body, `name="password"`) || !strings.Contains(body, "Sign in with Acme") {
		t.Fatalf("login page: %s", body)
	}
	if code, _, _ := b.do("POST", "/login", url.Values{"email": {e.email}, "password": {"correct-horse-1"}}, ui.URL); code != 403 {
		t.Fatalf("a password worked: %d", code)
	}
	if code, _, _ := b.do("POST", "/login/2fa", url.Values{"challenge": {"x"}, "code": {"123456"}}, ui.URL); code != 403 {
		t.Fatalf("%d", code)
	}
	if code, _, _ := b.do("GET", "/", nil, ""); code != 303 {
		t.Fatalf("%d", code)
	}
}

func between(s, a, b string) string {
	i := strings.Index(s, a)
	if i < 0 {
		return ""
	}
	s = s[i+len(a):]
	if j := strings.Index(s, b); j >= 0 {
		return s[:j]
	}
	return ""
}

func decodeJSON(r io.Reader, v any) error { return json.NewDecoder(r).Decode(v) }

func TestTicketCookieIsHardened(t *testing.T) {
	e := newEnv(t)
	s := newSSO(t, e, nil)
	r := s.signIn("/api/v1/auth/oidc/start", func(c map[string]any, _ *oidctest.Grant) { c["email"], c["sub"] = e.email, "sub-"+e.user })
	var ck *http.Cookie
	for _, c := range r.Cookies() {
		if c.Name == oidcauth.TicketCookie {
			ck = c
		}
	}
	if ck == nil || !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode || ck.MaxAge != 60 || ck.Path != "/" || ck.Value == "" {
		t.Fatalf("ticket cookie: %+v", ck)
	}
	// An https deployment marks it Secure.
	e.s.BaseURL = "https://od.example"
	r = s.signIn("/api/v1/auth/oidc/start", func(c map[string]any, _ *oidctest.Grant) { c["email"], c["sub"] = e.email, "sub-"+e.user })
	for _, c := range r.Cookies() {
		if c.Name == oidcauth.TicketCookie && !c.Secure {
			t.Fatal("ticket cookie not Secure over https")
		}
	}
}

func TestBrowserSessionFromSingleSignOn(t *testing.T) {
	e := newEnv(t)
	s := newSSO(t, e, nil)
	s.signIn("/api/v1/auth/oidc/start", func(c map[string]any, _ *oidctest.Grant) {
		c["email"], c["sub"] = e.email, "sub-"+e.user
	})
	req, _ := http.NewRequest("POST", s.web+"/api/v1/auth/oidc/exchange", strings.NewReader("{}"))
	req.Header.Set("X-OpenDuty-Web", "1")
	res, err := s.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var body map[string]any
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&body) != nil || body["token"] != nil {
		t.Fatal("unexpected ticket exchange response", res.StatusCode)
	}
	for _, cookie := range res.Cookies() {
		if cookie.Name == "od_web" && cookie.HttpOnly && cookie.MaxAge > 0 && cookie.SameSite == http.SameSiteLaxMode {
			req, _ = http.NewRequest("GET", s.web+"/api/v1/me", nil)
			req.Header.Set("X-OpenDuty-Web", "1")
			req.AddCookie(cookie)
			me, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			me.Body.Close()
			if me.StatusCode != 200 {
				t.Fatal(me.StatusCode)
			}
			return
		}
	}
	t.Fatal("missing persistent session")
}
