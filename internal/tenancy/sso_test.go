package tenancy

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

func ssoOrg(t *testing.T, s *Store) string {
	t.Helper()
	id, err := s.CreateOrg(context.Background(), "SSO Org", uniq("sso"))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSSOMatchesByVerifiedEmailThenBySubject(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	org := ssoOrg(t, s)
	email := uniq("sso") + "@x.test"
	uid, err := s.Register(ctx, org, email, "Sam", pw) // first user of the org is its owner
	if err != nil {
		t.Fatal(err)
	}
	iss, sub := "https://idp.test/"+uniq("i"), uniq("sub")
	pol := SSOPolicy{}

	// Nobody is created when the policy does not allow it, and an unverified address links to nothing.
	if _, _, err := s.SSOLogin(ctx, SSOProfile{Issuer: iss, Subject: sub, Email: email, EmailVerified: false}, pol); !errors.Is(err, ErrSSODenied) {
		t.Fatalf("an unverified address linked an account: %v", err)
	}
	if _, _, err := s.SSOLogin(ctx, SSOProfile{Issuer: iss, Subject: sub, Email: "stranger@x.test", EmailVerified: true}, pol); !errors.Is(err, ErrSSODenied) {
		t.Fatalf("a stranger: %v", err)
	}
	// A verified address links to the existing user, case-insensitively.
	got, created, err := s.SSOLogin(ctx, SSOProfile{Issuer: iss, Subject: sub, Email: "  " + upper(email) + " ", EmailVerified: true}, pol)
	if err != nil || got != uid || created {
		t.Fatalf("%v %v %v", got, created, err)
	}
	// From then on the subject is what counts: a changed or even unverified email changes nothing.
	got, _, err = s.SSOLogin(ctx, SSOProfile{Issuer: iss, Subject: sub, Email: "renamed@x.test", EmailVerified: false}, pol)
	if err != nil || got != uid {
		t.Fatalf("a linked subject must keep working: %v %v", got, err)
	}
	// The same subject at another issuer is another person.
	if _, _, err := s.SSOLogin(ctx, SSOProfile{Issuer: "https://other-idp.test", Subject: sub, Email: "x@y.test", EmailVerified: true}, pol); !errors.Is(err, ErrSSODenied) {
		t.Fatalf("subjects are per issuer: %v", err)
	}
	// Missing issuer or subject is refused outright.
	for _, p := range []SSOProfile{{Subject: sub, Email: email, EmailVerified: true}, {Issuer: iss, Email: email, EmailVerified: true}} {
		if _, _, err := s.SSOLogin(ctx, p, pol); !errors.Is(err, ErrSSODenied) {
			t.Fatalf("%+v: %v", p, err)
		}
	}
}

func upper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 32
		}
	}
	return string(b)
}

