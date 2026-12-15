package schedule

import (
	"fmt"
	"sort"
	"time"
)

// Window repeats on the listed ISO weekdays (Monday = 1). The weekday
// identifies the start even when coverage continues past midnight.
type Window struct {
	Days  []int  `json:"days"`
	Start string `json:"start"`
	End   string `json:"end"`
}

type span struct{ start, end time.Time }

func clock(s string) (time.Duration, error) {
	t, err := time.Parse("15:04", s)
	if err != nil || len(s) != 5 {
		return 0, fmt.Errorf("expected HH:MM, got %q", s)
	}
	return time.Duration(t.Hour()*60+t.Minute()) * time.Minute, nil
}

// Split the horizon at UTC offset changes. Within each piece, local wall
// times are linear. This covers both occurrences of a repeated hour and
// drops nonexistent minutes without guessing how time.Date resolves them.
func coverage(windows []Window, loc *time.Location, from, to time.Time) ([]span, error) {
	if len(windows) > 64 {
		return nil, fmt.Errorf("at most 64 windows per layer")
	}
	var out []span
	for _, w := range windows {
		if len(w.Days) == 0 || len(w.Days) > 7 {
			return nil, fmt.Errorf("select one to seven weekdays")
		}
		var days [8]bool
		for _, d := range w.Days {
			if d < 1 || d > 7 || days[d] {
				return nil, fmt.Errorf("weekdays must be distinct values from 1 to 7")
			}
			days[d] = true
		}
		start, err := clock(w.Start)
		if err != nil {
			return nil, err
		}
		end, err := clock(w.End)
		if err != nil {
			return nil, err
		}
		if end <= start {
			end += 24 * time.Hour
		}
		for a := from.UTC(); a.Before(to); {
			local := a.In(loc)
			_, offset := local.Zone()
			_, until := local.ZoneBounds()
			b := to.UTC()
			if until.After(a) && until.Before(b) {
				b = until.UTC()
			}
			midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
			shift := time.Duration(offset) * time.Second
			for day := midnight.Add(-24 * time.Hour); day.Before(b.Add(shift)); day = day.Add(24 * time.Hour) {
				if !days[(int(day.Weekday())+6)%7+1] {
					continue
				}
				s, e := day.Add(start-shift), day.Add(end-shift)
				if s.Before(a) {
					s = a
				}
				if e.After(b) {
					e = b
				}
				if s.Before(e) {
					out = append(out, span{s, e})
				}
			}
			a = b
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].start.Before(out[j].start) })
	merged := out[:0]
	for _, r := range out {
		if n := len(merged); n > 0 && !merged[n-1].end.Before(r.start) {
			if r.end.After(merged[n-1].end) {
				merged[n-1].end = r.end
			}
		} else {
			merged = append(merged, r)
		}
	}
	return merged, nil
}

// Clip after determining the rotation so a closed window never resets it.
func restrict(shifts []interval, windows []Window, loc *time.Location, from, to time.Time) ([]interval, error) {
	if len(windows) == 0 {
		return shifts, nil
	}
	ranges, err := coverage(windows, loc, from, to)
	if err != nil {
		return nil, err
	}
	var out []interval
	for _, s := range shifts {
		for len(ranges) > 0 && !ranges[0].end.After(s.start) {
			ranges = ranges[1:]
		}
		for _, r := range ranges {
			if !r.start.Before(s.end) {
				break
			}
			part := s
			if r.start.After(part.start) {
				part.start = r.start
			}
			if r.end.Before(part.end) {
				part.end = r.end
			}
			if part.start.Before(part.end) {
				out = append(out, part)
			}
		}
	}
	return out, nil
}
