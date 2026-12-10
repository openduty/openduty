package tenancy

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/db"
)

// Integration tests need OPENDUTY_TEST_OWNER_URL (migrations) and
// OPENDUTY_TEST_APP_URL (runtime role, subject to RLS) on the same database.
func setup(t *testing.T) *Store {
	t.Helper()
	ownerURL, appURL := os.Getenv("OPENDUTY_TEST_OWNER_URL"), os.Getenv("OPENDUTY_TEST_APP_URL")
	if ownerURL == "" || appURL == "" {
		t.Skip("OPENDUTY_TEST_OWNER_URL / OPENDUTY_TEST_APP_URL not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := db.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(appURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1 // force connection reuse so context leaks would show
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return NewStore(pool)
}

type fixture struct{ orgA, orgB, userA, userB, both string }

func uniq(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

func newFixture(t *testing.T, s *Store) fixture {
	t.Helper()
	ctx := context.Background()
	must := func(id string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	f := fixture{
		orgA:  must(s.CreateOrg(ctx, "Org A", uniq("a"))),
		orgB:  must(s.CreateOrg(ctx, "Org B", uniq("b"))),
		userA: must(s.CreateUser(ctx, uniq("ua")+"@x.test", "User A", "UTC")),
		userB: must(s.CreateUser(ctx, uniq("ub")+"@x.test", "User B", "UTC")),
		both:  must(s.CreateUser(ctx, uniq("both")+"@x.test", "Consultant", "UTC")),
	}
	for _, p := range [][2]string{{f.orgA, f.userA}, {f.orgB, f.userB}} {
		if err := s.BootstrapOrgOwner(ctx, p[0], p[1]); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range [][2]string{{f.orgA, f.both}, {f.orgB, f.both}} {
		err := s.InTenant(ctx, p[0], "", func(tx TenantTx) error {
			_, err := tx.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1, $2, 'responder')`, p[1], p[0])
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func TestAppRoleIsNotPrivileged(t *testing.T) {
	s := setup(t)
	var super, bypass bool
	var owner bool
	err := s.InUser(context.Background(), "00000000-0000-0000-0000-000000000001", func(tx UserTx) error {
		if err := tx.QueryRow(context.Background(),
			`SELECT rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&super, &bypass); err != nil {
			return err
		}
		return tx.QueryRow(context.Background(),
			`SELECT pg_get_userbyid(relowner) = current_user FROM pg_class WHERE relname = 'membership'`).Scan(&owner)
	})
	if err != nil {
		t.Fatal(err)
	}
	if super || bypass || owner {
		t.Fatalf("app role must be unprivileged: super=%v bypassrls=%v ownsTables=%v", super, bypass, owner)
	}
}

func TestTenantIsolation(t *testing.T) {
	s := setup(t)
	f := newFixture(t, s)
	ctx := context.Background()

	count := func(org, q string, args ...any) (n int) {
		t.Helper()
		err := s.InTenant(ctx, org, "", func(tx TenantTx) error {
			return tx.QueryRow(ctx, q, args...).Scan(&n)
		})
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	// Org A sees only its own membership rows and only its own org row.
	if n := count(f.orgA, `SELECT count(*) FROM membership WHERE org_id = $1`, f.orgB); n != 0 {
		t.Fatalf("org A saw %d of org B's memberships", n)
	}
	if n := count(f.orgA, `SELECT count(*) FROM membership`); n != 2 {
		t.Fatalf("org A should see its 2 members, saw %d", n)
	}
	if n := count(f.orgA, `SELECT count(*) FROM org`); n != 1 {
		t.Fatalf("org A should see exactly itself, saw %d", n)
	}
	// app_user: visible only for members of the current org.
	if n := count(f.orgA, `SELECT count(*) FROM app_user WHERE id = $1`, f.userB); n != 0 {
		t.Fatal("org A can see org B's private user")
	}
	if n := count(f.orgA, `SELECT count(*) FROM app_user WHERE id = $1`, f.both); n != 1 {
		t.Fatal("org A cannot see its own member")
	}
	// Writes into another org are rejected by WITH CHECK.
	err := s.InTenant(ctx, f.orgA, "", func(tx TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1, $2, 'viewer')`, f.userA, f.orgB)
		return err
	})
	if err == nil {
		t.Fatal("org A inserted a membership into org B")
	}
	// Cross-org update touches zero rows.
	err = s.InTenant(ctx, f.orgA, "", func(tx TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE membership SET role = 'viewer' WHERE org_id = $1`, f.orgB)
		if err == nil && tag.RowsAffected() != 0 {
			t.Errorf("org A updated %d rows in org B", tag.RowsAffected())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestUnsetContextFailsHardAndDoesNotLeak(t *testing.T) {
	s := setup(t)
	f := newFixture(t, s)
	ctx := context.Background()
	// Use the (single) pooled connection with an org context first...
	if err := s.InTenant(ctx, f.orgA, "", func(TenantTx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	// ...then a user-only transaction on the same connection must NOT inherit
	// the org context: a strict-policy table errors instead of returning rows.
	err := s.InUser(ctx, f.userA, func(tx UserTx) error {
		var n int
		return tx.QueryRow(ctx, `SELECT count(*) FROM membership`).Scan(&n)
	})
	if err == nil || !strings.Contains(err.Error(), "app.current_org_id") {
		t.Fatalf("want hard failure mentioning app.current_org_id, got %v", err)
	}
}

func TestUserSettingsFlowSeesOnlySelf(t *testing.T) {
	s := setup(t)
	f := newFixture(t, s)
	ctx := context.Background()
	err := s.InUser(ctx, f.both, func(tx UserTx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM app_user`).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			t.Errorf("user context saw %d users, want 1", n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	orgs, err := s.ListUserOrgs(ctx, f.both)
	if err != nil || len(orgs) != 2 {
		t.Fatalf("switcher: %v %v", orgs, err)
	}
}

func TestBootstrapOrgOwnerCannotJoinExistingOrg(t *testing.T) {
	s := setup(t)
	f := newFixture(t, s)
	if err := s.BootstrapOrgOwner(context.Background(), f.orgA, f.userB); err == nil {
		t.Fatal("bootstrap_org_owner let a user take over an org that already has members")
	}
}
