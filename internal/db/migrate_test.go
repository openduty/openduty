package db

import (
	"context"
	"os"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
)

func TestLoadMigrationsOrderAndErrors(t *testing.T) {
	fsys := fstest.MapFS{
		"m/0002_b.sql": {Data: []byte("select 2")},
		"m/0001_a.sql": {Data: []byte("select 1")},
		"m/README.md":  {Data: []byte("ignored")},
	}
	ms, err := loadMigrations(fsys, "m")
	if err != nil || len(ms) != 2 || ms[0].version != 1 || ms[1].version != 2 {
		t.Fatalf("got %+v err=%v", ms, err)
	}
	dup := fstest.MapFS{"m/0001_a.sql": {}, "m/1_b.sql": {}}
	if _, err := loadMigrations(dup, "m"); err == nil {
		t.Fatal("want duplicate version error")
	}
	if _, err := loadMigrations(fstest.MapFS{"m/abc.sql": {}}, "m"); err == nil {
		t.Fatal("want bad name error")
	}
}

// Requires OPENDUTY_TEST_OWNER_URL: a database where roles from
// deploy/bootstrap.sql exist and the URL logs in as openduty_owner.
func TestMigrateIdempotent(t *testing.T) {
	url := os.Getenv("OPENDUTY_TEST_OWNER_URL")
	if url == "" {
		t.Skip("OPENDUTY_TEST_OWNER_URL not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	again, err := Migrate(ctx, conn)
	if err != nil || len(again) != 0 {
		t.Fatalf("second run applied %v err=%v", again, err)
	}
}
