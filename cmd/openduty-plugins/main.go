// Command openduty-plugins runs Nagios-style check plugins on a schedule and reports each outcome to an OpenDuty
// external check. It runs only files from one directory the operator names, with no shell and an empty
// environment, and it needs nothing from OpenDuty but the result token of each check. It is separate from the
// agent on purpose: the agent never runs other people's programs.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/openduty/openduty/internal/pluginrun"
)

func main() {
	cfgPath := flag.String("config", "plugins.json", "path to the plugins file")
	once := flag.Bool("once", false, "run every plugin once, print the outcome, and exit 1 unless all are ok")
	dry := flag.Bool("dry-run", false, "run the plugins but report nothing to OpenDuty")
	validate := flag.Bool("validate", false, "check the file and that every plugin can be found, then exit")
	flag.Parse()

	cfg, err := pluginrun.LoadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "openduty-plugins:", err)
		os.Exit(2)
	}
	if *validate {
		bad := 0
		for i := range cfg.Checks {
			if _, err := pluginrun.Resolve(cfg.PluginDir, cfg.Checks[i].Run[0]); err != nil {
				fmt.Fprintf(os.Stderr, "check %d: %v\n", i+1, err)
				bad++
			}
		}
		if bad > 0 {
			os.Exit(2)
		}
		fmt.Printf("ok: %d plugins in %s\n", len(cfg.Checks), cfg.PluginDir)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ok := pluginrun.Run(ctx, cfg, pluginrun.Options{Once: *once, DryRun: *dry, Log: log,
		OnResult: func(k *pluginrun.Check, r pluginrun.Result) {
			if *once {
				fmt.Printf("%-8s %s: %s (%d ms)\n", r.Status, k.Run[0], r.Message, r.LatencyMS)
			}
		}})
	if *once && !ok {
		os.Exit(1)
	}
}
