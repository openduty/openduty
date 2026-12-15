package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/tenancy"
)

func TestTimerCapacityUnderAPILoad(t *testing.T) {
	url := os.Getenv("OPENDUTY_TEST_APP_URL")
	if url == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const key = "OPENDUTY_TIMER_DB_CONNS"
	t.Setenv(key, "2")
	if _, err := reservedPool(ctx, url, key, 4, 3); err == nil {
		t.Fatal("missing renewal headroom accepted")
	}
	t.Setenv(key, "3")
	app, err := reservedPool(ctx, url, "OPENDUTY_TEST_BUSY_POOL", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	busy, err := app.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Release()
	timers, err := reservedPool(ctx, url, key, 4, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer timers.Close()
	if timers.Config().MaxConns != 3 {
		t.Fatal("timer limit ignored")
	}
	for range 3 {
		c, err := timers.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
	}
}

func TestWatchdogOrganizationsWithoutDatabase(t *testing.T) {
	const a = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	const b = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	t.Setenv("OPENDUTY_WATCHDOG_ORG_IDS", a+","+b+","+a)
	t.Setenv("OPENDUTY_WATCHDOG_SNAPSHOT_DIR", t.TempDir())
	t.Setenv("OPENDUTY_SIGNING_SECRET", "test snapshot key")
	pool, err := pgxpool.New(t.Context(), "postgres://localhost:1/unreachable")
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ws, err := startWatchdogs(ctx, slog.Default(), pool, tenancy.NewStore(pool))
	if err != nil {
		t.Fatal(err)
	}
	if len(ws) != 2 || ws[0].OrgID != a || ws[1].OrgID != b || ws[0].SnapshotPath == ws[1].SnapshotPath {
		t.Fatal("expected separate fallback state per organization")
	}
	w := httptest.NewRecorder()
	watchdogHealth(ws)(w, httptest.NewRequest("GET", "/healthz", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal(w.Code)
	}
}
