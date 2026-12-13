package browserrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// LoadConfig reads and validates the runner's file.
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields() // a misspelt key (a step that silently does nothing) is a mistake worth stopping for
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

func (c *Config) Validate() error {
	u, err := url.Parse(c.Server)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("server must be the http(s) address of OpenDuty")
	}
	if len(c.Journeys) == 0 {
		return errors.New("no journeys")
	}
	seen := map[string]bool{}
	for i := range c.Journeys {
		j := &c.Journeys[i]
		if err := j.Validate(); err != nil {
			return fmt.Errorf("journey %q: %w", j.Name, err)
		}
		if seen[j.CheckID] {
			return fmt.Errorf("journey %q: check_id %s is used by another journey", j.Name, j.CheckID)
		}
		seen[j.CheckID] = true
	}
	return nil
}

// Reporter posts results to OpenDuty.
type Reporter struct {
	Server string
	HTTP   *http.Client
	Log    *slog.Logger
	// Backoff is the wait before the first retry (then doubled each time); default 2 seconds.
	Backoff time.Duration
}

// Report sends one result. It retries a transient failure a few times, then gives up: a result that never
// arrives is exactly what OpenDuty's silence detection is for.
func (r *Reporter) Report(ctx context.Context, checkID, token string, payload map[string]any) error {
	cl := r.HTTP
	if cl == nil {
		cl = &http.Client{Timeout: 20 * time.Second}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(r.Server, "/") + "/api/v1/checks/" + url.PathEscape(checkID) + "/result"
	backoff := r.Backoff
	if backoff <= 0 {
		backoff = 2 * time.Second
	}
	var last error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff << uint(attempt-1)):
			}
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := cl.Do(req)
		if err != nil {
			last = err
			continue
		}
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		switch {
		case resp.StatusCode/100 == 2:
			return nil
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
			last = fmt.Errorf("OpenDuty answered %d", resp.StatusCode)
		default:
			// The token is wrong, the check is gone, or the result was refused: retrying changes nothing.
			return fmt.Errorf("OpenDuty refused the result (%d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
		}
	}
	return last
}

// Options tune a run.
type Options struct {
	Once   bool // run every journey once and return
	DryRun bool // do not report
	Log    *slog.Logger
	// OnResult is called after each run, for the command's output and for tests.
	OnResult func(j *Journey, r Result)
}

// Run executes the configured journeys on their schedules until ctx ends, or once each with Options.Once.
// Journeys run one after another: a browser is heavy, and this process is a dedicated worker. It returns
// true if every journey passed (meaningful with Once).
func Run(ctx context.Context, cfg *Config, o Options) (allOK bool, err error) {
	log := o.Log
	if log == nil {
		log = slog.Default()
	}
	chrome, err := FindChrome(cfg.Chrome)
	if err != nil {
		return false, err
	}
	rep := &Reporter{Server: cfg.Server, Log: log}
	allOK = true
	runOne := func(j *Journey) {
		res := j.Run(ctx, chrome, cfg.NoSandbox)
		if o.OnResult != nil {
			o.OnResult(j, res)
		}
		if res.Infra != nil {
			allOK = false
			// Not a verdict on the site: report nothing, so OpenDuty raises the silence instead of a false outage.
			log.Error("browser could not run the journey; nothing reported", "journey", j.Name, "err", res.Infra)
			return
		}
		if !res.OK {
			allOK = false
		}
		log.Info("journey finished", "journey", j.Name, "ok", res.OK, "ms", res.TotalMS, "failed_step", res.FailedStep)
		if o.DryRun {
			return
		}
		if err := rep.Report(ctx, j.CheckID, os.Getenv(j.TokenEnv), res.Payload()); err != nil && ctx.Err() == nil {
			allOK = false
			log.Error("could not report the result", "journey", j.Name, "err", err)
		}
	}
	if o.Once {
		for i := range cfg.Journeys {
			runOne(&cfg.Journeys[i])
		}
		return allOK, ctx.Err()
	}
	next := make([]time.Time, len(cfg.Journeys))
	for i := range next {
		next[i] = time.Now()
	}
	for ctx.Err() == nil {
		due := -1
		for i := range next {
			if due < 0 || next[i].Before(next[due]) {
				due = i
			}
		}
		if wait := time.Until(next[due]); wait > 0 {
			select {
			case <-ctx.Done():
				return allOK, nil
			case <-time.After(wait):
			}
		}
		j := &cfg.Journeys[due]
		runOne(j)
		every, _ := parseDur(j.Every, 5*time.Minute, time.Minute, 24*time.Hour)
		next[due] = time.Now().Add(every)
	}
	return allOK, nil
}
