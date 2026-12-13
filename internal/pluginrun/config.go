// Package pluginrun runs Nagios-style check plugins on a schedule and reports each outcome to an OpenDuty
// external check. It is a client of the public API only, and it is the one OpenDuty component that starts
// programs other people wrote, so it is kept out of core and out of the agent, and the executables it may run
// are limited to the files in one directory the operator controls.
package pluginrun

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	DefaultTimeout = 30 * time.Second
	MaxTimeout     = 5 * time.Minute
	DefaultEvery   = time.Minute
	MinEvery       = 10 * time.Second
	MaxEvery       = 24 * time.Hour

	MaxOutput   = 64 * 1024 // what is read from a plugin's standard output; the rest is discarded
	MaxMessage  = 500       // characters of the first line that are reported
	MaxPerfData = 2048      // bytes of performance data kept in the result's details
	MaxArgs     = 64
	MaxArgLen   = 1024
	MaxChecks   = 200
)

// Config is the file the operator controls. It is never fetched from the server.
type Config struct {
	Server    string  `json:"server"`
	PluginDir string  `json:"plugin_dir"`
	Checks    []Check `json:"checks"`
}

// Check is one plugin run on a schedule, reporting to one external check.
type Check struct {
	ID       string `json:"id"`        // the external check's id
	TokenEnv string `json:"token_env"` // the environment variable holding that check's result token
	// Run is the plugin file name followed by its arguments. There is no shell: each element is one argument.
	Run     []string `json:"run"`
	Every   string   `json:"every"`   // default 1m, from 10s to 24h
	Timeout string   `json:"timeout"` // default 30s, at most 5m
	// Env is the whole environment the plugin gets, apart from what EnvFrom copies in. Nothing else is inherited.
	Env     map[string]string `json:"env"`
	EnvFrom []string          `json:"env_from"` // names of variables to copy from the runner's own environment
}

var (
	idRe  = regexp.MustCompile(`^[0-9a-fA-F-]{36}$`)
	envRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// LoadConfig reads and validates the file. An unknown key is an error: a misspelt option that is silently
// ignored is how a safeguard gets lost.
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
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
	st, err := os.Stat(c.PluginDir)
	if err != nil || !st.IsDir() || !strings.HasPrefix(c.PluginDir, "/") {
		return errors.New("plugin_dir must be the absolute path of an existing directory")
	}
	if len(c.Checks) == 0 || len(c.Checks) > MaxChecks {
		return fmt.Errorf("checks must hold 1 to %d entries", MaxChecks)
	}
	seen := map[string]bool{}
	for i := range c.Checks {
		k := &c.Checks[i]
		if err := k.Validate(); err != nil {
			return fmt.Errorf("check %d (%s): %w", i+1, k.label(), err)
		}
		if seen[strings.ToLower(k.ID)] {
			return fmt.Errorf("check %d (%s): id %s is used by another entry", i+1, k.label(), k.ID)
		}
		seen[strings.ToLower(k.ID)] = true
	}
	return nil
}

func (k *Check) label() string {
	if len(k.Run) > 0 {
		return k.Run[0]
	}
	return k.ID
}

// PlainName reports whether name is a bare file name: no path separator, not a relative marker, nothing that
// could make a path out of it.
func PlainName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 255 &&
		!strings.ContainsAny(name, "/\\\x00") && !strings.HasPrefix(name, "-")
}

func (k *Check) Validate() error {
	switch {
	case !idRe.MatchString(k.ID):
		return errors.New("id must be the id of an external check")
	case k.TokenEnv == "" || !envRe.MatchString(k.TokenEnv):
		return errors.New("token_env must name an environment variable")
	case os.Getenv(k.TokenEnv) == "":
		return fmt.Errorf("the environment variable %s is empty", k.TokenEnv)
	case len(k.Run) == 0:
		return errors.New("run must start with the plugin's file name")
	case !PlainName(k.Run[0]):
		return errors.New("the plugin must be a plain file name inside plugin_dir, not a path")
	case len(k.Run) > MaxArgs:
		return fmt.Errorf("at most %d arguments", MaxArgs-1)
	}
	for _, a := range k.Run {
		if len(a) > MaxArgLen || strings.ContainsRune(a, 0) {
			return errors.New("an argument is too long or contains a NUL byte")
		}
	}
	if _, err := dur(k.Every, DefaultEvery, MinEvery, MaxEvery); err != nil {
		return fmt.Errorf("every: %w", err)
	}
	if _, err := dur(k.Timeout, DefaultTimeout, time.Second, MaxTimeout); err != nil {
		return fmt.Errorf("timeout: %w", err)
	}
	if len(k.Env)+len(k.EnvFrom) > 32 {
		return errors.New("at most 32 environment variables")
	}
	for n, v := range k.Env {
		if !envRe.MatchString(n) || strings.ContainsRune(v, 0) || len(v) > 4096 {
			return fmt.Errorf("env %q is not valid", n)
		}
	}
	for _, n := range k.EnvFrom {
		if !envRe.MatchString(n) {
			return fmt.Errorf("env_from %q is not a variable name", n)
		}
		if _, dup := k.Env[n]; dup {
			return fmt.Errorf("env_from %q is also set in env", n)
		}
	}
	return nil
}

func dur(s string, def, min, max time.Duration) (time.Duration, error) {
	if s == "" {
		return def, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("%q is not a duration such as 30s or 5m", s)
	}
	if d < min || d > max {
		return 0, fmt.Errorf("must be from %s to %s", min, max)
	}
	return d, nil
}

// Every and Timeout are the validated durations.
func (k *Check) EveryDur() time.Duration {
	d, _ := dur(k.Every, DefaultEvery, MinEvery, MaxEvery)
	return d
}
func (k *Check) TimeoutDur() time.Duration {
	d, _ := dur(k.Timeout, DefaultTimeout, time.Second, MaxTimeout)
	return d
}
