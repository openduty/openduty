// Package schedule materializes on-call shifts. Shifts are generated ahead of
// time (90 days by default) from rotation layers and overrides, so "who is on
// call at T" at page time is a single indexed range lookup with no precedence
// logic, cron parsing, timezone arithmetic or DST handling on the hot path.
package schedule

import (
	"fmt"
	"sort"
	"time"
)

// Layer is one rotation. Where layers overlap, the higher Index wins.
type Layer struct {
	Index       int
	Windows     []Window
	Timezone    string
	Kind        string        // daily | weekly | custom
	ShiftLength time.Duration // custom only
	Anchor      time.Time     // start of the first shift
	Users       []string      // rotation order
}

// Override replaces whoever the layers say is on call.
type Override struct {
	UserID     string
	Start, End time.Time
}

// Segment is one materialized shift.
type Segment struct {
	UserID     string
	Start, End time.Time
	Source     string // layer | override
}

type interval struct {
	user       string
	start, end time.Time
	prio       int // layer index, or -1 for override sorting handled separately
}

// layerShifts returns the layer's shifts overlapping [from, to).
func layerShifts(l Layer, loc *time.Location, from, to time.Time) ([]interval, error) {
	if l.Timezone != "" {
		zone, err := time.LoadLocation(l.Timezone)
		if err != nil || l.Timezone == "Local" {
			return nil, fmt.Errorf("invalid layer timezone %q", l.Timezone)
		}
		loc = zone
	}
	if len(l.Users) == 0 {
		return nil, nil
	}
	var startOf func(k int) time.Time
	var approx time.Duration
	switch l.Kind {
	case "daily", "weekly":
		days := 1
		if l.Kind == "weekly" {
			days = 7
		}
		a := l.Anchor.In(loc)
		// Calendar arithmetic in the schedule's zone: the handoff stays at the
		// same local wall-clock time across DST changes.
		startOf = func(k int) time.Time {
			return time.Date(a.Year(), a.Month(), a.Day()+k*days, a.Hour(), a.Minute(), a.Second(), 0, loc)
		}
		approx = time.Duration(days) * 24 * time.Hour
	case "custom":
		if l.ShiftLength <= 0 {
			return nil, fmt.Errorf("layer %d: custom rotation needs a positive shift length", l.Index)
		}
		startOf = func(k int) time.Time { return l.Anchor.Add(time.Duration(k) * l.ShiftLength) }
		approx = l.ShiftLength
	default:
		return nil, fmt.Errorf("layer %d: unknown rotation kind %q", l.Index, l.Kind)
	}
	k := 0
	if from.After(l.Anchor) {
		k = int(from.Sub(l.Anchor)/approx) - 2
		if k < 0 {
			k = 0
		}
	}
	var out []interval
	for ; ; k++ {
		s := startOf(k)
		if !s.Before(to) {
			break
		}
		e := startOf(k + 1)
		if e.After(from) {
			out = append(out, interval{user: l.Users[k%len(l.Users)], start: s.UTC(), end: e.UTC(), prio: l.Index})
		}
	}
	return restrict(out, l.Windows, loc, from, to)
}

// Generate computes the shifts covering [from, to). Overrides take precedence
// over layers (splitting layer shifts around them); among overlapping
// overrides the most recently starting one wins. Periods covered by nothing
// are gaps (no segment). Adjacent segments for the same user and source merge.
func Generate(loc *time.Location, layers []Layer, overrides []Override, from, to time.Time) ([]Segment, error) {
	if !to.After(from) {
		return nil, nil
	}
	var all []interval
	for _, l := range layers {
		iv, err := layerShifts(l, loc, from, to)
		if err != nil {
			return nil, err
		}
		all = append(all, iv...)
	}
	cuts := map[time.Time]struct{}{from.UTC(): {}, to.UTC(): {}}
	for _, iv := range all {
		cuts[iv.start], cuts[iv.end] = struct{}{}, struct{}{}
	}
	for _, o := range overrides {
		cuts[o.Start.UTC()], cuts[o.End.UTC()] = struct{}{}, struct{}{}
	}
	points := make([]time.Time, 0, len(cuts))
	for t := range cuts {
		if !t.Before(from) && !t.After(to) {
			points = append(points, t)
		}
	}
	sort.Slice(points, func(i, j int) bool { return points[i].Before(points[j]) })

	var out []Segment
	push := func(user string, s, e time.Time, src string) {
		if n := len(out); n > 0 && out[n-1].UserID == user && out[n-1].Source == src && out[n-1].End.Equal(s) {
			out[n-1].End = e
			return
		}
		out = append(out, Segment{UserID: user, Start: s, End: e, Source: src})
	}
	for i := 0; i+1 < len(points); i++ {
		a, b := points[i], points[i+1]
		// Override covering [a,b)? latest start wins.
		var ov *Override
		for j := range overrides {
			o := &overrides[j]
			if !o.Start.After(a) && !o.End.Before(b) && (ov == nil || o.Start.After(ov.Start)) {
				ov = o
			}
		}
		if ov != nil {
			push(ov.UserID, a, b, "override")
			continue
		}
		best := -1
		var bu string
		for _, iv := range all {
			if !iv.start.After(a) && !iv.end.Before(b) && iv.prio > best {
				best, bu = iv.prio, iv.user
			}
		}
		if best >= 0 {
			push(bu, a, b, "layer")
		}
	}
	return out, nil
}
