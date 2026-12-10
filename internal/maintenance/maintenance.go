// Package maintenance decides when a planned maintenance window is in effect.
// A window is a first occurrence (start, end) plus an optional daily or weekly
// repeat. Repeats keep the local wall-clock time in the window's time zone, so a
// 02:00 window stays at 02:00 through daylight-saving changes.
package maintenance

import (
	"errors"
	"time"
)

type Window struct {
	Start, End time.Time
	Recurrence string // "none", "daily" or "weekly"
	Until      *time.Time
	Zone       string // IANA name; "" = UTC
}

var ErrInvalid = errors.New("maintenance: invalid window")

const maxLead = 366 * 24 * time.Hour // how far ahead UpcomingWithin looks

func (w Window) loc() *time.Location {
	if w.Zone == "" {
		return time.UTC
	}
	l, err := time.LoadLocation(w.Zone)
	if err != nil {
		return time.UTC
	}
	return l
}

// Validate checks a window before it is stored.
func (w Window) Validate() error {
	if w.End.IsZero() || w.Start.IsZero() || !w.End.After(w.Start) {
		return errors.New("a window must end after it starts")
	}
	if w.Zone != "" {
		if _, err := time.LoadLocation(w.Zone); err != nil {
			return errors.New("unknown time zone")
		}
	}
	d := w.End.Sub(w.Start)
	switch w.Recurrence {
	case "", "none":
		if d > 30*24*time.Hour {
			return errors.New("a window can last at most 30 days")
		}
	case "daily":
		if d > 24*time.Hour {
			return errors.New("a daily window cannot be longer than 24 hours")
		}
	case "weekly":
		if d > 7*24*time.Hour {
			return errors.New("a weekly window cannot be longer than 7 days")
		}
	default:
		return errors.New("recurrence must be none, daily or weekly")
	}
	if w.Until != nil && !w.Until.After(w.Start) {
		return errors.New("repeat-until must be after the start")
	}
	return nil
}

// occurrence returns the k-th occurrence (k = 0 is the first).
func (w Window) occurrence(k int) (time.Time, time.Time) {
	l := w.loc()
	s := w.Start.In(l)
	dur := w.End.Sub(w.Start)
	switch w.Recurrence {
	case "daily":
		s = s.AddDate(0, 0, k)
	case "weekly":
		s = s.AddDate(0, 0, 7*k)
	}
	return s, s.Add(dur)
}

func (w Window) recurs() bool { return w.Recurrence == "daily" || w.Recurrence == "weekly" }

func (w Window) period() time.Duration {
	if w.Recurrence == "weekly" {
		return 7 * 24 * time.Hour
	}
	return 24 * time.Hour
}

// ActiveAt reports whether t falls inside an occurrence and, if so, when that
// occurrence ends.
func (w Window) ActiveAt(t time.Time) (end time.Time, ok bool) {
	if t.Before(w.Start) {
		return time.Time{}, false
	}
	if !w.recurs() {
		return w.End, t.Before(w.End)
	}
	// Estimate the occurrence index, then check its neighbours (DST shifts an
	// occurrence by an hour, which can move it across an index boundary).
	k := int(t.Sub(w.Start) / w.period())
	for _, i := range []int{k - 1, k, k + 1} {
		if i < 0 {
			continue
		}
		s, e := w.occurrence(i)
		if w.Until != nil && !s.Before(*w.Until) {
			continue
		}
		if !t.Before(s) && t.Before(e) {
			return e, true
		}
	}
	return time.Time{}, false
}

// NextStart is the start of the first occurrence beginning after t.
func (w Window) NextStart(t time.Time) (time.Time, bool) {
	if t.Before(w.Start) {
		return w.Start, true
	}
	if !w.recurs() {
		return time.Time{}, false
	}
	k := int(t.Sub(w.Start)/w.period()) - 1
	if k < 0 {
		k = 0
	}
	for i := k; i < k+4; i++ {
		s, _ := w.occurrence(i)
		if w.Until != nil && !s.Before(*w.Until) {
			return time.Time{}, false
		}
		if s.After(t) {
			return s, true
		}
	}
	return time.Time{}, false
}

// Upcoming lists up to n occurrences starting after t and within the lead time.
func (w Window) Upcoming(t time.Time, n int) [][2]time.Time {
	var out [][2]time.Time
	cur := t
	for len(out) < n {
		s, ok := w.NextStart(cur)
		if !ok || s.Sub(t) > maxLead {
			break
		}
		_, e := w.occurrenceStartingAt(s)
		out = append(out, [2]time.Time{s, e})
		cur = s
	}
	return out
}

func (w Window) occurrenceStartingAt(s time.Time) (time.Time, time.Time) {
	if !w.recurs() {
		return w.Start, w.End
	}
	return s, s.Add(w.End.Sub(w.Start))
}
