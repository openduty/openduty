package maintenance

import (
	"testing"
	"time"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestOneOffWindowIsHalfOpen(t *testing.T) {
	w := Window{Start: at("2026-12-10T02:00:00Z"), End: at("2026-12-10T04:00:00Z")}
	for _, c := range []struct {
		t    string
		want bool
	}{{"2026-12-10T01:59:59Z", false}, {"2026-12-10T02:00:00Z", true}, {"2026-12-10T03:59:59Z", true}, {"2026-12-10T04:00:00Z", false}} {
		if _, ok := w.ActiveAt(at(c.t)); ok != c.want {
			t.Fatalf("%s: got %v", c.t, ok)
		}
	}
	if end, _ := w.ActiveAt(at("2026-12-10T03:00:00Z")); !end.Equal(w.End) {
		t.Fatal(end)
	}
}

func TestDailyRepeatKeepsLocalWallClockAcrossDST(t *testing.T) {
	// 02:00-03:00 Berlin every day, first on 2026-03-27 (CET, UTC+1). The clocks go forward on 2026-03-29.
	w := Window{Start: at("2026-03-27T01:00:00Z"), End: at("2026-03-27T02:00:00Z"), Recurrence: "daily", Zone: "Europe/Berlin"}
	// Before the change: 02:30 CET = 01:30Z. After: the window is at 03:00-04:00 CEST? No: 02:00 does not
	// exist on the 29th, so Go resolves it to 03:00 CEST; what matters is that 02:30 local on the 30th
	// (CEST, UTC+2) is 00:30Z and is inside the window.
	if _, ok := w.ActiveAt(at("2026-03-27T01:30:00Z")); !ok {
		t.Fatal("first occurrence")
	}
	if _, ok := w.ActiveAt(at("2026-03-30T00:30:00Z")); !ok {
		t.Fatal("after DST the window must still be at 02:00 local, which is 00:00Z")
	}
	if _, ok := w.ActiveAt(at("2026-03-30T01:30:00Z")); ok {
		t.Fatal("a fixed UTC offset would be wrong here: 01:30Z is 03:30 local")
	}
	if _, ok := w.ActiveAt(at("2026-03-27T12:00:00Z")); ok {
		t.Fatal("midday is not in the window")
	}
}

func TestWeeklyUntilAndNextStart(t *testing.T) {
	until := at("2026-12-31T00:00:00Z")
	w := Window{Start: at("2026-12-05T22:00:00Z"), End: at("2026-12-06T02:00:00Z"), Recurrence: "weekly", Until: &until}
	if _, ok := w.ActiveAt(at("2026-12-12T23:00:00Z")); !ok {
		t.Fatal("second Saturday night")
	}
	if _, ok := w.ActiveAt(at("2026-12-10T23:00:00Z")); ok {
		t.Fatal("a Thursday")
	}
	if n, _ := w.NextStart(at("2026-12-10T00:00:00Z")); !n.Equal(at("2026-12-12T22:00:00Z")) {
		t.Fatal(n)
	}
	if _, ok := w.NextStart(at("2026-12-30T00:00:00Z")); ok {
		t.Fatal("no occurrence may start after repeat-until")
	}
	if _, ok := w.ActiveAt(at("2027-01-02T23:00:00Z")); ok {
		t.Fatal("active after repeat-until")
	}
	if up := w.Upcoming(at("2026-12-10T00:00:00Z"), 10); len(up) != 3 {
		t.Fatalf("want the 3 Saturdays before the end of the year, got %d: %v", len(up), up)
	}
}

func TestBeforeFirstOccurrenceNothingIsActive(t *testing.T) {
	w := Window{Start: at("2026-12-10T02:00:00Z"), End: at("2026-12-10T03:00:00Z"), Recurrence: "daily"}
	if _, ok := w.ActiveAt(at("2026-12-09T02:30:00Z")); ok {
		t.Fatal("a repeat must not reach back before its first occurrence")
	}
}

func TestValidate(t *testing.T) {
	good := Window{Start: at("2026-12-10T02:00:00Z"), End: at("2026-12-10T03:00:00Z"), Recurrence: "daily", Zone: "UTC"}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := []Window{
		{Start: good.Start, End: good.Start},
		{Start: good.Start, End: good.End, Recurrence: "monthly"},
		{Start: good.Start, End: good.Start.Add(25 * time.Hour), Recurrence: "daily"},
		{Start: good.Start, End: good.Start.Add(8 * 24 * time.Hour), Recurrence: "weekly"},
		{Start: good.Start, End: good.Start.Add(31 * 24 * time.Hour)},
		{Start: good.Start, End: good.End, Zone: "Mars/Olympus"},
		{Start: good.Start, End: good.End, Recurrence: "daily", Until: &good.Start},
	}
	for i, w := range bad {
		if w.Validate() == nil {
			t.Fatalf("window %d accepted", i)
		}
	}
}
