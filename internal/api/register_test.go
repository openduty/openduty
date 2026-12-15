package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// resetRegistration clears the installation-wide stored choice, which every test in this package shares.
func (e *env) resetRegistration() {
	e.t.Helper()
	clear := func() {
		e.ownerExec(func(c *pgx.Conn) {
			_, _ = c.Exec(context.Background(), `DELETE FROM instance_setting`)
			_, _ = c.Exec(context.Background(), `DELETE FROM signup_attempt`)
		})
	}
	clear()
	e.t.Cleanup(clear)
	e.s.RegistrationOpen = false
	e.s.RegistrationVerifyEmail = false
	e.s.RegistrationBlockedDomains = nil
	e.s.Captcha = nil
	e.s.TrustProxy = false
}

// resetSignupLimits forgets every counted sign-up attempt, for a test that makes more than the limit allows.
func (e *env) resetSignupLimits() {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) { _, _ = c.Exec(context.Background(), `DELETE FROM signup_attempt`) })
}

type regIn = map[string]any

func reg(name, email string) regIn {
	return regIn{"name": name, "email": email, "password": "correct-horse-1", "organization": "Acme " + name}
}

// instanceAdminToken makes a person who owns the default organization, the way an installation's operator does.
func (e *env) instanceAdminToken() string {
	e.t.Helper()
	ctx := context.Background()
	email := uniq("ops") + "@x.test"
	uid, err := e.store.Register(ctx, "", email, "Ops", "correct-horse-1")
	if err != nil {
		e.t.Fatal(err)
	}
	// An administrator is named explicitly; owning the default organization no longer makes anyone one.
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(ctx, `UPDATE app_user SET instance_admin = true WHERE id = $1`, uid); err != nil {
			e.t.Fatal(err)
		}
	})
	e.t.Cleanup(func() {
		e.ownerExec(func(c *pgx.Conn) { _, _ = c.Exec(ctx, `UPDATE app_user SET instance_admin = false WHERE id = $1`, uid) })
	})
	var l struct{ Token string }
	e.call("POST", "/api/v1/auth/login", "", map[string]any{"email": email, "password": "correct-horse-1"}, 200, &l)
	return l.Token
}

func TestRegistrationIsClosedUnlessTheOperatorOpensIt(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	var cfg struct{ Registration bool }
	e.call("GET", "/api/v1/auth/config", "", nil, 200, &cfg)
	if cfg.Registration {
		t.Fatal("a fresh install advertises registration")
	}
	var er struct{ Code string }
	body := e.call("POST", "/api/v1/auth/register", "", reg("Closed", uniq("c")+"@x.test"), 403, nil)
	_ = json.Unmarshal(body, &er)
	if er.Code != "registration_closed" {
		t.Fatalf("%s", body)
	}
}

func TestRegisteringMakesAnAccountAndAnOrganizationOfTheirOwn(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	e.s.RegistrationOpen = true
	var cfg struct{ Registration bool }
	e.call("GET", "/api/v1/auth/config", "", nil, 200, &cfg)
	if !cfg.Registration {
		t.Fatal("open registration is not advertised")
	}
	email := uniq("new") + "@x.test"
	var s struct {
		Token string
		Orgs  []struct{ ID, Name, Role string }
	}
	e.call("POST", "/api/v1/auth/register", "", reg("Dana", strings.ToUpper(email)), 200, &s)
	if s.Token == "" || len(s.Orgs) != 1 || s.Orgs[0].Role != "owner" || !strings.HasPrefix(s.Orgs[0].Name, "Acme Dana") {
		t.Fatalf("%+v", s)
	}
	// The address is stored lower-cased, and the new person can sign in with it.
	var stored string
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT email FROM app_user WHERE lower(email) = $1`, email).Scan(&stored)
	})
	if stored != email {
		t.Fatalf("the address was stored as %q, want %q", stored, email)
	}
	e.call("POST", "/api/v1/auth/login", "", map[string]any{"email": email, "password": "correct-horse-1"}, 200, nil)

	var me struct {
		Role          string
		OrgID         string `json:"org_id"`
		InstanceAdmin bool   `json:"instance_admin"`
		Can           map[string]bool
	}
	e.call("GET", "/api/v1/me", s.Token, nil, 200, &me)
	if me.Role != "owner" || me.OrgID != s.Orgs[0].ID || !me.Can["manage"] || me.InstanceAdmin {
		t.Fatalf("%+v", me)
	}

	// Their organization is empty, and the existing organization is out of reach.
	var svcs struct{ Services []any }
	e.call("GET", "/api/v1/services", s.Token, nil, 200, &svcs)
	if len(svcs.Services) != 0 {
		t.Fatalf("a new organization starts with someone else's services: %+v", svcs)
	}
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1/incidents", nil)
	req.Header.Set("Authorization", "Bearer "+s.Token)
	req.Header.Set("X-OpenDuty-Org", e.org)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a new account reached another organization: %d", resp.StatusCode)
	}
	// And the other way round: the existing owner does not see the new organization's data.
	var mine struct{ Orgs []struct{ ID string } }
	e.call("GET", "/api/v1/me", e.token, nil, 200, &mine)
	for _, o := range mine.Orgs {
		if o.ID == s.Orgs[0].ID {
			t.Fatal("the new organization appeared in someone else's list")
		}
	}
	// Registering never makes anyone an instance administrator.
	e.call("GET", "/api/v1/instance/settings", s.Token, nil, 403, nil)
}

func TestRegistrationRefusesDuplicatesAndBadInput(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	e.s.RegistrationOpen = true
	email := uniq("dup") + "@x.test"
	e.call("POST", "/api/v1/auth/register", "", reg("One", email), 200, nil)
	var er struct{ Code string }
	b := e.call("POST", "/api/v1/auth/register", "", reg("Two", strings.ToUpper(email)), 409, nil)
	_ = json.Unmarshal(b, &er)
	if er.Code != "email_taken" {
		t.Fatalf("%s", b)
	}
	// An existing account (made another way) is just as protected, and a refused attempt leaves no organization.
	var orgs int
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT count(*) FROM org WHERE name LIKE 'Acme Two%'`).Scan(&orgs)
	})
	if orgs != 0 {
		t.Fatalf("a refused sign-up left %d organizations behind", orgs)
	}
	e.call("POST", "/api/v1/auth/register", "", reg("Existing", e.email), 409, nil)

	long := strings.Repeat("x", 81)
	for name, in := range map[string]regIn{
		"short password": {"name": "A", "email": uniq("p") + "@x.test", "password": "short"},
		"no email":       {"name": "A", "email": "", "password": "correct-horse-1"},
		"not an email":   {"name": "A", "email": "nobody", "password": "correct-horse-1"},
		"no name":        {"name": " ", "email": uniq("n") + "@x.test", "password": "correct-horse-1"},
		"long name":      {"name": long, "email": uniq("l") + "@x.test", "password": "correct-horse-1"},
		"long org":       {"name": "A", "email": uniq("o") + "@x.test", "password": "correct-horse-1", "organization": long},
		"control chars":  {"name": "A\x00B", "email": uniq("k") + "@x.test", "password": "correct-horse-1"},
		"long password":  {"name": "A", "email": uniq("w") + "@x.test", "password": strings.Repeat("p", 201)},
	} {
		e.resetSignupLimits()
		t.Run(name, func(t *testing.T) { e.call("POST", "/api/v1/auth/register", "", in, 400, nil) })
	}
}

