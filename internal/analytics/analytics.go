// Package analytics holds the arithmetic behind the reporting page. The queries live in
// internal/api; what is here is pure, so the parts that are easy to get subtly wrong
// (overlapping shifts, empty days, bad periods) are tested without a database.
package analytics

import (
	"errors"
	"sort"
	"time"
)

const (
	MaxPeriod     = 366 * 24 * time.Hour
	DefaultPeriod = 30 * 24 * time.Hour
)

// Period validates a requested reporting window. A zero from means "default period before to";
// a zero to means now.
func Period(from, to, now time.Time) (time.Time, time.Time, error) {
	if to.IsZero() {
		to = now
	}
	if from.IsZero() {
		from = to.Add(-DefaultPeriod)
	}
	switch {
	case !to.After(from):
		return from, to, errors.New("to must be after from")
	case to.Sub(from) > MaxPeriod:
		return from, to, errors.New("the period can be at most 366 days")
	}
	return from.UTC(), to.UTC(), nil
}

// Span is a half-open interval [Start, End).
type Span struct{ Start, End time.Time }

// MergedHours returns how many hours the spans cover once clipped to [from, to), counting any
// moment covered by several spans once. A person who is on two schedules at the same time is on
// call for that time once, not twice.
func MergedHours(spans []Span, from, to time.Time) float64 {
	var clipped []Span
	for _, s := range spans {
		if s.Start.Before(from) {
			s.Start = from
		}
		if s.End.After(to) {
			s.End = to
		}
		if s.End.After(s.Start) {
			clipped = append(clipped, s)
		}
	}
	sort.Slice(clipped, func(i, j int) bool { return clipped[i].Start.Before(clipped[j].Start) })
	var total time.Duration
	var cur Span
	open := false
	for _, s := range clipped {
		switch {
		case !open:
			cur, open = s, true
		case !s.Start.After(cur.End): // overlapping or touching
			if s.End.After(cur.End) {
				cur.End = s.End
			}
		default:
			total += cur.End.Sub(cur.Start)
			cur = s
		}
	}
	if open {
		total += cur.End.Sub(cur.Start)
	}
	return total.Hours()
}

// Day is one UTC calendar day of counts.
type Day struct {
	Day       time.Time `json:"day"`
	Incidents int       `json:"incidents"`
	Alerts    int       `json:"alerts"`
}

// FillDays returns one entry for every UTC day from the day of from to the day before to
// (or the day of to when it is not midnight), adding zeros for days with no data, so a chart
// of the result has no gaps. Input days are matched by their UTC date.
func FillDays(from, to time.Time, have []Day) []Day {
	byDay := map[time.Time]Day{}
	for _, d := range have {
		k := d.Day.UTC().Truncate(24 * time.Hour)
		cur := byDay[k]
		cur.Day = k
		cur.Incidents += d.Incidents
		cur.Alerts += d.Alerts
		byDay[k] = cur
	}
	start := from.UTC().Truncate(24 * time.Hour)
	last := to.UTC().Add(-time.Nanosecond).Truncate(24 * time.Hour)
	var out []Day
	for d := start; !d.After(last); d = d.Add(24 * time.Hour) {
		x, ok := byDay[d]
		if !ok {
			x = Day{Day: d}
		}
		out = append(out, x)
	}
	return out
}

// NightHour reports whether a local hour (0-23) is outside waking hours: 22:00 up to 08:00.
func NightHour(h int) bool { return h >= 22 || h < 8 }
