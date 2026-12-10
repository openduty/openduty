package analytics

import (
	"testing"
	"time"
)

var d0 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func h(n float64) time.Time { return d0.Add(time.Duration(n * float64(time.Hour))) }

func TestPeriod(t *testing.T) {
	now := d0.AddDate(0, 0, 40)
	from, to, err := Period(time.Time{}, time.Time{}, now)
	if err != nil || !to.Equal(now) || !from.Equal(now.Add(-DefaultPeriod)) {
		t.Fatal(from, to, err)
	}
	if _, _, err := Period(d0, d0, now); err == nil {
		t.Error("an empty period must be refused")
	}
	if _, _, err := Period(d0.Add(time.Hour), d0, now); err == nil {
		t.Error("a reversed period must be refused")
	}
	if _, _, err := Period(d0, d0.Add(MaxPeriod+time.Second), now); err == nil {
		t.Error("longer than 366 days must be refused")
	}
	if _, _, err := Period(d0, d0.Add(MaxPeriod), now); err != nil {
		t.Errorf("exactly 366 days is allowed: %v", err)
	}
	// Explicit from with the default to.
	if f, tt, err := Period(now.Add(-48*time.Hour), time.Time{}, now); err != nil || !tt.Equal(now) || !f.Equal(now.Add(-48*time.Hour)) {
		t.Fatal(f, tt, err)
	}
	// Times come back in UTC whatever zone they were given in.
	loc := time.FixedZone("x", 5*3600)
	if f, _, _ := Period(d0.In(loc), d0.Add(time.Hour).In(loc), now); f.Location() != time.UTC {
		t.Error("not UTC")
	}
}

func TestMergedHours(t *testing.T) {
	from, to := h(0), h(100)
	cases := []struct {
		name  string
		spans []Span
		want  float64
	}{
		{"none", nil, 0},
		{"one", []Span{{h(10), h(18)}}, 8},
		{"disjoint", []Span{{h(10), h(12)}, {h(20), h(23)}}, 5},
		{"overlapping counts once", []Span{{h(10), h(20)}, {h(15), h(25)}}, 15},
		{"contained counts once", []Span{{h(10), h(30)}, {h(12), h(14)}}, 20},
		{"duplicate counts once", []Span{{h(10), h(20)}, {h(10), h(20)}}, 10},
		{"touching", []Span{{h(10), h(20)}, {h(20), h(30)}}, 20},
		{"unsorted input", []Span{{h(50), h(52)}, {h(10), h(12)}, {h(11), h(13)}}, 5},
		{"clipped at the start", []Span{{h(-10), h(5)}}, 5},
		{"clipped at the end", []Span{{h(95), h(110)}}, 5},
		{"outside the period", []Span{{h(-20), h(-10)}, {h(110), h(120)}}, 0},
		{"zero length", []Span{{h(10), h(10)}}, 0},
		{"reversed span ignored", []Span{{h(20), h(10)}}, 0},
		{"spans the whole period", []Span{{h(-50), h(500)}}, 100},
		{"fractions", []Span{{h(1), h(1.5)}, {h(1.25), h(2)}}, 1},
	}
	for _, c := range cases {
		if got := MergedHours(c.spans, from, to); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
	// The input slice is not reordered or modified for the caller.
	in := []Span{{h(50), h(52)}, {h(10), h(12)}}
	MergedHours(in, from, to)
	if !in[0].Start.Equal(h(50)) {
		t.Error("input was reordered")
	}
}

func TestFillDays(t *testing.T) {
	from, to := d0.Add(5*time.Hour), d0.Add(3*24*time.Hour+2*time.Hour) // Dec 1 05:00 .. Dec 4 02:00
	got := FillDays(from, to, []Day{{Day: d0.Add(24 * time.Hour), Incidents: 2, Alerts: 9}, {Day: d0.Add(24*time.Hour + 7*time.Hour), Incidents: 1}})
	if len(got) != 4 {
		t.Fatalf("Dec 1..Dec 4 is 4 days, got %d: %+v", len(got), got)
	}
	if !got[0].Day.Equal(d0) || got[0].Incidents != 0 {
		t.Errorf("first day: %+v", got[0])
	}
	if got[1].Incidents != 3 || got[1].Alerts != 9 {
		t.Errorf("rows for the same day must add up: %+v", got[1])
	}
	if got[3].Incidents != 0 || !got[3].Day.Equal(d0.AddDate(0, 0, 3)) {
		t.Errorf("last day: %+v", got[3])
	}
	// A period ending exactly at midnight does not include that next day.
	if n := len(FillDays(d0, d0.Add(48*time.Hour), nil)); n != 2 {
		t.Errorf("two whole days: %d", n)
	}
	// A short period inside one day is one day.
	if n := len(FillDays(d0.Add(time.Hour), d0.Add(2*time.Hour), nil)); n != 1 {
		t.Errorf("same day: %d", n)
	}
	// Input in another time zone is bucketed by its UTC date.
	loc := time.FixedZone("x", -10*3600)
	late := time.Date(2026, 12, 1, 20, 0, 0, 0, loc) // = Dec 2 06:00 UTC
	got = FillDays(d0, d0.Add(72*time.Hour), []Day{{Day: late, Incidents: 4}})
	if got[1].Incidents != 4 || got[0].Incidents != 0 {
		t.Errorf("%+v", got)
	}
}

func TestNightHour(t *testing.T) {
	for hr := 0; hr < 24; hr++ {
		want := hr < 8 || hr >= 22
		if NightHour(hr) != want {
			t.Errorf("hour %d", hr)
		}
	}
}
