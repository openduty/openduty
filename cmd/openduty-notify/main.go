// Command openduty-notify claims due notification rows and delivers them
// through adapters. It is outbound-only.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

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
	log.Info("openduty-notify starting", "version", version.Version)
	// TODO(M1): claim notification rows with FOR UPDATE SKIP LOCKED and dispatch
	// via adapters. Until the notification queue exists this just idles.
	<-ctx.Done()
}
