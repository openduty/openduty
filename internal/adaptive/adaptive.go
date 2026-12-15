// Package adaptive learns what a check's latency normally looks like and says which hours fall outside it. It is
// preview arithmetic: nothing here pages anyone. The same history gives the same answer, and every flagged hour
// carries the range it was compared with and the reason.
package adaptive

import (
	"fmt"
	"math"
	"sort"
	"time"
)

const (
	// MinSamplesPerHour is the fewest results an hour needs to be judged. A thinner hour is "sparse" and is neither
	// learned from nor flagged.
	MinSamplesPerHour = 3
	// LearnDays is how much history must exist before anything is judged.
	LearnDays = 7
	// MinSlotSamples is how many earlier hours at the same hour of the week are needed to use that slot; below it
	// the hour of the day is used, which needs MinDaySamples.
	MinSlotSamples = 3
	MinDaySamples  = 5
	// SustainedHours is how many hours in a row make a regression rather than a blip.
	SustainedHours = 3
	// MinWidth is the narrowest range around the expected value, as a share of it, and a floor in milliseconds, so
	// that a very steady endpoint does not flag ordinary jitter.
	MinWidthShare = 0.2
	MinWidthMS    = 5.0
)

// Hour is one hour of observed latency: the mean over its results, and how many there were.
type Hour struct {
	Start     time.Time `json:"start"`
	LatencyMS float64   `json:"latency_ms"`
	Samples   int       `json:"samples"`
}

// Point is one hour with the verdict on it.
type Point struct {
	Start time.Time `json:"start"`
	// Observed is null for an hour with no results or too few.
	Observed *float64 `json:"observed_ms"`
	Samples  int      `json:"samples"`
	// Low and High are the expected range; null while still learning.
	Low  *float64 `json:"expected_low_ms"`
	High *float64 `json:"expected_high_ms"`
	// Basis says what the range came from: "hour of week", "hour of day" or "".
	Basis       string `json:"basis,omitempty"`
	Anomaly     bool   `json:"anomaly"`
	Reason      string `json:"reason,omitempty"`
	FixedBreach bool   `json:"fixed_breach"`
	State       string `json:"state"` // ok, anomaly, learning, sparse or missing
}

// Window is a run of consecutive anomalous hours.
type Window struct {
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"` // the end of the last hour
	Hours     int       `json:"hours"`
	PeakMS    float64   `json:"peak_ms"`
	Sustained bool      `json:"sustained"`
	Reason    string    `json:"reason"`
	Ongoing   bool      `json:"ongoing"` // still anomalous in the newest hour
}

// Summary compares the adaptive verdicts with a fixed limit over the same hours.
type Summary struct {
	Hours         int `json:"hours"`
	Judged        int `json:"judged"`
	Learning      int `json:"learning"`
	Sparse        int `json:"sparse"`
	Missing       int `json:"missing"`
	Anomalies     int `json:"anomalous_hours"`
	FixedBreaches int `json:"fixed_breach_hours"`
	Both          int `json:"both"`
	OnlyAdaptive  int `json:"only_adaptive"` // flagged by the baseline, under the fixed limit
	OnlyFixed     int `json:"only_fixed"`    // over the fixed limit, but normal for this endpoint
}

// Options tune the preview.
type Options struct {
	// Sensitivity is how many robust standard deviations above the expected value an hour may be. 2 to 6; default 3.
	Sensitivity float64
	// FixedMS is the static limit to compare with, or zero for none.
	FixedMS float64
}

// Result is everything the preview shows.
type Result struct {
	Points  []Point  `json:"points"`
	Windows []Window `json:"windows"`
	Summary Summary  `json:"summary"`
}

