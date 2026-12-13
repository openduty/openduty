package reliability

import (
	"strings"
	"testing"
	"time"
)

func mustLoc(t *testing.T, n string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(n)
	if err != nil {
		t.Skip("no time zone database")
	}
	return l
}

func ts(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestLastBoundaryIsTheMostRecentLocalWeekdayAndHour(t *testing.T) {
	ber := mustLoc(t, "Europe/Berlin")
	// Monday 08:00 in Berlin (UTC+1 in winter) is 07:00 UTC.
	cases := []struct{ now, want string }{
		{"2026-12-14T07:00:00Z", "2026-12-14T07:00:00Z"}, // exactly on it: it counts
		{"2026-12-14T06:59:59Z", "2026-12-07T07:00:00Z"}, // a second before: the week before
		{"2026-12-13T12:00:00Z", "2026-12-07T07:00:00Z"}, // Sunday
		{"2026-12-16T23:59:00Z", "2026-12-14T07:00:00Z"},
	}
	for _, c := range cases {
		if got := LastBoundary(ts(c.now), ber, 1, 8); !got.Equal(ts(c.want)) {
			t.Errorf("%s: %s, want %s", c.now, got.Format(time.RFC3339), c.want)
		}
	}
	// The zone decides the weekday: Sunday 23:30 UTC is already Monday in Tokyo.
	tok := mustLoc(t, "Asia/Tokyo")
	if got := LastBoundary(ts("2026-12-13T23:30:00Z"), tok, 1, 8); !got.Equal(ts("2026-12-13T23:00:00Z")) {
		t.Fatalf("Tokyo: %s", got)
	}
}

func TestNextBoundaryIsStrictlyAfter(t *testing.T) {
	ber := mustLoc(t, "Europe/Berlin")
	if got := NextBoundary(ts("2026-12-14T07:00:00Z"), ber, 1, 8); !got.Equal(ts("2026-12-21T07:00:00Z")) {
		t.Fatalf("on the boundary the next one is a week away: %s", got)
	}
	if got := NextBoundary(ts("2026-12-14T06:00:00Z"), ber, 1, 8); !got.Equal(ts("2026-12-14T07:00:00Z")) {
		t.Fatal(got)
	}
}

func TestAWeekAcrossAClockChangeKeepsItsLocalEnds(t *testing.T) {
	ber := mustLoc(t, "Europe/Berlin")
	// Berlin moved to summer time on 29 March 2026: the week ending Monday 30 March 08:00 is 167 hours long.
	end := LastBoundary(ts("2026-03-30T12:00:00Z"), ber, 1, 8)
	from, to := WeekEnding(end, ber)
	if !to.Equal(ts("2026-03-30T06:00:00Z")) || !from.Equal(ts("2026-03-23T07:00:00Z")) {
		t.Fatalf("%s to %s", from, to)
	}
	if h := to.Sub(from).Hours(); h != 167 {
		t.Fatalf("%v hours", h)
	}
	// Autumn: 169 hours.
	end = LastBoundary(ts("2026-10-26T12:00:00Z"), ber, 1, 8)
	from, to = WeekEnding(end, ber)
	if h := to.Sub(from).Hours(); h != 169 {
		t.Fatalf("%v hours", h)
	}
	// The next boundary after a change is still 08:00 local.
	if n := NextBoundary(ts("2026-03-23T07:00:00Z"), ber, 1, 8); !n.Equal(ts("2026-03-30T06:00:00Z")) {
		t.Fatalf("%s", n)
	}
}

func TestWindowAndPrevious(t *testing.T) {
	a, b := ts("2026-12-01T00:00:00Z"), ts("2026-12-08T00:00:00Z")
	if Window(a, b) != nil || Window(b, a) == nil || Window(a, a) == nil || Window(a, a.Add(93*24*time.Hour)) == nil || Window(a, a.Add(92*24*time.Hour)) != nil {
		t.Fatal("window limits")
	}
	pf, pt := Previous(a, b)
	if !pt.Equal(a) || !pf.Equal(ts("2026-11-24T00:00:00Z")) {
		t.Fatal(pf, pt)
	}
}

func TestVolumeAloneIsNotCalledNoise(t *testing.T) {
	busy := Totals{Paged: 20, SelfCleared: 1, AfterHours: 2}
	if n := Note(busy, 0.6); !strings.Contains(n, "60% of all pages") || strings.Contains(n, "noise") {
		t.Fatalf("a busy service that is really failing is not noisy: %q", n)
	}
	quiet := Totals{Paged: 8, SelfCleared: 6}
	if n := Note(quiet, 0.1); !strings.Contains(n, "6 of 8") || !strings.Contains(n, "likely noise (not confirmed)") {
		t.Fatalf("%q", n)
	}
	if n := Note(Totals{Paged: 4, SelfCleared: 4}, 0.9); n != "" {
		t.Fatalf("four pages are not a trend: %q", n)
	}
	if n := Note(Totals{Paged: 10, AfterHours: 6}, 0.1); !strings.Contains(n, "6 of 10 pages fell outside working hours") {
		t.Fatalf("%q", n)
	}
	if Share(1, 0) != 0 || Share(1, 4) != 0.25 {
		t.Fatal("share")
	}
}

func TestTextIsBoundedAndSaysWhatItDoesNotCover(t *testing.T) {
	r := &Report{Period: Period{From: ts("2026-12-07T07:00:00Z"), To: ts("2026-12-14T07:00:00Z"), TimeZone: "Europe/Berlin"},
		Missing: []string{"Nothing was received in this period."}, Definitions: []string{"x"}}
	txt := r.Text("https://od/app/reports/")
	for _, want := range []string{"Mon 7 Dec 08:00 to Mon 14 Dec 08:00 (Europe/Berlin)", "Nothing was received.", "WHAT THIS DOES NOT COVER", "- Nothing was received in this period.", "https://od/app/reports/"} {
		if !strings.Contains(txt, want) {
			t.Errorf("missing %q in:\n%s", want, txt)
		}
	}
	for i := 0; i < 400; i++ {
		r.Services = append(r.Services, ServiceLine{Name: strings.Repeat("é", 40)})
		r.Repeats = append(r.Repeats, Repeat{Service: "s", Title: strings.Repeat("ü", 200), URLs: []string{"https://od/" + strings.Repeat("x", 90), "https://od/b"}})
	}
	long := r.Text("")
	if len(long) > maxBody+200 || !strings.Contains(long, "[cut:") {
		t.Fatalf("%d bytes", len(long))
	}
	if !strings.HasPrefix(r.Subject("Acme"), "Reliability report: 7 Dec to 14 Dec 2026 (Acme)") {
		t.Fatal(r.Subject("Acme"))
	}
	if s := r.Subject("a\r\nBcc: x@y.z"); strings.ContainsAny(s, "\r\n") {
		t.Fatal("a header cannot be injected through the organization name")
	}
}

func TestNoteThresholdsAreExactlyAsDocumented(t *testing.T) {
	for _, c := range []struct {
		name  string
		t     Totals
		share float64
		want  string
	}{
		{"exactly the minimum sample counts", Totals{Paged: 5, SelfCleared: 5}, 0, "5 of 5"},
		{"just under half is not flagged", Totals{Paged: 10, SelfCleared: 4}, 0, ""},
		{"half is flagged", Totals{Paged: 10, SelfCleared: 5}, 0, "5 of 10"},
		{"29 percent of pages is not a large share", Totals{Paged: 10}, 0.29, ""},
		{"30 percent is", Totals{Paged: 10}, 0.3, "30% of all pages"},
		{"under half after hours is not flagged", Totals{Paged: 10, AfterHours: 4}, 0, ""},
		{"half after hours is", Totals{Paged: 10, AfterHours: 5}, 0, "5 of 10 pages fell outside"},
	} {
		if got := Note(c.t, c.share); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}
