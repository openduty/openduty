package pluginrun

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/openduty/openduty/internal/extreport"
)

// Options tune a run.
type Options struct {
	Once        bool // run every plugin once and return
	DryRun      bool // run, print, report nothing
	Concurrency int  // plugins running at once; default 8
	Log         *slog.Logger
	OnResult    func(k *Check, r Result)
}

// Run executes each configured plugin on its own schedule until ctx ends, or once each with Options.Once. It
// returns true if every plugin reported ok and every report was accepted (meaningful with Once).
//
// A result that cannot be delivered is retried briefly, then dropped: the next run replaces it, and if the
// runner cannot reach OpenDuty for long enough, OpenDuty itself raises "has not reported" for the check.
func Run(ctx context.Context, cfg *Config, o Options) bool {
	log := o.Log
	if log == nil {
		log = slog.Default()
	}
	n := o.Concurrency
	if n < 1 {
		n = 8
	}
	sem := make(chan struct{}, n)
	rep := &extreport.Reporter{Server: cfg.Server, Log: log}
	var mu sync.Mutex
	allOK := true
	fail := func() { mu.Lock(); allOK = false; mu.Unlock() }

	runOne := func(k *Check) {
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			return
		}
		res := Exec(ctx, cfg.PluginDir, k)
		if ctx.Err() != nil {
			return
		}
		if o.OnResult != nil {
			o.OnResult(k, res)
		}
		if res.Status != "ok" {
			fail()
		}
		log.Info("plugin finished", "plugin", k.Run[0], "status", res.Status, "ms", res.LatencyMS)
		if o.DryRun {
			return
		}
		if err := rep.Report(ctx, k.ID, os.Getenv(k.TokenEnv), res.Payload()); err != nil && ctx.Err() == nil {
			fail()
			log.Error("could not report the result", "plugin", k.Run[0], "err", err)
		}
	}

	var wg sync.WaitGroup
	for i := range cfg.Checks {
		k := &cfg.Checks[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			runOne(k)
			if o.Once {
				return
			}
			t := time.NewTicker(k.EveryDur())
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					runOne(k)
				}
			}
		}()
	}
	wg.Wait()
	return allOK
}
