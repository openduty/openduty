// Command openduty-browser runs browser journeys in headless Chrome or Chromium and reports each result to an
// OpenDuty external check. Run it as its own process, on its own machine or container: it is the only
// OpenDuty program that starts a browser, and it needs nothing from OpenDuty but the public API and one
// result token per journey.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/openduty/openduty/internal/browserrun"
)

func main() {
	cfgPath := flag.String("config", "browser.json", "path to the journeys file")
	once := flag.Bool("once", false, "run every journey once, print the outcome, and exit 1 if any failed")
	dry := flag.Bool("dry-run", false, "run the journeys but report nothing to OpenDuty")
	check := flag.Bool("validate", false, "check the file and the browser, then exit")
	flag.Parse()

	cfg, err := browserrun.LoadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "openduty-browser:", err)
		os.Exit(2)
	}
	if *check {
		p, err := browserrun.FindChrome(cfg.Chrome)
		if err != nil {
			fmt.Fprintln(os.Stderr, "openduty-browser:", err)
			os.Exit(2)
		}
		fmt.Printf("ok: %d journeys, browser %s\n", len(cfg.Journeys), p)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ok, err := browserrun.Run(ctx, cfg, browserrun.Options{Once: *once, DryRun: *dry, Log: log,
		OnResult: func(j *browserrun.Journey, r browserrun.Result) {
			if !*once {
				return
			}
			status := "passed"
			if r.Infra != nil {
				status = "could not run: " + r.Infra.Error()
			} else if !r.OK {
				status = "FAILED: " + r.Message()
			}
			fmt.Printf("%s: %s (%d ms)\n", j.Name, status, r.TotalMS)
			for i, s := range r.Steps {
				mark := "ok  "
				if !s.OK {
					mark = "FAIL"
				}
				fmt.Printf("  %d. %s %-40s %5d ms %s\n", i+1, mark, s.Name, s.MS, s.Error)
			}
		}})
	if err != nil {
		fmt.Fprintln(os.Stderr, "openduty-browser:", err)
		os.Exit(2)
	}
	if *once && !ok {
		os.Exit(1)
	}
}
