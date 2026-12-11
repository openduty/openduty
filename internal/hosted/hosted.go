// Package hosted describes the shared check locations an operator runs for every customer of an instance
// (app.openduty.com, say), and the credentials those locations use to reach core. It is configuration only:
// no database, no network.
package hosted

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Location is one place checks can run from.
type Location struct {
	Slug      string
	Name      string
	TokenHash [32]byte // SHA-256 of the token the agents of this location present to core
}

// Catalog is the set of locations an instance offers. The zero value offers none.
type Catalog []Location

var slugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,23}$`)

// Parse reads OPENDUTY_HOSTED_LOCATIONS: entries separated by ";", each "slug|Display name|sha256-of-token"
// (64 hex characters). Only a hash of each location's token is configured, so the instance's settings do
// not contain anything that could be used to impersonate a location. An empty value offers no locations.
func Parse(v string) (Catalog, error) {
	var out Catalog
	seen := map[string]bool{}
	for _, entry := range strings.Split(v, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		parts := strings.Split(entry, "|")
		if len(parts) != 3 {
			return nil, fmt.Errorf("hosted: %q is not slug|name|sha256", entry)
		}
		slug, name, hexHash := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), strings.TrimSpace(parts[2])
		if !slugRE.MatchString(slug) {
			return nil, fmt.Errorf("hosted: slug %q must be 2-24 lower-case letters, digits or dashes", slug)
		}
		if seen[slug] {
			return nil, fmt.Errorf("hosted: location %q is listed twice", slug)
		}
		seen[slug] = true
		if name == "" || utf8.RuneCountInString(name) > 40 || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return nil, fmt.Errorf("hosted: name of %q must be 1-40 characters on one line", slug)
		}
		raw, err := hex.DecodeString(hexHash)
		if err != nil || len(raw) != 32 {
			return nil, fmt.Errorf("hosted: the token hash of %q must be 64 hex characters (the SHA-256 of the token)", slug)
		}
		var l Location
		l.Slug, l.Name = slug, name
		copy(l.TokenHash[:], raw)
		out = append(out, l)
	}
	return out, nil
}

// Get returns the location with that slug.
func (c Catalog) Get(slug string) (Location, bool) {
	for _, l := range c {
		if l.Slug == slug {
			return l, true
		}
	}
	return Location{}, false
}

// ByToken returns the location a presented token belongs to. Every entry is compared, in constant time,
// so the answer does not depend on which location matched.
func (c Catalog) ByToken(token string) (Location, bool) {
	if token == "" {
		return Location{}, false
	}
	sum := sha256.Sum256([]byte(token))
	var found Location
	ok := 0
	for _, l := range c {
		if subtle.ConstantTimeCompare(sum[:], l.TokenHash[:]) == 1 {
			found, ok = l, 1
		}
	}
	return found, ok == 1
}

// HashToken is the value to put in the configuration for a token.
func HashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// Reserved labels: a customer cannot give their own agent either, so a label can only mean a hosted location.
var Reserved = []string{"hosted", "hosted_location"}

// ErrNotEnabled is returned when a location is not enabled for an organization.
var ErrNotEnabled = errors.New("that location is not enabled for this organization")