func median(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	n := len(s)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// band returns the expected range from earlier values: the median, and a robust spread (the median absolute
// deviation scaled to a standard deviation), widened to at least MinWidth. A few wild hours in the past do not
// move a median the way they move a mean, so one bad day does not teach the baseline that bad is normal.
func band(v []float64, k float64) (low, high float64) {
	m := median(v)
	dev := make([]float64, len(v))
	for i, x := range v {
		dev[i] = math.Abs(x - m)
	}
	sd := 1.4826 * median(dev)
	w := k * sd
	if min := math.Max(MinWidthShare*m, MinWidthMS); w < min {
		w = min
	}
	return math.Max(0, m-w), m + w
}

// Analyze judges each hour in order against what the hours before it looked like. hours must be in time order;
// hours with no data may be left out (they become "missing"), and start and end are the whole span shown, whole
// hours, end exclusive. Only high latency is flagged: a faster endpoint is not an incident.
func Analyze(hours []Hour, start, end time.Time, o Options) Result {
	k := o.Sensitivity
	if k <= 0 {
		k = 3
	}
	byStart := map[int64]Hour{}
	for _, h := range hours {
		byStart[h.Start.Unix()] = h
	}
	var res Result
	slotWeek := map[int][]float64{} // hour of week -> earlier observations
	slotDay := map[int][]float64{}  // hour of day
	var learnedFrom time.Time
	for t := start; t.Before(end); t = t.Add(time.Hour) {
		p := Point{Start: t, State: "missing"}
		h, ok := byStart[t.Unix()]
		if ok && h.Samples >= MinSamplesPerHour {
			v := h.LatencyMS
			p.Observed, p.Samples, p.State = &v, h.Samples, "ok"
		} else if ok {
			p.Samples, p.State = h.Samples, "sparse"
		}
		wk := int(t.Weekday())*24 + t.Hour()
		dk := t.Hour()
		if p.Observed != nil {
			if learnedFrom.IsZero() {
				learnedFrom = t
			}
			var base []float64
			switch {
			case len(slotWeek[wk]) >= MinSlotSamples:
				base, p.Basis = slotWeek[wk], "hour of week"
			case len(slotDay[dk]) >= MinDaySamples:
				base, p.Basis = slotDay[dk], "hour of day"
			}
			if base != nil && t.Sub(learnedFrom) >= LearnDays*24*time.Hour {
				lo, hi := band(base, k)
				p.Low, p.High = &lo, &hi
				if *p.Observed > hi {
					p.Anomaly, p.State = true, "anomaly"
					p.Reason = fmt.Sprintf("%.0f ms is above the usual %.0f to %.0f ms for this %s", *p.Observed, lo, hi, p.Basis)
				}
			} else {
				p.State, p.Basis = "learning", ""
			}
			// Learn from it. A flagged hour is kept out of the hour-of-day profile, so a sustained regression does not
			// become the new normal while it is happening. It is still kept for its own hour of the week: a slowdown
			// that really recurs at that time (a weekend that is always slower) must be able to become expected,
			// and it takes three such weeks to do it, far longer than a regression is allowed to hide.
			slotWeek[wk] = append(slotWeek[wk], *p.Observed)
			if !p.Anomaly {
				slotDay[dk] = append(slotDay[dk], *p.Observed)
			}
			if o.FixedMS > 0 && *p.Observed > o.FixedMS {
				p.FixedBreach = true
			}
		}
		res.Points = append(res.Points, p)
	}
	res.Windows = windows(res.Points)
	for _, p := range res.Points {
		res.Summary.Hours++
		switch p.State {
		case "learning":
			res.Summary.Learning++
		case "sparse":
			res.Summary.Sparse++
		case "missing":
			res.Summary.Missing++
		default:
			res.Summary.Judged++
		}
		switch {
		case p.Anomaly && p.FixedBreach:
			res.Summary.Both++
		case p.Anomaly:
			res.Summary.OnlyAdaptive++
		case p.FixedBreach:
			res.Summary.OnlyFixed++
		}
		if p.Anomaly {
			res.Summary.Anomalies++
		}
		if p.FixedBreach {
			res.Summary.FixedBreaches++
		}
	}
	return res
}

// windows merges consecutive anomalous hours. A missing or sparse hour ends a window: silence is not evidence
// that a slowdown went on.
func windows(ps []Point) []Window {
	out := []Window{} // never nil: a check with no slowdowns must send [], not null
	var cur *Window
	flush := func() {
		if cur != nil {
			cur.Sustained = cur.Hours >= SustainedHours
			cur.Reason = fmt.Sprintf("%d hour(s) above the expected range, peaking at %.0f ms", cur.Hours, cur.PeakMS)
			if cur.Sustained {
				cur.Reason = "sustained: " + cur.Reason
			}
			out = append(out, *cur)
			cur = nil
		}
	}
	for i, p := range ps {
		if !p.Anomaly {
			flush()
			continue
		}
		if cur == nil {
			cur = &Window{Start: p.Start}
		}
		cur.Hours++
		cur.End = p.Start.Add(time.Hour)
		cur.PeakMS = math.Max(cur.PeakMS, *p.Observed)
		cur.Ongoing = i == len(ps)-1
	}
	flush()
	return out
}
