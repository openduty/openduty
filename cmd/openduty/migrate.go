package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/openduty/openduty/internal/db"
)

// runMigrate implements `openduty migrate`: apply pending migrations as the
// owner role and exit. Use it as a deploy step (a Helm hook, systemd
// ExecStartPre) so long-running processes never need the owner credential.
func runMigrate() int {
	url := os.Getenv("OPENDUTY_OWNER_DATABASE_URL")
	if url == "" {
		fmt.Fprintln(os.Stderr, "openduty migrate: OPENDUTY_OWNER_DATABASE_URL is required")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	conn, err := connectRetry(ctx, url)
	if err != nil {
		fmt.Fprintln(os.Stderr, "openduty migrate: connect:", err)
		return 1
	}
	defer conn.Close(ctx)
	applied, err := db.Migrate(ctx, conn)
	if err != nil {
		fmt.Fprintln(os.Stderr, "openduty migrate:", err)
		return 1
	}
	fmt.Printf("migrations applied: %d\n", len(applied))
	return 0
}
