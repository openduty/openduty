package tenancy

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/db"
)

func TestPasswordHashing(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$") || strings.Contains(h, "correct horse") {
		t.Fatalf("bad hash %q", h)
	}
	if !verifyPassword("correct horse battery", h) || verifyPassword("wrong password!", h) {
		t.Fatal("verify mismatch")
	}
	h2, _ := HashPassword("correct horse battery")
	if h == h2 {
		t.Fatal("hash must be salted")
	}
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("short password accepted")
	}
	if verifyPassword("x", "garbage") {
		t.Fatal("garbage hash verified")
	}
}

func TestRoleMatrix(t *testing.T) {
	cases := []struct {
		role Role
		act  Action
		want bool
	}{
		{RoleViewer, ActionRead, true}, {RoleViewer, ActionRespond, false},
		{RoleResponder, ActionRespond, true}, {RoleResponder, ActionManage, false},
		{RoleAdmin, ActionManage, true}, {RoleAdmin, ActionManageOwners, false},
		{RoleOwner, ActionManageOwners, true},
		{Role(""), ActionRead, false}, {Role("root"), ActionRead, false},
		{RoleOwner, Action("bogus"), false},
	}
	for _, c := range cases {
		if got := Can(c.role, c.act); got != c.want {
			t.Errorf("Can(%q,%q)=%v want %v", c.role, c.act, got, c.want)
		}
	}
}

func TestLoginSessionLifecycle(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	email := uniq("login") + "@x.test"
	uid, err := s.Register(ctx, "", email, "Login User", "s3cretpassw0rd")
	if err != nil {
		t.Fatal(err)
	}
	tok, got, err := s.Login(ctx, strings.ToUpper(email), "s3cretpassw0rd", 3600) // email is case-insensitive
	if err != nil || got != uid || tok == "" {
		t.Fatalf("login: %v %v %v", tok, got, err)
	}
	if u, err := s.ResolveSession(ctx, tok); err != nil || u != uid {
		t.Fatalf("resolve: %q %v", u, err)
	}
	if u, _ := s.ResolveSession(ctx, "not-a-token"); u != "" {
		t.Fatal("bogus token resolved")
	}
	// Unknown user and wrong password are indistinguishable.
	_, _, e1 := s.Login(ctx, "nobody@x.test", "whatever123", 60)
	_, _, e2 := s.Login(ctx, email, "wrong-password", 60)
	if !errors.Is(e1, ErrInvalidCredentials) || !errors.Is(e2, ErrInvalidCredentials) {
		t.Fatalf("errors: %v / %v", e1, e2)
	}
	if err := s.Logout(ctx, tok); err != nil {
		t.Fatal(err)
	}
	if u, _ := s.ResolveSession(ctx, tok); u != "" {
		t.Fatal("revoked session still resolves")
	}
	exp, _, err := s.Login(ctx, email, "s3cretpassw0rd", 0)
	if err != nil {
		t.Fatal(err)
	}
	if u, _ := s.ResolveSession(ctx, exp); u != "" {
		t.Fatal("expired session resolves")
	}
}

