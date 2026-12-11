package hosted

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Limits are the per-organization caps an operator can set. A zero field means the default.
type Limits struct {
	Locations int // hosted locations one organization may turn on
	Checks    int // checks one organization may run from hosted locations
	Domains   int // verified domains one organization may hold
}

// Defaults are what an instance uses until the operator says otherwise.
var Defaults = Limits{Locations: 5, Checks: 25, Domains: 20}

// With fills zero fields from the defaults.
func (l Limits) With() Limits {
	if l.Locations <= 0 {
		l.Locations = Defaults.Locations
	}
	if l.Checks <= 0 {
		l.Checks = Defaults.Checks
	}
	if l.Domains <= 0 {
		l.Domains = Defaults.Domains
	}
	return l
}

// ParseLimits reads OPENDUTY_HOSTED_MAX_LOCATIONS, _MAX_CHECKS and _MAX_DOMAINS (each 1 to 1000; empty means
// the default). A mistake is an error, so a typo cannot silently lift a cap.
func ParseLimits(get func(string) string) (Limits, error) {
	var l Limits
	for _, f := range []struct {
		env string
		to  *int
	}{{"OPENDUTY_HOSTED_MAX_LOCATIONS", &l.Locations}, {"OPENDUTY_HOSTED_MAX_CHECKS", &l.Checks}, {"OPENDUTY_HOSTED_MAX_DOMAINS", &l.Domains}} {
		v := strings.TrimSpace(get(f.env))
		if v == "" {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			return Limits{}, fmt.Errorf("%s must be a whole number from 1 to 1000, got %q", f.env, v)
		}
		*f.to = n
	}
	return l, nil
}

// Source serves the catalog and re-reads it from a file when that file changes, so an operator can add or
// remove a location without restarting core. A file that no longer parses is ignored (the last good catalog
// stays in force) and the problem is reported through OnError.
type Source struct {
	Path    string
	OnError func(error)
	Every   time.Duration // how often to look at the file; default 5 seconds

	mu      sync.Mutex
	cat     Catalog
	mtime   time.Time
	size    int64
	checked time.Time
}

// NewSource loads path now; the first load must succeed.
func NewSource(path string) (*Source, error) {
	s := &Source{Path: path}
	if err := s.load(); err != nil {
		return nil, err
	}
	s.checked = time.Now()
	return s, nil
}

func (s *Source) load() error {
	st, err := os.Stat(s.Path)
	if err != nil {
		return fmt.Errorf("hosted: %w", err)
	}
	b, err := os.ReadFile(s.Path)
	if err != nil {
		return fmt.Errorf("hosted: %w", err)
	}
	// One entry per line (or ";"); lines starting with # are comments.
	var lines []string
	for _, ln := range strings.Split(string(b), "\n") {
		if t := strings.TrimSpace(ln); t != "" && !strings.HasPrefix(t, "#") {
			lines = append(lines, t)
		}
	}
	c, err := Parse(strings.Join(lines, ";"))
	if err != nil {
		return err
	}
	s.cat, s.mtime, s.size = c, st.ModTime(), st.Size()
	return nil
}

// Catalog returns the current catalog.
func (s *Source) Catalog() Catalog {
	s.mu.Lock()
	defer s.mu.Unlock()
	every := s.Every
	if every <= 0 {
		every = 5 * time.Second
	}
	if now := time.Now(); now.Sub(s.checked) >= every {
		s.checked = now
		if st, err := os.Stat(s.Path); err == nil && (!st.ModTime().Equal(s.mtime) || st.Size() != s.size) {
			if err := s.load(); err != nil {
				// Remember we saw this version so one bad edit is reported once, not every few seconds.
				s.mtime, s.size = st.ModTime(), st.Size()
				if s.OnError != nil {
					s.OnError(err)
				}
			}
		}
	}
	return s.cat
}
