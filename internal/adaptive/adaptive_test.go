package adaptive

import (
	"math"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC) // a Monday

// series builds hourly means for the given number of days from a function of the hour index.
func series(days int, f func(i int, t time.Time) (ms float64, samples int)) ([]Hour, time.Time, time.Time) {
	var hs []Hour
	for i := 0; i < days*24; i++ {
		t := t0.Add(time.Duration(i) * time.Hour)
		ms, n := f(i, t)
		if n > 0 {
			hs = append(hs, Hour{Start: t, LatencyMS: ms, Samples: n})
		}
	}
	return hs, t0, t0.Add(time.Duration(days) * 24 * time.Hour)
}

// jitter is a small deterministic wobble.
func jitter(i int) float64 { return float64((i*7)%5) - 2 }

func TestARegularDailyPeakIsNotAnAnomalyButItsAbsenceOfWarningWouldBe(t *testing.T) {
	// 100 ms most of the day, 400 ms every evening 18:00 to 20:00. A fixed 300 ms limit trips every evening.
	hs, a, b := series(21, func(i int, tm time.Time) (float64, int) {
		if tm.Hour() >= 18 && tm.Hour() < 20 {
			return 400 + jitter(i), 20
		}
		return 100 + jitter(i), 20
	})
	r := Analyze(hs, a, b, Options{FixedMS: 300})
	if r.Summary.Anomalies != 0 {
		t.Fatalf("a regular peak is expected, not anomalous: %+v", r.Summary)
	}
	if r.Summary.FixedBreaches != 42 || r.Summary.OnlyFixed != 42 {
		t.Fatalf("the fixed limit trips every evening, and the comparison says that is normal here: %+v", r.Summary)
	}
	if r.Summary.Learning != 7*24 || r.Summary.Judged != 14*24 {
		t.Fatalf("the first week is learning: %+v", r.Summary)
	}
}

func TestASustainedRegressionIsFlaggedWithItsRangeAndReasonAndNotLearnedAsNormal(t *testing.T) {
	// Steady 50 ms; from day 12 it is 200 ms for ten hours, then back.
	hs, a, b := series(16, func(i int, tm time.Time) (float64, int) {
		if i >= 12*24+6 && i < 12*24+16 {
			return 200 + jitter(i), 20
		}
		return 50 + jitter(i), 20
	})
	// 200 ms is under a 500 ms fixed limit: only the baseline sees it.
	r := Analyze(hs, a, b, Options{FixedMS: 500})
	if r.Summary.Anomalies != 10 || r.Summary.OnlyAdaptive != 10 || r.Summary.FixedBreaches != 0 {
		t.Fatalf("%+v", r.Summary)
	}
	if len(r.Windows) != 1 {
		t.Fatalf("%+v", r.Windows)
	}
	w := r.Windows[0]
	if w.Hours != 10 || !w.Sustained || w.Ongoing || w.PeakMS < 198 || !strings.HasPrefix(w.Reason, "sustained:") {
		t.Fatalf("%+v", w)
	}
	var first Point
	for _, p := range r.Points {
		if p.Anomaly {
			first = p
			break
		}
	}
	if first.Low == nil || first.High == nil || *first.High > 80 || *first.Low < 20 || first.Basis == "" ||
		!strings.Contains(first.Reason, "is above the usual") || !strings.Contains(first.Reason, first.Basis) {
		t.Fatalf("each anomaly shows the expected range and why: %+v", first)
	}
	// Recovery: the hours after the regression are normal again, which would not hold had it been learned.
	after := r.Points[12*24+16]
	if after.Anomaly || after.State != "ok" {
		t.Fatalf("%+v", after)
	}
}

func TestARegressionStillGoingOnIsMarkedOngoing(t *testing.T) {
	hs, a, b := series(15, func(i int, tm time.Time) (float64, int) {
		if i >= 14*24+22 {
			return 300, 20
		}
		return 60 + jitter(i), 20
	})
	r := Analyze(hs, a, b, Options{})
	if len(r.Windows) != 1 || !r.Windows[0].Ongoing || r.Windows[0].Hours != 2 || r.Windows[0].Sustained {
		t.Fatalf("two hours is below the sustained threshold: %+v", r.Windows)
	}
}

func TestOneBadHourIsABlipNotASustainedRegression(t *testing.T) {
	hs, a, b := series(12, func(i int, tm time.Time) (float64, int) {
		if i == 10*24+3 {
			return 900, 20
		}
		return 80 + jitter(i), 20
	})
	r := Analyze(hs, a, b, Options{})
	if len(r.Windows) != 1 || r.Windows[0].Sustained || r.Windows[0].Hours != 1 {
		t.Fatalf("%+v", r.Windows)
	}
}