func TestSecretsTablesAreUnreadableByAppRole(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	uid, err := s.Register(ctx, "", uniq("sec")+"@x.test", "Sec", "s3cretpassw0rd")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Login(ctx, "x", "y", 1); err == nil {
		t.Fatal("expected failure")
	}
	for _, q := range []string{`SELECT count(*) FROM app_user_credential`, `SELECT count(*) FROM session`} {
		err := s.InUser(ctx, uid, func(tx UserTx) error {
			var n int
			if err := tx.QueryRow(ctx, q).Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				t.Errorf("%s returned %d rows to the app role", q, n)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestRegisterFirstUserBecomesOwnerSecondDoesNot(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	org, err := s.CreateOrg(ctx, "Solo", uniq("solo"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Register(ctx, org, uniq("f")+"@x.test", "First", "s3cretpassw0rd")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Register(ctx, org, uniq("s")+"@x.test", "Second", "s3cretpassw0rd")
	if err != nil {
		t.Fatal(err)
	}
	err = s.InTenant(ctx, org, "", func(tx TenantTx) error {
		if r, _ := tx.RoleOf(ctx, first); r != RoleOwner {
			t.Errorf("first user role %q", r)
		}
		if r, _ := tx.RoleOf(ctx, second); r != "" {
			t.Errorf("second user must not self-join, got role %q", r)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if show, _ := s.ShowOrgSwitcher(ctx, first); show {
		t.Fatal("single-org user must not see the org switcher")
	}
	other, _ := s.CreateOrg(ctx, "Other", uniq("other"))
	if err := s.InTenant(ctx, other, "", func(tx TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1,$2,'viewer')`, first, other)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if show, _ := s.ShowOrgSwitcher(ctx, first); !show {
		t.Fatal("two-org user should see the switcher")
	}
}

func TestLastOwnerProtected(t *testing.T) {
	s := setup(t)
	f := newFixture(t, s) // userA is the only owner of org A; 'both' is a responder
	ctx := context.Background()
	err := s.InTenant(ctx, f.orgA, "", func(tx TenantTx) error {
		if err := tx.SetRole(ctx, f.userA, RoleAdmin); !errors.Is(err, ErrLastOwner) {
			t.Errorf("demoting last owner: %v", err)
		}
		if err := tx.RemoveMember(ctx, f.userA); !errors.Is(err, ErrLastOwner) {
			t.Errorf("removing last owner: %v", err)
		}
		if err := tx.SetRole(ctx, f.both, RoleOwner); err != nil {
			return err
		}
		// With a second owner, demoting the first is fine.
		return tx.SetRole(ctx, f.userA, RoleAdmin)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestQuotaDefaultsToUnlimited(t *testing.T) {
	s := setup(t)
	f := newFixture(t, s)
	ctx := context.Background()
	err := s.InTenant(ctx, f.orgA, "", func(tx TenantTx) error {
		if _, ok, err := tx.Quota(ctx, "services"); err != nil || ok {
			t.Errorf("unset quota should be unlimited: ok=%v err=%v", ok, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO org_quota (org_id, key, limit_value) VALUES ($1,'services',5)`, f.orgA); err != nil {
			return err
		}
		if l, ok, err := tx.Quota(ctx, "services"); err != nil || !ok || l != 5 {
			t.Errorf("quota: %d %v %v", l, ok, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Org B has no quota.
	_ = s.InTenant(ctx, f.orgB, "", func(tx TenantTx) error {
		if _, ok, _ := tx.Quota(ctx, "services"); ok {
			t.Error("org B inherited org A's quota")
		}
		return nil
	})
}

// First-boot needs an empty database, so it runs in a scratch database.
// Requires the owner role to have CREATEDB (test infrastructure only).
func TestFirstBootCreatesDefaultOrgOnce(t *testing.T) {
	ownerURL, appURL := os.Getenv("OPENDUTY_TEST_OWNER_URL"), os.Getenv("OPENDUTY_TEST_APP_URL")
	if ownerURL == "" || appURL == "" {
		t.Skip("OPENDUTY_TEST_OWNER_URL / OPENDUTY_TEST_APP_URL not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	name := strings.ReplaceAll(uniq("firstboot"), "-", "_")
	if _, err := admin.Exec(ctx, `CREATE DATABASE `+name); err != nil {
		t.Skipf("cannot create scratch database (owner needs CREATEDB): %v", err)
	}
	defer admin.Exec(ctx, `DROP DATABASE `+name+` WITH (FORCE)`) //nolint:errcheck

	withDB := func(url string) string {
		i := strings.LastIndex(url, "/")
		return url[:i+1] + name
	}
	oc, err := pgx.Connect(ctx, withDB(ownerURL))
	if err != nil {
		t.Fatal(err)
	}
	defer oc.Close(ctx)
	if _, err := db.Migrate(ctx, oc); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, withDB(appURL))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := NewStore(pool)

	var wg sync.WaitGroup
	ids := make([]string, 8)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id, err := s.EnsureDefaultOrg(ctx)
			if err != nil {
				t.Error(err)
			}
			ids[i] = id
		}(i)
	}
	wg.Wait()
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("concurrent first boot produced different/empty ids: %v", ids)
		}
	}
	var n int
	if err := oc.QueryRow(ctx, `SELECT count(*) FROM org WHERE id <> '00000000-0000-0000-0000-000000000000'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("orgs after first boot: %d %v", n, err)
	}

	// A user registers on a first-boot instance and becomes the owner.
	uid, err := s.Register(ctx, ids[0], "admin@x.test", "Admin", "s3cretpassw0rd")
	if err != nil {
		t.Fatal(err)
	}
	orgs, err := s.ListUserOrgs(ctx, uid)
	if err != nil || len(orgs) != 1 || orgs[0].Role != "owner" || orgs[0].Slug != "default" {
		t.Fatalf("first user: %+v %v", orgs, err)
	}

	// A multi-tenant deployment (other org exists, no default) gets none.
	if _, err := oc.Exec(ctx, `DELETE FROM org WHERE slug = 'default'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateOrg(ctx, "Acme", "acme"); err != nil {
		t.Fatal(err)
	}
	if id, err := s.EnsureDefaultOrg(ctx); err != nil || id != "" {
		t.Fatalf("default org created in a deployment that already has orgs: %q %v", id, err)
	}
}

func TestBootstrapFirstOwnerOnlyWhileDefaultOrgIsEmpty(t *testing.T) {
	ownerURL, appURL := os.Getenv("OPENDUTY_TEST_OWNER_URL"), os.Getenv("OPENDUTY_TEST_APP_URL")
	if ownerURL == "" || appURL == "" {
		t.Skip("integration env not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	name := strings.ReplaceAll(uniq("bootstrap"), "-", "_")
	if _, err := admin.Exec(ctx, `CREATE DATABASE `+name); err != nil {
		t.Skipf("cannot create scratch database: %v", err)
	}
	defer admin.Exec(ctx, `DROP DATABASE `+name+` WITH (FORCE)`) //nolint:errcheck
	withDB := func(u string) string { return u[:strings.LastIndex(u, "/")+1] + name }
	oc, err := pgx.Connect(ctx, withDB(ownerURL))
	if err != nil {
		t.Fatal(err)
	}
	defer oc.Close(ctx)
	if _, err := db.Migrate(ctx, oc); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, withDB(appURL))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := NewStore(pool)

	created, err := s.BootstrapFirstOwner(ctx, "root@x.test", "correct-horse-1")
	if err != nil || !created {
		t.Fatalf("first: %v %v", created, err)
	}
	if _, _, err := s.Login(ctx, "root@x.test", "correct-horse-1", 60); err != nil {
		t.Fatalf("owner cannot log in: %v", err)
	}
	// A restart with different credentials must not add another account.
	created, err = s.BootstrapFirstOwner(ctx, "intruder@x.test", "correct-horse-2")
	if err != nil || created {
		t.Fatalf("second: %v %v", created, err)
	}
	if _, _, err := s.Login(ctx, "intruder@x.test", "correct-horse-2", 60); err == nil {
		t.Fatal("environment change created a second account")
	}
	// The same call again is harmless.
	if created, err := s.BootstrapFirstOwner(ctx, "root@x.test", "correct-horse-1"); err != nil || created {
		t.Fatalf("repeat: %v %v", created, err)
	}
}