func TestRegistrationIsRateLimitedPerClient(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	e.s.RegistrationOpen = true
	for i := 0; i < signupPerClientMinute; i++ {
		e.call("POST", "/api/v1/auth/register", "", reg("R", uniq("r")+"@x.test"), 200, nil)
	}
	e.call("POST", "/api/v1/auth/register", "", reg("R", uniq("r")+"@x.test"), 429, nil)
}

func TestAnAdministratorCanSwitchRegistrationOffAndOn(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	e.s.RegistrationOpen = true
	admin := e.instanceAdminToken()

	var st struct {
		RegistrationOpen    bool `json:"registration_open"`
		RegistrationDefault bool `json:"registration_default"`
		ChangedInApp        bool `json:"registration_changed_in_app"`
	}
	e.call("GET", "/api/v1/instance/settings", admin, nil, 200, &st)
	if !st.RegistrationOpen || !st.RegistrationDefault || st.ChangedInApp {
		t.Fatalf("%+v", st)
	}
	// Only the installation's operators: not an ordinary organization owner, not a bare request, not an agent.
	e.call("GET", "/api/v1/instance/settings", e.token, nil, 403, nil)
	e.call("PUT", "/api/v1/instance/settings", e.token, map[string]any{"registration_open": false}, 403, nil)
	e.call("GET", "/api/v1/instance/settings", "", nil, 401, nil)
	e.call("GET", "/api/v1/instance/settings", "odagt_whatever", nil, 403, nil)
	e.call("PUT", "/api/v1/instance/settings", admin, map[string]any{}, 400, nil)

	e.call("PUT", "/api/v1/instance/settings", admin, map[string]any{"registration_open": false}, 200, &st)
	if st.RegistrationOpen || !st.ChangedInApp {
		t.Fatalf("%+v", st)
	}
	var cfg struct{ Registration bool }
	e.call("GET", "/api/v1/auth/config", "", nil, 200, &cfg)
	if cfg.Registration {
		t.Fatal("registration still advertised after it was switched off")
	}
	e.call("POST", "/api/v1/auth/register", "", reg("Late", uniq("late")+"@x.test"), 403, nil)

	e.call("PUT", "/api/v1/instance/settings", admin, map[string]any{"registration_open": true}, 200, &st)
	e.call("POST", "/api/v1/auth/register", "", reg("Back", uniq("back")+"@x.test"), 200, nil)

	// The stored choice beats the startup default in both directions.
	e.s.RegistrationOpen = false
	e.call("POST", "/api/v1/auth/register", "", reg("Still", uniq("still")+"@x.test"), 200, nil)
}

func TestRegistrationIsOffWhenPasswordSignInIs(t *testing.T) {
	e := newEnv(t)
	e.resetRegistration()
	e.s.RegistrationOpen = true
	e.s.DisablePasswordLogin = true
	t.Cleanup(func() { e.s.DisablePasswordLogin = false })
	var cfg struct{ Registration bool }
	e.call("GET", "/api/v1/auth/config", "", nil, 200, &cfg)
	if cfg.Registration {
		t.Fatal("registration advertised while passwords are off")
	}
	e.call("POST", "/api/v1/auth/register", "", reg("Sso", uniq("sso")+"@x.test"), 403, nil)
}