func TestMissingAndSparseHoursAreNeitherJudgedNorLearnedFromAndEndAWindow(t *testing.T) {
	hs, a, b := series(12, func(i int, tm time.Time) (float64, int) {
		switch {
		case i >= 10*24 && i < 10*24+2:
			return 500, 20 // two slow hours...
		case i == 10*24+2:
			return 0, 0 // ...a gap (no results at all)...
		case i == 10*24+3:
			return 500, 2 // ...a sparse hour that happens to be slow...
		case i >= 10*24+4 && i < 10*24+6:
			return 500, 20 // ...and two more slow hours
		}
		return 70 + jitter(i), 20
	})
	r := Analyze(hs, a, b, Options{})
	if r.Summary.Missing != 1 || r.Summary.Sparse != 1 {
		t.Fatalf("%+v", r.Summary)
	}
	if len(r.Windows) != 2 || r.Windows[0].Hours != 2 || r.Windows[1].Hours != 2 {
		t.Fatalf("silence is not evidence that the slowdown continued: %+v", r.Windows)
	}
	if p := r.Points[10*24+3]; p.Anomaly || p.Observed != nil || p.State != "sparse" {
		t.Fatalf("a sparse hour is not judged: %+v", p)
	}
}

func TestNothingIsJudgedBeforeTheLearningPeriodIsOver(t *testing.T) {
	hs, a, b := series(7, func(i int, tm time.Time) (float64, int) { return 100 + float64(i%3)*500, 20 })
	r := Analyze(hs, a, b, Options{})
	if r.Summary.Judged != 0 || r.Summary.Anomalies != 0 || r.Summary.Learning != 7*24 {
		t.Fatalf("%+v", r.Summary)
	}
	for _, p := range r.Points {
		if p.Low != nil || p.High != nil {
			t.Fatal("no range is claimed while learning")
		}
	}
	empty := Analyze(nil, a, b, Options{})
	if empty.Summary.Missing != 7*24 || len(empty.Windows) != 0 {
		t.Fatalf("%+v", empty.Summary)
	}
}

func TestAVerySteadyEndpointDoesNotFlagOrdinaryJitterAndOnlyHighIsFlagged(t *testing.T) {
	hs, a, b := series(14, func(i int, tm time.Time) (float64, int) {
		if i >= 12*24 && i < 12*24+5 {
			return 10, 20 // much faster: good news
		}
		if i == 13*24 {
			return 11.5, 20 // a 15 percent wobble on a 10 ms endpoint
		}
		return 10, 20
	})
	r := Analyze(hs, a, b, Options{})
	if r.Summary.Anomalies != 0 {
		t.Fatalf("%+v", r.Summary)
	}
	fast, _, _ := series(14, func(i int, tm time.Time) (float64, int) {
		if i >= 12*24 {
			return 1, 20
		}
		return 100 + jitter(i), 20
	})
	if r := Analyze(fast, a, b, Options{}); r.Summary.Anomalies != 0 {
		t.Fatalf("faster is not an anomaly: %+v", r.Summary)
	}
}

func TestSensitivityMovesTheRange(t *testing.T) {
	hs, a, b := series(14, func(i int, tm time.Time) (float64, int) {
		base := 100 + 15*math.Sin(float64(i)) // a noisy endpoint
		if i == 13*24+5 {
			return 165, 20
		}
		return base, 20
	})
	loose := Analyze(hs, a, b, Options{Sensitivity: 6}).Summary.Anomalies
	tight := Analyze(hs, a, b, Options{Sensitivity: 2}).Summary.Anomalies
	if tight <= loose {
		t.Fatalf("a lower sensitivity number flags more: tight %d loose %d", tight, loose)
	}
}

func TestTheBaselineResistsPastOutliers(t *testing.T) {
	lo, hi := band([]float64{100, 101, 99, 100, 102, 5000, 100, 98}, 3)
	if hi > 140 || lo < 60 {
		t.Fatalf("one wild value must not widen the range: %.0f to %.0f", lo, hi)
	}
	lo, hi = band([]float64{0, 0, 0}, 3)
	if hi-lo < MinWidthMS {
		t.Fatalf("the range has a floor: %.1f to %.1f", lo, hi)
	}
	if median(nil) != 0 || median([]float64{1, 3}) != 2 || median([]float64{3, 1, 2}) != 2 {
		t.Fatal("median")
	}
}

func TestAWeekendThatIsAlwaysSlowIsNormalOnceTheBaselineKnowsTheWeekday(t *testing.T) {
	// t0 is a Monday. Saturdays and Sundays run at 300 ms, other days at 80 ms.
	hs, a, b := series(35, func(i int, tm time.Time) (float64, int) {
		if tm.Weekday() == time.Saturday || tm.Weekday() == time.Sunday {
			return 300 + jitter(i), 20
		}
		return 80 + jitter(i), 20
	})
	r := Analyze(hs, a, b, Options{})
	late := 0
	for _, p := range r.Points[28*24:] {
		if p.Anomaly {
			late++
		}
		if p.State == "ok" && p.Basis != "hour of week" {
			t.Fatalf("by the fifth week the hour of the week is known: %+v", p)
		}
	}
	if late != 0 {
		t.Fatalf("a regular weekend slowdown is not an anomaly once learned: %d hours flagged", late)
	}
}

func TestAHourThatWasFlaggedIsNotLearnedFromAndSoItsSlotKeepsFlagging(t *testing.T) {
	// A regression that lasts days: if flagged hours were learned, the range would climb until it stopped flagging.
	hs, a, b := series(24, func(i int, tm time.Time) (float64, int) {
		if i >= 10*24 {
			return 400, 20
		}
		return 60 + jitter(i), 20
	})
	r := Analyze(hs, a, b, Options{})
	if r.Summary.Anomalies != 14*24 || len(r.Windows) != 1 || !r.Windows[0].Ongoing {
		t.Fatalf("%+v", r.Summary)
	}
}
