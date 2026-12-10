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

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/notify"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/version"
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
	}
	if len(cfg.Signer.Secret) == 0 {
		log.Warn("OPENDUTY_SIGNING_SECRET is not set: notifications will carry no acknowledge links")
	}
	n := map[string]notify.Notifier{}
	add := func(x notify.Notifier) { n[x.Kind()] = x }
	add(notify.Webhook{Cfg: cfg, Secret: os.Getenv("OPENDUTY_WEBHOOK_SECRET")})
	add(notify.Slack{Cfg: cfg})
	add(notify.Ntfy{Cfg: cfg})
	if t := os.Getenv("OPENDUTY_TELEGRAM_BOT_TOKEN"); t != "" {
		add(notify.Telegram{Cfg: cfg, Token: t})
	}
	if t := os.Getenv("OPENDUTY_PUSHOVER_APP_TOKEN"); t != "" {
		add(notify.Pushover{Cfg: cfg, Token: t})
	}
	if a := os.Getenv("OPENDUTY_SMTP_ADDR"); a != "" {
		add(notify.SMTP{Addr: a, From: os.Getenv("OPENDUTY_SMTP_FROM"), Username: os.Getenv("OPENDUTY_SMTP_USER"), Password: os.Getenv("OPENDUTY_SMTP_PASSWORD")})
	}
	kinds := make([]string, 0, len(n))
	for k := range n {
		kinds = append(kinds, k)
	}
	log.Info("adapters enabled", "kinds", strings.Join(kinds, ","))

	host, _ := os.Hostname()
	w := &notify.Worker{ID: fmt.Sprintf("%s-%d", host, os.Getpid()), Store: tenancy.NewStore(appPool), ClaimPool: claimPool,
		Notifiers: n, Cfg: cfg, ListenURL: os.Getenv("OPENDUTY_LISTEN_DATABASE_URL"), Log: log}
	return w.Run(ctx)
}
