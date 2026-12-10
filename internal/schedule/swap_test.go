package schedule

import (
	"testing"
	"time"
)

var s0 = time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)

func hr(n int) time.Time { return s0.Add(time.Duration(n) * time.Hour) }
func seg(u string, a, b int, src string) Segment {
	return Segment{UserID: u, Start: hr(a), End: hr(b), Source: src}
}

func TestCovers(t *testing.T) {
	segs := []Segment{seg("a", 0, 24, "layer"), seg("b", 24, 48, "layer"), seg("a", 48, 72, "layer"), seg("a", 72, 96, "override")}
	cases := []struct {
		name       string
		user       string
		start, end int
		want       bool
	}{
		{"inside one shift", "a", 2, 10, true},
		{"exactly one shift", "a", 0, 24, true},
		{"someone else's shift", "a", 24, 30, false},
		{"runs past the end of the shift", "a", 20, 26, false},
		{"starts before the shift", "a", -2, 5, false},
		{"across a gap to another person", "a", 20, 50, false},
		{"back to back shifts of the same person", "a", 48, 96, true},
		{"layer then override, contiguous", "a", 60, 90, true},
		{"empty window", "a", 5, 5, false},
		{"reversed window", "a", 10, 5, false},
		{"unknown user", "z", 0, 10, false},
		{"after everything", "a", 100, 110, false},
	}
	for _, c := range cases {
		if got := Covers(segs, c.user, hr(c.start), hr(c.end)); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
	// A hole inside two shifts of the same person is still a hole.
	holey := []Segment{seg("a", 0, 10, "layer"), seg("a", 11, 20, "layer")}
	if Covers(holey, "a", hr(5), hr(15)) {
		t.Error("an hour with nobody must not count as covered")
	}
	// Unsorted input and overlapping shifts of the same person.
	messy := []Segment{seg("a", 10, 20, "layer"), seg("a", 0, 12, "layer"), seg("a", 5, 8, "override")}
	if !Covers(messy, "a", hr(0), hr(20)) {
		t.Error("overlaps and ordering must not matter")
	}
}
