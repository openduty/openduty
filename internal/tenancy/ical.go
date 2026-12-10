package tenancy

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"time"

	"github.com/openduty/openduty/internal/ical"
)

// FeedTokenLen is the length of a calendar token as text (32 random bytes, base64url).
const FeedTokenLen = 43

// NewFeedToken returns a fresh calendar token and the hash that is stored for it.
func NewFeedToken() (token string, hash []byte, err error) {
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return "", nil, err
	}
	token = base64.RawURLEncoding.EncodeToString(raw)
	return token, tokenHash(token), nil
}

// ValidFeedToken reports whether s could be a calendar token, so junk is turned away before any query.
func ValidFeedToken(s string) bool {
	if len(s) != FeedTokenLen {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// Feed is one person's calendar.
type Feed struct {
	Person, Org string
	Shifts      []ical.Shift
}

// ICalFeed returns the shifts behind a calendar token. ok is false for an unknown or revoked token
// and for a person who has left the organization; the three cases look the same to the caller.
func (s *Store) ICalFeed(ctx context.Context, token string) (f Feed, ok bool, err error) {
	if !ValidFeedToken(token) {
		return f, false, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT person, org_name, schedule, schedule_id::text, starts_at, ends_at, source FROM ical_feed($1)`, tokenHash(token))
	if err != nil {
		return f, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var sched, id, src *string
		var a, b *time.Time
		if err := rows.Scan(&f.Person, &f.Org, &sched, &id, &a, &b, &src); err != nil {
			return f, false, err
		}
		ok = true
		if sched != nil && id != nil && a != nil && b != nil && src != nil {
			f.Shifts = append(f.Shifts, ical.Shift{ScheduleID: *id, Schedule: *sched, Start: *a, End: *b, Override: *src == "override"})
		}
	}
	return f, ok, rows.Err()
}
