package ical

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func at(h int) time.Time { return time.Date(2026, 6, 1, h, 0, 0, 0, time.UTC) }

func TestTextEscapes(t *testing.T) {
	for in, want := range map[string]string{
		`plain`:                    `plain`,
		`a,b;c`:                    `a\,b\;c`,
		`back\slash`:               `back\\slash`,
		"two\nlines":               `two\nlines`,
		"win\r\nlines":             `win\nlines`,
		"lone\rcr":                 `lone\ncr`,
		"bell\x07 nul\x00 del\x7f": `bell nul del`,
		"tab\there":                "tabhere", // control characters are dropped
	} {
		if got := Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
	// A value can never end its line early or start a new property.
	if got := Text("x\nEND:VCALENDAR"); strings.ContainsAny(got, "\r\n") {
		t.Fatalf("a newline survived: %q", got)
	}
}

func TestFoldKeepsLinesWithinLimitAndCharactersWhole(t *testing.T) {
	long := "SUMMARY:" + strings.Repeat("é", 100) + strings.Repeat("a", 50) + "日本語"
	got := Fold(long)
	lines := strings.Split(got, "\r\n")
	if len(lines) < 3 {
		t.Fatalf("expected several lines, got %d", len(lines))
	}
	for i, l := range lines {
		if len(l) > 75 {
			t.Errorf("line %d is %d octets", i, len(l))
		}
		if !utf8.ValidString(l) {
			t.Errorf("line %d splits a character", i)
		}
		if i > 0 && l[0] != ' ' {
			t.Errorf("continuation %d does not start with a space", i)
		}
	}
	// Unfolding restores the original.
	if un := strings.ReplaceAll(got, "\r\n ", ""); un != long {
		t.Fatal("unfolded text differs from the original")
	}
	if Fold("short") != "short" {
		t.Fatal("short lines are untouched")
	}
	exact := strings.Repeat("x", 75)
	if Fold(exact) != exact {
		t.Fatal("a line of exactly 75 octets is not folded")
	}
	if got := Fold(exact + "y"); got != exact+"\r\n y" {
		t.Fatalf("76 octets fold after 75: %q", got)
	}
}

func TestMergeJoinsTouchingShiftsOfTheSameSchedule(t *testing.T) {
	in := []Shift{
		{ScheduleID: "a", Schedule: "A", Start: at(10), End: at(12)},
		{ScheduleID: "a", Schedule: "A", Start: at(8), End: at(10)},  // touches, listed out of order
		{ScheduleID: "a", Schedule: "A", Start: at(9), End: at(11)},  // contained
		{ScheduleID: "a", Schedule: "A", Start: at(14), End: at(15)}, // gap: stays separate
		{ScheduleID: "b", Schedule: "B", Start: at(12), End: at(13)}, // other schedule: never joined
		{ScheduleID: "b", Schedule: "B", Start: at(13), End: at(14), Override: true},
		// A long shift with a short one inside it, and two schedules whose shifts interleave in time.
		{ScheduleID: "c", Schedule: "C", Start: at(1), End: at(7)},
		{ScheduleID: "c", Schedule: "C", Start: at(2), End: at(3)},
		{ScheduleID: "d", Schedule: "D", Start: at(5), End: at(6)},
		{ScheduleID: "c", Schedule: "C", Start: at(7), End: at(7).Add(30 * time.Minute)},
	}
	copyIn := append([]Shift(nil), in...)
	got := Merge(in)
	for i := range in {
		if in[i] != copyIn[i] {
			t.Fatal("input was modified")
		}
	}
	type w struct {
		id   string
		s, e int
	}
	var have []w
	for _, g := range got {
		have = append(have, w{g.ScheduleID, g.Start.Hour(), g.End.Hour()})
	}
	want := []w{{"c", 1, 7}, {"d", 5, 6}, {"a", 8, 12}, {"b", 12, 14}, {"a", 14, 15}}
	if len(got) == 5 && got[0].End.Sub(at(7)) != 30*time.Minute {
		t.Fatalf("the long shift must absorb the contained one and the touching one: %v", got[0])
	}
	if len(have) != len(want) {
		t.Fatalf("%v", have)
	}
	for i := range want {
		if have[i] != want[i] {
			t.Fatalf("%v want %v", have, want)
		}
	}
	if got[1].Override {
		t.Fatal("a block that includes regular time is not flagged as an override")
	}
	if g := Merge([]Shift{{ScheduleID: "a", Start: at(1), End: at(2), Override: true}, {ScheduleID: "a", Start: at(2), End: at(3), Override: true}}); len(g) != 1 || !g[0].Override {
		t.Fatalf("two overrides in a row stay an override: %+v", g)
	}
	if len(Merge(nil)) != 0 {
		t.Fatal("empty in, empty out")
	}
}

func TestUIDIsStableAndSpecific(t *testing.T) {
	a := UID("s1", at(8), at(9), "example.test")
	if a != UID("s1", at(8), at(9), "example.test") {
		t.Fatal("not deterministic")
	}
	for name, other := range map[string]string{
		"schedule": UID("s2", at(8), at(9), "example.test"),
		"start":    UID("s1", at(7), at(9), "example.test"),
		"end":      UID("s1", at(8), at(10), "example.test"),
	} {
		if other == a {
			t.Errorf("a different %s gives the same UID", name)
		}
	}
	if !strings.HasSuffix(a, "@example.test") {
		t.Fatal(a)
	}
	if UID("s1", at(8).In(time.FixedZone("x", 3600)), at(9), "d") != UID("s1", at(8), at(9), "d") {
		t.Fatal("UID depends on the zone the time is held in")
	}
}

func TestCalendarShape(t *testing.T) {
	out := Calendar("Ann; B,", "Acme", []Shift{
		{ScheduleID: "s", Schedule: "Primary, EU", Start: at(8), End: at(16)},
		{ScheduleID: "s", Schedule: "Primary, EU", Start: at(20), End: at(22), Override: true},
	}, at(1), "example.test")
	if !strings.Contains(out, "METHOD:PUBLISH\r\n") {
		t.Fatal("a subscribed feed is a PUBLISH calendar")
	}
	if !strings.HasPrefix(out, "BEGIN:VCALENDAR\r\nVERSION:2.0\r\n") || !strings.HasSuffix(out, "END:VCALENDAR\r\n") {
		t.Fatalf("framing: %q", out)
	}
	if strings.Contains(strings.ReplaceAll(out, "\r\n", ""), "\n") || strings.Contains(strings.ReplaceAll(out, "\r\n", ""), "\r") {
		t.Fatal("every line must end with CRLF")
	}
	for _, want := range []string{
		"DTSTART:20260601T080000Z\r\n", "DTEND:20260601T160000Z\r\n", "DTSTAMP:20260601T010000Z\r\n",
		`SUMMARY:On call: Primary\, EU` + "\r\n", `X-WR-CALNAME:On call: Ann\; B\, (Acme)` + "\r\n",
		"DESCRIPTION:Override\r\n", "TRANSP:TRANSPARENT\r\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if n := strings.Count(out, "BEGIN:VEVENT"); n != 2 || strings.Count(out, "END:VEVENT") != 2 {
		t.Fatalf("events: %d", n)
	}
	if strings.Count(out, "DESCRIPTION:") != 1 {
		t.Fatal("only the override carries a description")
	}
	empty := Calendar("A", "O", nil, at(0), "d")
	if strings.Contains(empty, "VEVENT") || !strings.Contains(empty, "END:VCALENDAR") {
		t.Fatal("a person with no shifts still gets a valid, empty calendar")
	}
}
