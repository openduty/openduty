package api

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestNotificationChannels(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner, err := pgx.Connect(ctx, os.Getenv("OPENDUTY_TEST_OWNER_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	ids := []string{uniq("notify"), uniq("other")}
	defer owner.Exec(ctx, "DELETE FROM notify_capability WHERE worker=ANY($1)", ids)
	report := func(id string, kinds ...string) {
		t.Helper()
		if _, err := e.claim.Exec(ctx, "SELECT report_notify_capabilities($1,$2)", id, kinds); err != nil {
			t.Fatal(err)
		}
	}
	check := func(workers, email int) {
		t.Helper()
		var got struct {
			Workers  int
			Channels map[string]int
		}
		e.call("GET", "/api/v1/me/notification-channels", e.token, nil, 200, &got)
		if got.Workers != workers || got.Channels["email"] != email || got.Channels["webhook"] != workers {
			t.Fatalf("unexpected report %+v", got)
		}
	}
	t.Setenv("OPENDUTY_SMTP_ADDR", "api-only.example")
	check(0, 0)
	report(ids[0], "webhook")
	check(1, 0)
	report(ids[1], "webhook", "email")
	check(2, 1)
	report(ids[0], "webhook", "email")
	check(2, 2)
	if _, err := owner.Exec(ctx, "UPDATE notify_capability SET reported_at=now()-interval '2 minutes' WHERE worker=ANY($1)", ids); err != nil {
		t.Fatal(err)
	}
	check(0, 0)
}
