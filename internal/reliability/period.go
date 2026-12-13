// Package reliability computes the weekly reliability report: where pages came from, what repeats, which
// objectives are burning, and how much of the load fell outside working hours. Everything is arithmetic over
// data OpenDuty already stores, and the same input gives the same report. No model is involved anywhere.
package reliability

import (
	"errors"
	"time"
)

// LastBoundary is the most recent moment, at or before now, that is the given weekday (0 is Sunday) and hour
// on the wall clock of loc. Calendar arithmetic is done in loc, so a week that contains a daylight-saving
// change still ends at the same local hour.
func LastBoundary(now time.Time, loc *time.Location, weekday, hour int) time.Time {
	n := now.In(loc)
	for i := 0; i <= 7; i++ {
		d := n.AddDate(0, 0, -i)
		if int(d.Weekday()) != weekday {
			continue
		}
		t := time.Date(d.Year(), d.Month(), d.Day(), hour, 0, 0, 0, loc)
		if !t.After(now) {
			return t.UTC()
		}
	}
	return now.UTC() // unreachable for valid weekday and hour
}

// NextBoundary is the first such moment strictly after the given time.
func NextBoundary(after time.Time, loc *time.Location, weekday, hour int) time.Time {
	n := after.In(loc)
	for i := 0; i <= 8; i++ {
		d := n.AddDate(0, 0, i)
		if int(d.Weekday()) != weekday {
			continue
		}
		t := time.Date(d.Year(), d.Month(), d.Day(), hour, 0, 0, 0, loc)
		if t.After(after) {
			return t.UTC()
		}
	}
	return after.Add(7 * 24 * time.Hour).UTC()
}

// WeekEnding returns the seven calendar days that end at end, as seen in loc: the start is the same local
// wall-clock time a week earlier, so the period is 167 or 169 hours across a clock change and never loses a day.
func WeekEnding(end time.Time, loc *time.Location) (from, to time.Time) {
	e := end.In(loc)
	return e.AddDate(0, 0, -7).UTC(), end.UTC()
}

// Window validates a reporting period asked for by hand: at most 92 days.
func Window(from, to time.Time) error {
	switch {
	case !to.After(from):
		return errors.New("to must be after from")
	case to.Sub(from) > 92*24*time.Hour:
		return errors.New("a report covers at most 92 days")
	}
	return nil
}

// Previous is the period of the same length that ends where this one starts.
func Previous(from, to time.Time) (time.Time, time.Time) {
	return from.Add(-to.Sub(from)), from
}
