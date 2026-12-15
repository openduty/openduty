package schedule

import (
	"fmt"
	"time"
)

// Window applies on the local weekday on which it starts. Sunday is 0.
// An earlier end crosses midnight and equal times cover one calendar day.
type Window struct {
	Days  []time.Weekday `json:"days"`
	Start string         `json:"start"`
	End   string         `json:"end"`
}

// Split at real zone transitions before comparing wall times. Both occurrences
// of a repeated hour match, and nonexistent local minutes are never scheduled.
func restrict(shifts []interval, windows []Window, loc *time.Location, from, to time.Time) ([]interval, error) {
	if len(windows) == 0 {
		return shifts, nil
	}
	if len(windows) > 14 {
		return nil, fmt.Errorf("at most 14 time windows per layer")
	}
	var out []interval
	for _, w := range windows {
		start, err := time.Parse("15:04", w.Start)
		end, err2 := time.Parse("15:04", w.End)
		if err != nil || err2 != nil || len(w.Days) == 0 || len(w.Days) > 7 {
			return nil, fmt.Errorf("choose weekdays and times in HH:MM format")
		}
		var days [7]bool
		for _, day := range w.Days {
			if day < 0 || day > 6 {
				return nil, fmt.Errorf("weekday must be 0 to 6")
			}
			days[day] = true
		}
		duration := end.Sub(start)
		if duration <= 0 {
			duration += 24 * time.Hour
		}
		for first := from.In(loc); first.Before(to); {
			_, last := first.ZoneBounds()
			if last.IsZero() || last.After(to) {
				last = to
			}
			_, offset := first.Zone()
			fixed := time.FixedZone("", offset)
			y, m, d := first.Date()
			for a := time.Date(y, m, d-1, start.Hour(), start.Minute(), 0, 0, fixed); a.Before(last); a = a.Add(24 * time.Hour) {
				if !days[a.Weekday()] {
					continue
				}
				b := a.Add(duration)
				for _, iv := range shifts {
					lo, hi := iv.start, iv.end
					if lo.Before(first) {
						lo = first
					}
					if lo.Before(a) {
						lo = a
					}
					if hi.After(last) {
						hi = last
					}
					if hi.After(b) {
						hi = b
					}
					if lo.Before(hi) {
						iv.start, iv.end = lo.UTC(), hi.UTC()
						out = append(out, iv)
					}
				}
			}
			first = last.In(loc)
		}
	}
	return out, nil
}
