package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/subtoken"
	"github.com/openduty/openduty/internal/tenancy"
)

// Tests for the hardening of open registration (issue #122): email verification, limits that are correct behind a
// proxy and shared through the database, quotas for new organizations, named administrators, and the optional domain
// blocklist and captcha hook.

// userID finds the account for an address, straight from the database.
func (e *env) userID(email string) (id string) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		if err := c.QueryRow(context.Background(), `SELECT id::text FROM app_user WHERE lower(email) = lower($1)`, email).Scan(&id); err != nil {
			e.t.Fatalf("no account for %s: %v", email, err)
		}
	})
	return
}

func (e *env) queuedVerifications(uid string) (n int) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT count(*) FROM notification WHERE purpose = 'account_verify' AND user_id = $1::uuid`, uid).Scan(&n)
	})
	return
}

// postH sends a JSON body with extra headers, for the cases where the address a request comes from matters.
func (e *env) postH(path string, body any, headers map[string]string) (int, []byte, http.Header) {
	e.t.Helper()
	j, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", e.srv.URL+path, bytes.NewReader(j))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, resp.Header
}

// ---- email verification ----

func TestARegisteredAccountCannotSignInUntilItConfirmsItsAddress(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	e.s.RegistrationOpen = true
	e.s.RegistrationVerifyEmail = true

	in := reg("Verify", uniq("v")+"@x.test")
	var out struct {
		Token                string `json:"token"`
		VerificationRequired bool   `json:"verification_required"`
		Email                string `json:"email"`
	}
	e.call("POST", "/api/v1/auth/register", "", in, 202, &out)
	if out.Token != "" || !out.VerificationRequired || out.Email != in["email"] {
		t.Fatalf("registering must not sign anyone in while the address is unconfirmed: %+v", out)
	}
	uid := e.userID(in["email"].(string))
	if n := e.queuedVerifications(uid); n != 1 {
		t.Fatalf("%d verification messages queued, want 1", n)
	}

	// The right password is refused with a reason; a wrong one still looks like any wrong password, so this does not
	// tell a stranger which addresses have accounts.
	cred := map[string]any{"email": in["email"], "password": in["password"]}
	var refusal struct{ Code string }
	e.call("POST", "/api/v1/auth/login", "", cred, 403, &refusal)
	if refusal.Code != "email_unverified" {
		t.Fatalf("code %q", refusal.Code)
	}
	e.call("POST", "/api/v1/auth/login", "", map[string]any{"email": in["email"], "password": "not-the-password"}, 401, nil)
	// The database itself refuses to start a session, whatever path asks (single sign-on and second factor end here too).
	if _, err := e.store.Session(context.Background(), uid, 60); !errors.Is(err, tenancy.ErrEmailUnverified) {
		t.Fatalf("a session was created for an unconfirmed account: %v", err)
	}

	// Links that are not the right one do nothing.
	e.call("POST", "/api/v1/auth/verify", "", map[string]any{"token": "nonsense"}, 400, nil)
	e.call("POST", "/api/v1/auth/verify", "", map[string]any{"token": subtoken.Sign(e.s.Signer.Secret, subtoken.Confirm, uid)}, 400, nil)
	e.call("POST", "/api/v1/auth/verify", "", map[string]any{"token": subtoken.Sign([]byte("another secret"), subtoken.VerifyAccount, uid)}, 400, nil)
	e.call("POST", "/api/v1/auth/login", "", cred, 403, nil)

	link := subtoken.Sign(e.s.Signer.Secret, subtoken.VerifyAccount, uid)
	var v struct {
		Verified bool `json:"verified"`
		Already  bool `json:"already_verified"`
	}
	e.call("POST", "/api/v1/auth/verify", "", map[string]any{"token": link}, 200, &v)
	if !v.Verified || v.Already {
		t.Fatalf("%+v", v)
	}
	e.call("POST", "/api/v1/auth/verify", "", map[string]any{"token": link}, 200, &v)
	if !v.Verified || !v.Already {
		t.Fatalf("opening it twice should be harmless: %+v", v)
	}
	var signed struct{ Token string }
	e.call("POST", "/api/v1/auth/login", "", cred, 200, &signed)
	if signed.Token == "" {
		t.Fatal("no session after confirming")
	}
}

func TestAccountsThatDidNotRegisterThemselvesAreNotHeldBackByVerification(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	e.s.RegistrationOpen = true
	e.s.RegistrationVerifyEmail = true
	// Everyone who exists already (and anyone invited or created another way) signs in as before.
	var l struct{ Token string }
	e.call("POST", "/api/v1/auth/login", "", map[string]any{"email": e.email, "password": "correct-horse-1"}, 200, &l)
	if l.Token == "" {
		t.Fatal("an existing account was locked out")
	}
}

func TestRegisteringWithoutVerificationStillSignsYouIn(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	e.s.RegistrationOpen = true
	var out struct{ Token string }
	e.call("POST", "/api/v1/auth/register", "", reg("Plain", uniq("p")+"@x.test"), 200, &out)
	if out.Token == "" {
		t.Fatal("no session")
	}
}

func TestVerificationCannotBeSwitchedOnWithoutASigningSecret(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	admin := e.instanceAdminToken()
	secret := e.s.Signer.Secret
	t.Cleanup(func() { e.s.Signer.Secret = secret })
	e.s.Signer.Secret = nil

	var refusal struct{ Code string }
	e.call("PUT", "/api/v1/instance/settings", admin, map[string]any{"registration_verify_email": true}, 400, &refusal)
	if refusal.Code != "signing_secret_missing" {
		t.Fatalf("code %q", refusal.Code)
	}
	// If the startup default asks for it anyway, sign-up says so plainly and creates nothing.
	e.s.RegistrationOpen, e.s.RegistrationVerifyEmail = true, true
	in := reg("NoSecret", uniq("ns")+"@x.test")
	e.call("POST", "/api/v1/auth/register", "", in, 503, &refusal)
	if refusal.Code != "verification_unavailable" {
		t.Fatalf("code %q", refusal.Code)
	}
	e.ownerExec(func(c *pgx.Conn) {
		var n int
		_ = c.QueryRow(context.Background(), `SELECT count(*) FROM app_user WHERE email = $1`, in["email"]).Scan(&n)
		if n != 0 {
			t.Error("an account was created that nobody can ever confirm")
		}
	})
}

func TestResendAnswersTheSameWhateverTheAddressAndIsLimited(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	e.s.RegistrationOpen = true
	e.s.RegistrationVerifyEmail = true
	in := reg("Resend", uniq("r")+"@x.test")
	e.call("POST", "/api/v1/auth/register", "", in, 202, nil)
	uid := e.userID(in["email"].(string))

	_, known, _ := e.postH("/api/v1/auth/verify/resend", map[string]any{"email": in["email"]}, nil)
	_, unknown, _ := e.postH("/api/v1/auth/verify/resend", map[string]any{"email": uniq("nobody") + "@x.test"}, nil)
	_, junk, _ := e.postH("/api/v1/auth/verify/resend", map[string]any{"email": "not an address"}, nil)
	if string(known) != string(unknown) || string(known) != string(junk) {
		t.Fatalf("the answer tells addresses apart:\n%s\n%s\n%s", known, unknown, junk)
	}
	if n := e.queuedVerifications(uid); n != 2 {
		t.Fatalf("%d queued after one resend, want 2 (the first one and the resend)", n)
	}
	// One address cannot be mail-bombed: the answer stays the same but nothing more is queued.
	for i := 0; i < 6; i++ {
		e.postH("/api/v1/auth/verify/resend", map[string]any{"email": in["email"]}, nil)
	}
	if n := e.queuedVerifications(uid); n != 1+resendPerAddressDay {
		t.Fatalf("%d queued, want %d (the first plus %d per day)", n, 1+resendPerAddressDay, resendPerAddressDay)
	}
	// A confirmed account is not mailed again.
	if _, err := e.store.VerifyEmail(context.Background(), uid); err != nil {
		t.Fatal(err)
	}
	e.resetSignupLimits()
	before := e.queuedVerifications(uid)
	e.postH("/api/v1/auth/verify/resend", map[string]any{"email": in["email"]}, nil)
	if e.queuedVerifications(uid) != before {
		t.Fatal("a confirmed account was sent a verification message")
	}
}

// ---- limits ----

func TestSignupLimitCountsTheAddressTheProxyReports(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	e.s.RegistrationOpen = true
	e.s.TrustProxy = true
	try := func(xff string) int {
		code, _, _ := e.postH("/api/v1/auth/register", reg("Prox", uniq("x")+"@x.test"), map[string]string{"X-Forwarded-For": xff})
		return code
	}
	// Everyone arrives from the proxy's own address, so only the header tells clients apart. The last entry is the
	// one the proxy added; whatever a client put in front of it is ignored, so choosing a new one buys nothing.
	for i := 0; i < signupPerClientMinute; i++ {
		if c := try("10.9.9." + string(rune('0'+i)) + ", 198.51.100.7"); c != 200 {
			t.Fatalf("attempt %d: %d", i, c)
		}
	}
	if c := try("1.2.3.4, 198.51.100.7"); c != 429 {
		t.Fatalf("a spoofed first entry escaped the limit: %d", c)
	}
	// A different client behind the same proxy is not held up by it.
	if c := try("1.2.3.4, 198.51.100.8"); c != 200 {
		t.Fatalf("one client's attempts blocked another: %d", c)
	}
}

func TestSignupLimitIgnoresForwardedHeadersUnlessTheProxyIsTrusted(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	e.s.RegistrationOpen = true
	e.s.TrustProxy = false
	for i := 0; i < signupPerClientMinute; i++ {
		code, _, _ := e.postH("/api/v1/auth/register", reg("Direct", uniq("d")+"@x.test"), map[string]string{"X-Forwarded-For": "203.0.113." + string(rune('1'+i))})
		if code != 200 {
			t.Fatalf("attempt %d: %d", i, code)
		}
	}
	if code, _, h := e.postH("/api/v1/auth/register", reg("Direct", uniq("d")+"@x.test"), map[string]string{"X-Forwarded-For": "203.0.113.99"}); code != 429 || h.Get("Retry-After") == "" {
		t.Fatalf("a header nobody vouches for changed the client: %d retry-after=%q", code, h.Get("Retry-After"))
	}
}

func TestSignupLimitLivesInTheDatabaseSoEveryProcessShareItsCount(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	e.s.RegistrationOpen = true
	for i := 0; i < signupPerClientMinute; i++ {
		e.call("POST", "/api/v1/auth/register", "", reg("Shared", uniq("s")+"@x.test"), 200, nil)
	}
	e.ownerExec(func(c *pgx.Conn) {
		var n int
		_ = c.QueryRow(context.Background(), `SELECT count(*) FROM signup_attempt`).Scan(&n)
		if n < signupPerClientMinute {
			t.Fatalf("only %d attempts recorded in the database", n)
		}
		// No client address or email address is stored, only keyed hashes.
		var leaked int
		_ = c.QueryRow(context.Background(), `SELECT count(*) FROM signup_attempt WHERE encode(bucket,'escape') LIKE '%127.0.0.1%' OR encode(bucket,'escape') LIKE '%x.test%'`).Scan(&leaked)
		if leaked != 0 {
			t.Error("a client or email address is stored in the clear")
		}
	})
	// A second server process (a new Server over the same database, with nothing in memory) sees the same count.
	other := &Server{Store: e.store, Engine: e.s.Engine, Signer: e.s.Signer, RegistrationOpen: true, BaseURL: e.s.BaseURL}
	srv := httptest.NewServer(other.Handler())
	t.Cleanup(srv.Close)
	j, _ := json.Marshal(reg("Shared", uniq("s")+"@x.test"))
	resp, err := http.Post(srv.URL+"/api/v1/auth/register", "application/json", bytes.NewReader(j))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 429 {
		t.Fatalf("another process did not see the attempts already made: %d", resp.StatusCode)
	}
}

// ---- the domain blocklist ----

func TestBlockedEmailDomainsCannotRegister(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	e.s.RegistrationOpen = true
	e.s.RegistrationBlockedDomains = []string{"mailinator.test"}
	admin := e.instanceAdminToken()

	var refusal struct{ Code string }
	try := func(addr string, want int) {
		t.Helper()
		e.resetSignupLimits()
		e.call("POST", "/api/v1/auth/register", "", reg("Dom", addr), want, &refusal)
	}
	try(uniq("a")+"@mailinator.test", 400)
	if refusal.Code != "email_domain_blocked" {
		t.Fatalf("code %q", refusal.Code)
	}
	try(uniq("b")+"@Sub.Mailinator.test", 400) // a subdomain of a blocked domain, in any letter case
	try(uniq("c")+"@notmailinator.test", 200)  // a different domain that merely ends the same way
	try(uniq("d")+"@example.test", 200)

	// The administrator adds more from settings; it is checked and normalised, and it adds to the server's list.
	e.call("PUT", "/api/v1/instance/settings", admin, map[string]any{"blocked_domains": []string{" Burner.TEST ", "@junk.test", "burner.test"}}, 200, nil)
	try(uniq("e")+"@burner.test", 400)
	try(uniq("f")+"@junk.test", 400)
	try(uniq("g")+"@mailinator.test", 400) // still blocked: the server's list is not replaced
	var st struct {
		Blocked []string `json:"blocked_domains"`
		FromEnv []string `json:"blocked_domains_from_server"`
	}
	e.call("GET", "/api/v1/instance/settings", admin, nil, 200, &st)
	if strings.Join(st.Blocked, ",") != "burner.test,junk.test" || len(st.FromEnv) != 1 {
		t.Fatalf("%+v", st)
	}
	for _, bad := range [][]string{{"not a domain"}, {"-bad.test"}, {"a..b.test"}, {"nodots"}, {"http://x.test"}} {
		e.call("PUT", "/api/v1/instance/settings", admin, map[string]any{"blocked_domains": bad}, 400, nil)
	}
	e.call("PUT", "/api/v1/instance/settings", admin, map[string]any{"blocked_domains": []string{}}, 200, nil)
	try(uniq("h")+"@burner.test", 200)
}

// ---- the captcha hook ----

func TestTheCaptchaHookAsksTheServiceAndFailsClosed(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	e.s.RegistrationOpen = true

	var seen []string
	answer := 200
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		seen = append(seen, r.PostForm.Get("secret")+"|"+r.PostForm.Get("response"))
		if answer != 200 {
			w.WriteHeader(answer)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": r.PostForm.Get("response") == "good-token"})
	}))
	defer svc.Close()
	e.s.Captcha = &Captcha{VerifyURL: svc.URL, Secret: "s3cret", SiteKey: "site-key"}

	var cfg struct {
		Captcha struct {
			Enabled bool   `json:"enabled"`
			SiteKey string `json:"site_key"`
		} `json:"captcha"`
	}
	e.call("GET", "/api/v1/auth/config", "", nil, 200, &cfg)
	if !cfg.Captcha.Enabled || cfg.Captcha.SiteKey != "site-key" {
		t.Fatalf("clients are not told how to show the widget: %+v", cfg)
	}

	withToken := func(tok string) regIn {
		in := reg("Cap", uniq("c")+"@x.test")
		if tok != "" {
			in["captcha_token"] = tok
		}
		return in
	}
	var refusal struct{ Code string }
	e.call("POST", "/api/v1/auth/register", "", withToken(""), 400, &refusal)
	if refusal.Code != "captcha_failed" || len(seen) != 0 {
		t.Fatalf("a missing token must be refused without asking the service: %q %v", refusal.Code, seen)
	}
	e.call("POST", "/api/v1/auth/register", "", withToken("bad-token"), 400, &refusal)
	if refusal.Code != "captcha_failed" {
		t.Fatalf("code %q", refusal.Code)
	}
	e.call("POST", "/api/v1/auth/register", "", withToken("good-token"), 200, nil)
	if len(seen) != 2 || seen[1] != "s3cret|good-token" {
		t.Fatalf("the service was asked %v", seen)
	}
	// If the service is down, nobody gets in: an outage does not turn the check off.
	answer = 500
	e.call("POST", "/api/v1/auth/register", "", withToken("good-token"), 503, &refusal)
	if refusal.Code != "captcha_unavailable" {
		t.Fatalf("code %q", refusal.Code)
	}
	// Without the hook configured nothing about the request changes.
	e.s.Captcha = nil
	e.call("POST", "/api/v1/auth/register", "", withToken(""), 200, nil)
}

func TestCaptchaVerificationURLsMustBeHTTPSExceptForLocalTesting(t *testing.T) {
	for url, ok := range map[string]bool{
		"https://challenges.example.test/siteverify": true,
		"http://localhost:9000/verify":               true,
		"http://127.0.0.1/verify":                    true,
		"http://captcha.example.test/verify":         false,
		"ftp://x.test/y":                             false,
		"not a url":                                  false,
		"":                                           false,
	} {
		if err := ValidateCaptchaURL(url); (err == nil) != ok {
			t.Errorf("%q: %v", url, err)
		}
	}
}

// ---- administrators ----

func TestAdministratorsAreNamedAndDoNotDependOnTheDefaultOrganization(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	admin := e.instanceAdminToken() // not a member of any organization at all
	var st struct {
		RegistrationOpen bool `json:"registration_open"`
	}
	e.call("GET", "/api/v1/instance/settings", admin, nil, 200, &st)

	// Owning the organization called "default" no longer makes anyone an administrator.
	var owner string
	e.ownerExec(func(c *pgx.Conn) {
		ctx := context.Background()
		email := uniq("defowner") + "@x.test"
		uid, err := e.store.Register(ctx, "", email, "Def", "correct-horse-1")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Exec(ctx, `INSERT INTO org (name, slug) VALUES ('Default','default') ON CONFLICT DO NOTHING`); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) SELECT $1, id, 'owner' FROM org WHERE slug = 'default'`, uid); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = c.Exec(context.Background(), `DELETE FROM membership WHERE user_id = $1`, uid) })
		owner = email
	})
	var l struct{ Token string }
	e.call("POST", "/api/v1/auth/login", "", map[string]any{"email": owner, "password": "correct-horse-1"}, 200, &l)
	e.call("GET", "/api/v1/instance/settings", l.Token, nil, 403, nil)

	// An administrator names another one by address. The person must already have an account.
	e.call("PUT", "/api/v1/instance/admins", l.Token, map[string]any{"email": owner, "admin": true}, 403, nil)
	e.call("PUT", "/api/v1/instance/admins", admin, map[string]any{"email": uniq("ghost") + "@x.test", "admin": true}, 404, nil)
	e.call("PUT", "/api/v1/instance/admins", admin, map[string]any{"email": owner}, 400, nil)
	e.call("PUT", "/api/v1/instance/admins", admin, map[string]any{"email": owner, "admin": true}, 200, nil)
	e.call("GET", "/api/v1/instance/settings", l.Token, nil, 200, nil)
	t.Cleanup(func() {
		e.ownerExec(func(c *pgx.Conn) {
			_, _ = c.Exec(context.Background(), `UPDATE app_user SET instance_admin = false WHERE lower(email) = lower($1)`, owner)
		})
	})

	var list struct {
		Admins []struct{ Email string } `json:"admins"`
	}
	e.call("GET", "/api/v1/instance/admins", admin, nil, 200, &list)
	found := false
	for _, a := range list.Admins {
		found = found || a.Email == owner
	}
	if !found {
		t.Fatalf("the new administrator is not listed: %+v", list)
	}
	e.call("GET", "/api/v1/instance/admins", e.token, nil, 403, nil)
	e.call("GET", "/api/v1/instance/admins", "", nil, 401, nil)
}

