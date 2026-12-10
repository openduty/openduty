package schedule

import (
	"testing"
	"time"
)

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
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

func TestDailyRotationKeepsLocalHandoffAcrossDST(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	// Handoff 09:00 New York. US DST starts 2026-03-08, so the UTC instant of
	// the handoff moves from 14:00Z to 13:00Z.
	anchor := time.Date(2026, 3, 6, 9, 0, 0, 0, ny)
	segs, err := Generate(ny, []Layer{{Index: 0, Kind: "daily", Anchor: anchor, Users: []string{"a", "b"}}},
		nil, ts("2026-03-06T14:00:00Z"), ts("2026-03-10T13:00:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	want := []Segment{
		{"a", ts("2026-03-06T14:00:00Z"), ts("2026-03-07T14:00:00Z"), "layer"},
		{"b", ts("2026-03-07T14:00:00Z"), ts("2026-03-08T13:00:00Z"), "layer"}, // 23h day
		{"a", ts("2026-03-08T13:00:00Z"), ts("2026-03-09T13:00:00Z"), "layer"},
		{"b", ts("2026-03-09T13:00:00Z"), ts("2026-03-10T13:00:00Z"), "layer"},
	}
	if len(segs) != len(want) {
		t.Fatalf("got %d segments: %+v", len(segs), segs)
	}
	for i := range want {
		if segs[i].UserID != want[i].UserID || !segs[i].Start.Equal(want[i].Start) || !segs[i].End.Equal(want[i].End) {
			t.Errorf("seg %d: got %+v want %+v", i, segs[i], want[i])
		}
	}
}

func TestWeeklyAndCustomRotation(t *testing.T) {
	utc := time.UTC
	w, _ := Generate(utc, []Layer{{Index: 0, Kind: "weekly", Anchor: ts("2026-01-05T09:00:00Z"), Users: []string{"a", "b", "c"}}},
		nil, ts("2026-01-05T09:00:00Z"), ts("2026-01-26T09:00:00Z"))
	if len(w) != 3 || w[0].UserID != "a" || w[1].UserID != "b" || w[2].UserID != "c" ||
		!w[0].End.Equal(ts("2026-01-12T09:00:00Z")) {
		t.Fatalf("weekly: %+v", w)
	}
	c, _ := Generate(utc, []Layer{{Index: 0, Kind: "custom", ShiftLength: 8 * time.Hour, Anchor: ts("2026-01-01T00:00:00Z"), Users: []string{"a", "b"}}},
		nil, ts("2026-01-01T00:00:00Z"), ts("2026-01-02T00:00:00Z"))
	if len(c) != 3 || c[0].UserID != "a" || c[1].UserID != "b" || c[2].UserID != "a" {
		t.Fatalf("custom: %+v", c)
	}
	if _, err := Generate(utc, []Layer{{Kind: "custom", Anchor: ts("2026-01-01T00:00:00Z"), Users: []string{"a"}}},
		nil, ts("2026-01-01T00:00:00Z"), ts("2026-01-02T00:00:00Z")); err == nil {
		t.Fatal("custom rotation without length must error")
	}
}

func TestStartingMidRotationAndBeforeAnchor(t *testing.T) {
	l := Layer{Index: 0, Kind: "daily", Anchor: ts("2026-01-01T09:00:00Z"), Users: []string{"a", "b", "c"}}
	// 100 days in: shift index 100 -> user index 100%3 = 1 ("b").
	segs, _ := Generate(time.UTC, []Layer{l}, nil, ts("2026-04-11T10:00:00Z"), ts("2026-04-11T11:00:00Z"))
	if len(segs) != 1 || segs[0].UserID != "b" {
		t.Fatalf("mid rotation: %+v", segs)
	}
	// Before the anchor the layer is inactive: a gap, not a shift.
	segs, _ = Generate(time.UTC, []Layer{l}, nil, ts("2025-12-30T00:00:00Z"), ts("2026-01-01T09:00:00Z"))
	if len(segs) != 0 {
		t.Fatalf("expected a gap before the anchor, got %+v", segs)
	}
}

func TestOverrideSplitsLayerShiftAndHigherLayerWins(t *testing.T) {
	base := Layer{Index: 0, Kind: "weekly", Anchor: ts("2026-01-05T00:00:00Z"), Users: []string{"a"}}
	top := Layer{Index: 1, Kind: "custom", ShiftLength: 24 * time.Hour, Anchor: ts("2026-01-07T00:00:00Z"), Users: []string{"b"}}
	ovs := []Override{{UserID: "z", Start: ts("2026-01-06T12:00:00Z"), End: ts("2026-01-06T18:00:00Z")}}
	segs, err := Generate(time.UTC, []Layer{base, top}, ovs, ts("2026-01-05T00:00:00Z"), ts("2026-01-09T00:00:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		u, src string
		s, e   string
	}
	want := []row{
		{"a", "layer", "2026-01-05T00:00:00Z", "2026-01-06T12:00:00Z"},
		{"z", "override", "2026-01-06T12:00:00Z", "2026-01-06T18:00:00Z"},
		{"a", "layer", "2026-01-06T18:00:00Z", "2026-01-07T00:00:00Z"},
		{"b", "layer", "2026-01-07T00:00:00Z", "2026-01-09T00:00:00Z"}, // layer 1 beats layer 0, merged
	}
	if len(segs) != len(want) {
		t.Fatalf("got %+v", segs)
	}
	for i, w := range want {
		g := segs[i]
		if g.UserID != w.u || g.Source != w.src || !g.Start.Equal(ts(w.s)) || !g.End.Equal(ts(w.e)) {
			t.Errorf("seg %d: got %+v want %+v", i, g, w)
		}
	}
}

func TestSegmentsAreContiguousWithoutOverlap(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	layers := []Layer{
		{Index: 0, Kind: "weekly", Anchor: time.Date(2026, 1, 1, 9, 0, 0, 0, ny), Users: []string{"a", "b", "c", "d"}},
		{Index: 1, Kind: "daily", Anchor: time.Date(2026, 1, 3, 18, 0, 0, 0, ny), Users: []string{"e", "f"}},
	}
	ovs := []Override{{UserID: "z", Start: ts("2026-02-01T00:00:00Z"), End: ts("2026-02-03T00:00:00Z")}}
	from := ts("2026-01-01T00:00:00Z")
	segs, err := Generate(ny, layers, ovs, from, from.Add(90*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range segs {
		if !s.End.After(s.Start) {
			t.Fatalf("empty/negative segment %d: %+v", i, s)
		}
		if i > 0 && s.Start.Before(segs[i-1].End) {
			t.Fatalf("overlap at %d: %+v vs %+v", i, segs[i-1], s)
		}
	}
}
