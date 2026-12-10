// Command openduty-relay is the optional push relay (APNs and FCM) that lets a
// self-hosted OpenDuty deliver push without holding Apple or Google
// credentials. See guides/push-relay.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/openduty/openduty/internal/relay"
	"github.com/openduty/openduty/internal/version"
)

func main() {
	showVersion := flag.Bool("version", false, "print version and exit")
	healthcheck := flag.Bool("healthcheck", false, "probe /healthz and exit")
	listen := flag.String("listen", env("OPENDUTY_RELAY_LISTEN", ":8090"), "listen address (put TLS in front)")
	state := flag.String("state", env("OPENDUTY_RELAY_STATE", "/data/relay.json"), "state file (instances, public keys, device tokens)")
	flag.Parse()
	if *showVersion {
		fmt.Println(version.Version)
		return
	}
	if *healthcheck {
		c := &http.Client{Timeout: 3 * time.Second}
		resp, err := c.Get("http://127.0.0.1" + *listen + "/healthz")
		if err != nil || resp.StatusCode != 200 {
			os.Exit(1)
		}
		return
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	store, err := relay.NewMemStore(*state)
	if err != nil {
		log.Error("state", "err", err)
		os.Exit(1)
	}
	senders := relay.Multi{}
	if p := os.Getenv("OPENDUTY_RELAY_FCM_SERVICE_ACCOUNT_FILE"); p != "" {
		raw, err := os.ReadFile(p)
		if err == nil {
			var f *relay.FCM
			if f, err = relay.FCMFromServiceAccount(raw); err == nil {
				senders["fcm"] = f
			}
		}
		if err != nil {
			log.Error("fcm", "err", err)
			os.Exit(1)
		}
	}
	if p := os.Getenv("OPENDUTY_RELAY_APNS_KEY_FILE"); p != "" {
		raw, err := os.ReadFile(p)
		if err == nil {
			var a *relay.APNs
			if a, err = relay.APNsFromP8(raw, os.Getenv("OPENDUTY_RELAY_APNS_KEY_ID"), os.Getenv("OPENDUTY_RELAY_APNS_TEAM_ID"), os.Getenv("OPENDUTY_RELAY_APNS_TOPIC")); err == nil {
				senders["apns"] = a
			}
		}
		if err != nil {
			log.Error("apns", "err", err)
			os.Exit(1)
		}
	}
	if len(senders) == 0 {
		log.Warn("no APNs or FCM credentials configured: pushes will fail until they are")
	}
	srv := &http.Server{Addr: *listen, Handler: (&relay.Server{Store: store, Sender: senders}).Handler(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 20 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	}()
	log.Info("openduty-relay listening", "addr", *listen, "version", version.Version, "platforms", len(senders))
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