func TestTheLastAdministratorCannotBeRemoved(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	// Take the installation to exactly one administrator, so the rule is what stops the removal.
	var others []string
	e.ownerExec(func(c *pgx.Conn) {
		rows, err := c.Query(context.Background(), `UPDATE app_user SET instance_admin = false WHERE instance_admin RETURNING id::text`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			_ = rows.Scan(&id)
			others = append(others, id)
		}
	})
	t.Cleanup(func() {
		e.ownerExec(func(c *pgx.Conn) {
			for _, id := range others {
				_, _ = c.Exec(context.Background(), `UPDATE app_user SET instance_admin = true WHERE id = $1`, id)
			}
		})
	})
	admin := e.instanceAdminToken()
	var email string
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT email FROM app_user WHERE instance_admin`).Scan(&email)
	})
	var refusal struct{ Code string }
	e.call("PUT", "/api/v1/instance/admins", admin, map[string]any{"email": email, "admin": false}, 409, &refusal)
	if refusal.Code != "last_admin" {
		t.Fatalf("code %q", refusal.Code)
	}
	// With a second one named, the first can step down.
	second := uniq("second") + "@x.test"
	if _, err := e.store.Register(context.Background(), "", second, "Second", "correct-horse-1"); err != nil {
		t.Fatal(err)
	}
	e.call("PUT", "/api/v1/instance/admins", admin, map[string]any{"email": second, "admin": true}, 200, nil)
	e.call("PUT", "/api/v1/instance/admins", admin, map[string]any{"email": email, "admin": false}, 200, nil)
	e.call("GET", "/api/v1/instance/settings", admin, nil, 403, nil)
}

// ---- quotas ----

func TestDefaultQuotasApplyToNewOrganizationsAndAreEnforcedWhereRowsAreWritten(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	e.s.RegistrationOpen = true
	admin := e.instanceAdminToken()

	// Only the operator sets defaults, and a bad value changes nothing.
	e.call("PUT", "/api/v1/instance/settings", e.token, map[string]any{"default_quotas": map[string]any{"services": 1}}, 403, nil)
	for name, bad := range map[string]map[string]any{
		"unknown limit": {"dashboards": 1}, "negative": {"services": -1}, "huge": {"services": 1e12}, "text": {"services": "many"},
	} {
		t.Run("bad default: "+name, func(t *testing.T) {
			e.call("PUT", "/api/v1/instance/settings", admin, map[string]any{"default_quotas": bad}, 400, nil)
		})
	}
	var st struct {
		Defaults map[string]*int64 `json:"default_quotas"`
	}
	e.call("PUT", "/api/v1/instance/settings", admin, map[string]any{"default_quotas": map[string]any{"services": 1, "checks": 2, "members": nil}}, 200, &st)
	if st.Defaults["services"] == nil || *st.Defaults["services"] != 1 || st.Defaults["members"] != nil {
		t.Fatalf("%+v", st.Defaults)
	}

	// A new organization starts with those limits; one that already existed has none.
	var owner struct {
		Token  string `json:"token"`
		UserID string `json:"user_id"`
		Orgs   []struct{ ID string }
	}
	e.call("POST", "/api/v1/auth/register", "", reg("Quota", uniq("q")+"@x.test"), 200, &owner)
	org := owner.Orgs[0].ID
	var lim struct {
		Limits map[string]*int64 `json:"limits"`
	}
	e.call("GET", "/api/v1/instance/orgs/"+org+"/quota", admin, nil, 200, &lim)
	if lim.Limits["services"] == nil || *lim.Limits["services"] != 1 || lim.Limits["members"] != nil {
		t.Fatalf("%+v", lim.Limits)
	}
	e.call("GET", "/api/v1/instance/orgs/"+e.org+"/quota", admin, nil, 200, &lim)
	if lim.Limits["services"] != nil {
		t.Fatalf("an organization that existed before was given a limit: %+v", lim.Limits)
	}

	// The new owner makes a service (the one they may have), and the next is refused as a limit, not as a failure.
	var pol struct{ ID string }
	e.call("POST", "/api/v1/escalation-policies", owner.Token, map[string]any{"name": "p", "steps": []map[string]any{{"delay_seconds": 0, "target_kind": "user", "target_id": owner.UserID}}}, 201, &pol)
	mk := func(want int) (code string) {
		var r struct{ Code string }
		e.call("POST", "/api/v1/services", owner.Token, map[string]any{"name": "s", "slug": uniq("s"), "escalation_policy_id": pol.ID}, want, &r)
		return r.Code
	}
	mk(201)
	if code := mk(403); code != "quota_exceeded" {
		t.Fatalf("code %q", code)
	}
	// An organization's own people cannot lift their limit; the operator can, one organization at a time.
	e.call("PUT", "/api/v1/instance/orgs/"+org+"/quota", owner.Token, map[string]any{"services": 100}, 403, nil)
	e.call("GET", "/api/v1/instance/orgs/"+org+"/quota", owner.Token, nil, 403, nil)
	e.call("PUT", "/api/v1/instance/orgs/"+org+"/quota", admin, map[string]any{"dashboards": 1}, 400, nil)
	e.call("PUT", "/api/v1/instance/orgs/"+org+"/quota", admin, map[string]any{}, 400, nil)
	e.call("PUT", "/api/v1/instance/orgs/11111111-1111-4111-8111-111111111111/quota", admin, map[string]any{"services": 1}, 404, nil)
	e.call("PUT", "/api/v1/instance/orgs/"+org+"/quota", admin, map[string]any{"services": 2}, 200, &lim)
	if *lim.Limits["services"] != 2 || lim.Limits["checks"] == nil {
		t.Fatalf("setting one limit must leave the others alone: %+v", lim.Limits)
	}
	mk(201)
	mk(403)
	// Null removes a limit.
	e.call("PUT", "/api/v1/instance/orgs/"+org+"/quota", admin, map[string]any{"services": nil}, 200, nil)
	mk(201)

	// The check limit stops pushed checks too, wherever they are made.
	svc := func() string {
		var r struct{ ID string }
		e.call("POST", "/api/v1/services", owner.Token, map[string]any{"name": "c", "slug": uniq("c"), "escalation_policy_id": pol.ID}, 201, &r)
		return r.ID
	}
	sid := svc()
	for i := 0; i < 2; i++ {
		e.call("POST", "/api/v1/checks", owner.Token, map[string]any{"service_id": sid, "name": uniq("ck"), "kind": "external", "interval_seconds": 60}, 201, nil)
	}
	var r struct{ Code string }
	e.call("POST", "/api/v1/checks", owner.Token, map[string]any{"service_id": sid, "name": uniq("ck"), "kind": "external", "interval_seconds": 60}, 403, &r)
	if r.Code != "quota_exceeded" {
		t.Fatalf("code %q", r.Code)
	}
}

func TestAMembershipLimitStopsTheOrganizationGrowingPastIt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.store.SetOrgQuota(ctx, e.org, "members", ptr(int64(1))); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.store.SetOrgQuota(ctx, e.org, "members", nil) })
	uid, err := e.store.Register(ctx, "", uniq("m")+"@x.test", "M", "correct-horse-1")
	if err != nil {
		t.Fatal(err)
	}
	// The org already has more people than the limit: it may not add another, and nobody is removed.
	err = e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1,$2,'viewer')`, uid, e.org)
		return err
	})
	if _, ok := tenancy.AsQuotaError(err); !ok {
		t.Fatalf("a member was added past the limit: %v", err)
	}
}

func ptr[T any](v T) *T { return &v }