func TestSSOCreatesAccountsOnlyWhenAllowed(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	org := ssoOrg(t, s)
	iss := "https://idp.test/" + uniq("i")
	email := uniq("new") + "@x.test"
	pol := SSOPolicy{AutoCreate: true, OrgID: org, Role: "responder"}

	// The address must be verified, and an owner is never created this way.
	if _, _, err := s.SSOLogin(ctx, SSOProfile{Issuer: iss, Subject: "a", Email: email, EmailVerified: false}, pol); !errors.Is(err, ErrSSODenied) {
		t.Fatalf("unverified: %v", err)
	}
	if _, _, err := s.SSOLogin(ctx, SSOProfile{Issuer: iss, Subject: "a", Email: "", EmailVerified: true}, pol); !errors.Is(err, ErrSSODenied) {
		t.Fatalf("no email: %v", err)
	}
	if _, _, err := s.SSOLogin(ctx, SSOProfile{Issuer: iss, Subject: "a", Email: email, EmailVerified: true}, SSOPolicy{AutoCreate: true, OrgID: org, Role: "owner"}); err == nil {
		t.Fatal("an owner account was created by single sign-on")
	}
	if _, _, err := s.SSOLogin(ctx, SSOProfile{Issuer: iss, Subject: "a", Email: email, EmailVerified: true}, SSOPolicy{AutoCreate: true, Role: "viewer"}); !errors.Is(err, ErrSSODenied) {
		t.Fatalf("no organization: %v", err)
	}
	// Allowed: created, joined with the role, and the same login again is the same user.
	uid, created, err := s.SSOLogin(ctx, SSOProfile{Issuer: iss, Subject: "a", Email: upper(email), Name: "Nia New", EmailVerified: true}, pol)
	if err != nil || !created || uid == "" {
		t.Fatalf("%v %v %v", uid, created, err)
	}
	var role, name, stored string
	if err := s.InTenant(ctx, org, uid, func(tx TenantTx) error {
		if err := tx.QueryRow(ctx, `SELECT role FROM membership WHERE user_id = $1::uuid`, uid).Scan(&role); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT name, email FROM app_user WHERE id = $1::uuid`, uid).Scan(&name, &stored)
	}); err != nil {
		t.Fatal(err)
	}
	if role != "responder" || name != "Nia New" || stored != email {
		t.Fatalf("%s %s %s", role, name, stored)
	}
	again, created, err := s.SSOLogin(ctx, SSOProfile{Issuer: iss, Subject: "a", Email: email, EmailVerified: true}, pol)
	if err != nil || created || again != uid {
		t.Fatalf("%v %v %v", again, created, err)
	}
	// A created account has no password.
	if _, err := s.LoginStep(ctx, email, "anything-at-all", 60); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("a created account can sign in with a password: %v", err)
	}
	// Without a name the address stands in.
	u2, _, err := s.SSOLogin(ctx, SSOProfile{Issuer: iss, Subject: "b", Email: uniq("nn") + "@x.test", EmailVerified: true}, SSOPolicy{AutoCreate: true, OrgID: org, Role: "viewer"})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.InTenant(ctx, org, u2, func(tx TenantTx) error {
		_ = tx.QueryRow(ctx, `SELECT name FROM app_user WHERE id = $1::uuid`, u2).Scan(&name)
		return nil
	})
	if name == "" || name == "Nia New" {
		t.Fatalf("name %q", name)
	}
}

func TestSSOAccountWithoutAnOrganizationGetsNoSession(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	email := uniq("lonely") + "@x.test"
	if _, err := s.CreateUser(ctx, email, "Lonely", "UTC"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SSOLogin(ctx, SSOProfile{Issuer: "https://idp.test", Subject: uniq("s"), Email: email, EmailVerified: true}, SSOPolicy{}); !errors.Is(err, ErrSSONoAccess) {
		t.Fatalf("%v", err)
	}
}

func TestSSOTicketIsSingleUseAndShortLived(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	uid, _ := s.Register(ctx, "", uniq("tk")+"@x.test", "T", pw)
	tk, err := s.SSOTicket(ctx, uid)
	if err != nil || tk == "" {
		t.Fatal(err)
	}
	tok, got, err := s.RedeemSSOTicket(ctx, tk, 3600)
	if err != nil || got != uid {
		t.Fatalf("%v", err)
	}
	if u, _ := s.ResolveSession(ctx, tok); u != uid {
		t.Fatal("the session does not resolve")
	}
	if _, _, err := s.RedeemSSOTicket(ctx, tk, 3600); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("a ticket worked twice: %v", err)
	}
	if _, _, err := s.RedeemSSOTicket(ctx, "made-up", 3600); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("%v", err)
	}
	tk2, _ := s.SSOTicket(ctx, uid)
	ownerExec(t, `UPDATE sso_ticket SET expires_at = now() - interval '1 second' WHERE user_id = $1::uuid`, uid)
	if _, _, err := s.RedeemSSOTicket(ctx, tk2, 3600); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("an expired ticket worked: %v", err)
	}
	// The ticket is not a session token and a session token is not a ticket.
	if u, _ := s.ResolveSession(ctx, tk); u != "" {
		t.Fatal("a ticket resolved as a session")
	}
	if _, _, err := s.RedeemSSOTicket(ctx, tok, 60); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatal("a session token redeemed as a ticket")
	}
}

func TestSSONeverCreatesAnAccountUnlessTheOperatorAllowedIt(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	org := ssoOrg(t, s)
	email := uniq("nocreate") + "@x.test"
	// An organization is known and the address verified, but creation is off.
	if _, _, err := s.SSOLogin(ctx, SSOProfile{Issuer: "https://idp.test/" + uniq("i"), Subject: uniq("s"), Email: email, EmailVerified: true}, SSOPolicy{AutoCreate: false, OrgID: org, Role: "viewer"}); !errors.Is(err, ErrSSODenied) {
		t.Fatalf("%v", err)
	}
	var n int
	ownerQuery(t, `SELECT count(*) FROM app_user WHERE email = $1`, &n, email)
	if n != 0 {
		t.Fatal("an account was created although creation is off")
	}
}

func ownerQuery(t *testing.T, q string, out any, args ...any) {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.Connect(ctx, os.Getenv("OPENDUTY_TEST_OWNER_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if err := c.QueryRow(ctx, q, args...).Scan(out); err != nil {
		t.Fatal(err)
	}
}

func TestSSOTicketLivesAboutAMinute(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	uid, _ := s.Register(ctx, "", uniq("life")+"@x.test", "L", pw)
	if _, err := s.SSOTicket(ctx, uid); err != nil {
		t.Fatal(err)
	}
	var secs float64
	ownerQuery(t, `SELECT extract(epoch FROM expires_at - now()) FROM sso_ticket WHERE user_id = $1::uuid`, &secs, uid)
	if secs < 50 || secs > 61 {
		t.Fatalf("a ticket lives %.0f seconds", secs)
	}
}
