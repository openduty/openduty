package importer

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/schedule"
)

var week = []int{1, 2, 3, 4, 5, 6, 7}

func weekday(s string) int {
	for i, day := range []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"} {
		if strings.EqualFold(day, s) || strings.EqualFold(day[:2], s) || strings.EqualFold(day[:3], s) {
			return i + 1
		}
	}
	return 0
}

type ogRange struct {
	StartDay, EndDay                     string
	StartHour, StartMin, EndHour, EndMin *int
}

func opsWindows(raw json.RawMessage) ([]schedule.Window, error) {
	var r struct {
		Type         string
		Restriction  *ogRange
		Restrictions []ogRange
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	if r.Restriction != nil {
		r.Restrictions = append(r.Restrictions, *r.Restriction)
	}
	if len(r.Restrictions) == 0 {
		return nil, fmt.Errorf("missing intervals")
	}
	var windows []schedule.Window
	for _, v := range r.Restrictions {
		if v.StartHour == nil || v.EndHour == nil || v.StartMin == nil || v.EndMin == nil {
			return nil, fmt.Errorf("missing hour or minute")
		}
		start := fmt.Sprintf("%02d:%02d", *v.StartHour, *v.StartMin)
		end := fmt.Sprintf("%02d:%02d", *v.EndHour, *v.EndMin)
		for _, s := range []string{start, end} {
			if _, err := time.Parse("15:04", s); err != nil {
				return nil, err
			}
		}
		if r.Type == "time-of-day" {
			windows = append(windows, schedule.Window{Days: week, Start: start, End: end})
			continue
		}
		a, b := weekday(v.StartDay), weekday(v.EndDay)
		if r.Type != "weekday-and-time-of-day" || a == 0 || b == 0 {
			return nil, fmt.Errorf("unknown type or weekday")
		}
		if a == b || (a%7+1 == b && end <= start) {
			windows = append(windows, schedule.Window{Days: []int{a}, Start: start, End: end})
			continue
		}
		// Split multi-day spans at each midnight, including a Sunday wrap.
		for d := a; d != b; d = d%7 + 1 {
			windows = append(windows, schedule.Window{Days: []int{d}, Start: start, End: "00:00"})
			start = "00:00"
		}
		if end != "00:00" {
			windows = append(windows, schedule.Window{Days: []int{b}, Start: "00:00", End: end})
		}
	}
	return windows, nil
}

func grafanaWindows(sh gShift, layer *Layer, period time.Duration) (*Layer, string) {
	layer.Timezone = sh.TimeZone
	loc, err := time.LoadLocation(sh.TimeZone)
	if err != nil {
		return nil, "unknown shift timezone"
	}
	dur := time.Duration(sh.Duration) * time.Second
	if len(sh.ByDay) == 0 && (dur == 0 || dur == period) {
		return layer, ""
	}
	if layer.Kind != "daily" && layer.Kind != "weekly" {
		return nil, "restricted custom interval cannot be represented"
	}
	if dur == 0 {
		dur = period
	}
	if dur <= 0 || dur > 24*time.Hour || dur%time.Minute != 0 || sh.Start.Second() != 0 {
		return nil, "restricted shifts must last at most one day with minute precision"
	}
	anchor := sh.Start.In(loc)
	days := week
	if len(sh.ByDay) > 0 {
		days = nil
		for _, v := range sh.ByDay {
			d := weekday(v)
			if d == 0 {
				return nil, "unknown weekday " + v
			}
			days = append(days, d)
		}
	} else if layer.Kind == "weekly" {
		days = []int{int(anchor.Weekday()+6)%7 + 1}
	}
	start := anchor.Format("15:04")
	wall, _ := time.Parse("15:04", start)
	layer.Windows = []schedule.Window{{Days: days, Start: start, End: wall.Add(dur).Format("15:04")}}
	if len(sh.ByDay) > 0 && len(layer.Users) > 1 {
		return layer, "rotation advances on calendar handoffs even on excluded days. Check the on-call diff"
	}
	return layer, ""
}
