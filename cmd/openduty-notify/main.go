// Command openduty-notify claims due notification rows and delivers them
// through adapters. It is outbound-only: it needs no ingress.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/notify"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/version"
	"github.com/openduty/openduty/internal/webpush"
	"github.com/openduty/openduty/internal/workqueue"
)

func main() {
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version.Version)
		return
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, log); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("openduty-notify exited", "err", err)
		os.Exit(1)
	}
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func run(ctx context.Context, log *slog.Logger) error {
	log.Info("openduty-notify starting", "version", version.Version)
	appURL, claimURL := os.Getenv("OPENDUTY_DATABASE_URL"), os.Getenv("OPENDUTY_CLAIM_DATABASE_URL")
	if appURL == "" || claimURL == "" {
		return errors.New("OPENDUTY_DATABASE_URL and OPENDUTY_CLAIM_DATABASE_URL are required")
	}
	appPool, err := pgxpool.New(ctx, appURL)
	if err != nil {
		return err
	}
	defer appPool.Close()
	claimPool, err := pgxpool.New(ctx, claimURL)
	if err != nil {
		return err
	}
	defer claimPool.Close()

	cfg := notify.Config{
		BaseURL:      env("OPENDUTY_BASE_URL", "http://localhost:8080"),
		Signer:       ackurl.Signer{Secret: []byte(os.Getenv("OPENDUTY_SIGNING_SECRET"))},
		BlockPrivate: os.Getenv("OPENDUTY_BLOCK_PRIVATE_NETS") == "true",
		// Same rule as core: pages are at BaseURL/status/<slug> unless running multi-tenant.
		StatusSingleOrg: os.Getenv("OPENDUTY_MULTI_TENANT") != "true",
	}
	if len(cfg.Signer.Secret) == 0 {
		log.Warn("OPENDUTY_SIGNING_SECRET is not set: notifications will carry no acknowledge links")
	}
	if _, err := webpush.FromEnv(cfg.BlockPrivate); err != nil {
		return err // a half-configured channel must not quietly turn itself off
	}
	n := notify.FromEnv(cfg)
	kinds := notify.Kinds(n)
	log.Info("adapters enabled", "kinds", strings.Join(kinds, ","))

	host, _ := os.Hostname()
	slots, err := workqueue.Concurrency("OPENDUTY_NOTIFY_CONCURRENCY", 8)
	if err != nil {
		return err
	}
	store := tenancy.NewStore(appPool)
	store.SetSigningSecret(cfg.Signer.Secret)
	w := &notify.Worker{Concurrency: slots, ID: fmt.Sprintf("%s-%d", host, os.Getpid()), Store: store, ClaimPool: claimPool,
		Notifiers: n, Cfg: cfg, ListenURL: os.Getenv("OPENDUTY_LISTEN_DATABASE_URL"), Log: log}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go reportCapabilities(ctx, claimPool, w.ID, kinds, log)
	return w.Run(ctx)
}

func reportCapabilities(ctx context.Context, pool *pgxpool.Pool, id string, kinds []string, log *slog.Logger) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		attempt, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := pool.Exec(attempt, "SELECT report_notify_capabilities($1,$2)", id, kinds)
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Warn("cannot report notification channels", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
