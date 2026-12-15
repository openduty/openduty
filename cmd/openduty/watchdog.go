package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/notify"
	"github.com/openduty/openduty/internal/sealed"
	"github.com/openduty/openduty/internal/selfmon"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/watchdog"
)

func startWatchdogs(ctx context.Context, log *slog.Logger, pool *pgxpool.Pool, store *tenancy.Store) ([]*watchdog.Watchdog, error) {
	ids := strings.FieldsFunc(env("OPENDUTY_WATCHDOG_ORG_IDS", os.Getenv("OPENDUTY_WATCHDOG_ORG_ID")), func(r rune) bool { return r == ',' || r == ' ' })
	if len(ids) == 0 {
		return nil, errors.New("set OPENDUTY_WATCHDOG_ORG_ID or OPENDUTY_WATCHDOG_ORG_IDS")
	}
	dir := os.Getenv("OPENDUTY_WATCHDOG_SNAPSHOT_DIR")
	key := sealed.Key([]byte(os.Getenv("OPENDUTY_SIGNING_SECRET")))
	if dir != "" {
		if len(key) == 0 {
			return nil, errors.New("watchdog snapshots require OPENDUTY_SIGNING_SECRET")
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	cfg := notify.Config{BaseURL: env("OPENDUTY_BASE_URL", "http://localhost:8080"), BlockPrivate: os.Getenv("OPENDUTY_BLOCK_PRIVATE_NETS") == "true"}
	var out []*watchdog.Watchdog
	seen := map[string]bool{}
	for _, id := range ids {
		var uuid pgtype.UUID
		if err := uuid.Scan(id); err != nil {
			return nil, errors.New("invalid watchdog organization UUID")
		}
		id = uuid.String()
		if seen[id] {
			continue
		}
		seen[id] = true
		wd := &watchdog.Watchdog{Pool: pool, Store: store, OrgID: id, Notifiers: notify.FromEnv(cfg), Cfg: cfg, Log: log.With("watchdog_org", id),
			Thresholds: selfmon.Thresholds{StallAfter: envDuration("OPENDUTY_STALL_AFTER", time.Minute)},
			MaxAge:     envDuration("OPENDUTY_WATCHDOG_MAX_AGE", time.Hour), Refresh: time.Minute}
		if dir != "" {
			wd.SnapshotPath = filepath.Join(dir, id+".sealed")
			wd.SnapshotKey = key
			if err := wd.Restore(); err != nil {
				wd.Log.Warn("watchdog snapshot unavailable", "err", err)
			}
		}
		out = append(out, wd)
	}
	for _, wd := range out {
		go wd.Run(ctx)
	}
	return out, nil
}

func watchdogHealth(watchdogs []*watchdog.Watchdog) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for _, wd := range watchdogs {
			if !wd.Healthy() {
				http.Error(w, "watchdog degraded", http.StatusServiceUnavailable)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	}
}
