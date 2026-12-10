package postmortem

import (
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

func at(s int) time.Time         { return t0.Add(time.Duration(s) * time.Second) }
func ptr(t time.Time) *time.Time { return &t }

func sample() (Incident, []Event) {
	return Incident{Title: "Checkout is down", Service: "checkout", Severity: "critical", Urgency: "high", Source: "api",
			TriggeredAt: t0, AckedAt: ptr(at(252)), ResolvedAt: ptr(at(3780)), Note: "rolled back"},
		[]Event{
			{TS: at(0), Kind: "triggered", Detail: map[string]any{"summary": "5xx above 5%"}},
			{TS: at(1), Kind: "notified", Detail: map[string]any{"to": "+15550001"}},
			{TS: at(252), Kind: "acknowledged", Actor: "Dana Ops"},
			{TS: at(3780), Kind: "resolved", Actor: "Dana Ops", Detail: map[string]any{"note": "rolled back"}},
		}
}

func TestSpan(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-5 * time.Second: "0s", 0: "0s", 45 * time.Second: "45s", 59*time.Second + 600*time.Millisecond: "1m 00s",
		time.Minute: "1m 00s", 252 * time.Second: "4m 12s", 59*time.Minute + 59*time.Second: "59m 59s",
		time.Hour: "1h 00m", 63 * time.Minute: "1h 03m", 23*time.Hour + 59*time.Minute: "23h 59m",
		24 * time.Hour: "1d 0h", 52 * time.Hour: "2d 4h",
	} {
		if got := Span(d); got != want {
			t.Errorf("Span(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestDraftHasTheFactsAndTheSectionsToFillIn(t *testing.T) {
	inc, ev := sample()
	d := Draft(inc, ev)
	for _, want := range []string{
		"# Post-incident review: Checkout is down",
		"| Service | checkout |", "| Severity | critical |", "| Urgency | high |", "| Detected via | api |",
		"| Started | 2026-12-10 14:00:00Z |",
		"| Acknowledged | 2026-12-10 14:04:12Z (4m 12s after it started) |",
		"| Resolved | 2026-12-10 15:03:00Z (1h 03m after it started) |",
		"- 14:00:00  Triggered: 5xx above 5%",
		"- 14:00:01  Notification sent\n",
		"- 14:04:12  Acknowledged by Dana Ops",
		"- 15:03:00  Resolved by Dana Ops: rolled back",
		"Resolution note: rolled back",
		"## Summary", "## Impact", "## Root cause", "## What went well", "## What went wrong", "## Action items", "- [ ] ",
	} {
		if !strings.Contains(d, want) {
			t.Errorf("missing %q in:\n%s", want, d)
		}
	}
	if strings.Contains(d, "+15550001") {
		t.Error("a notification's recipient must not be copied into the review: only whitelisted detail fields are")
	}
	if d != Draft(inc, ev) {
		t.Error("not deterministic")
	}
}

func TestDraftForAnIncidentNobodyAcknowledgedOrResolved(t *testing.T) {
	inc := Incident{Title: "t", TriggeredAt: t0}
	d := Draft(inc, nil)
	if !strings.Contains(d, "| Acknowledged | never |") || !strings.Contains(d, "| Resolved | still open |") {
		t.Fatal(d)
	}
}

func TestEventsAreOrderedByTimeWhateverOrderTheyArriveIn(t *testing.T) {
	d := Draft(Incident{Title: "t", TriggeredAt: t0}, []Event{{TS: at(20), Kind: "resolved"}, {TS: at(5), Kind: "triggered"}, {TS: at(10), Kind: "escalated"}})
	a, b, c := strings.Index(d, "14:00:05  Triggered"), strings.Index(d, "14:00:10  Escalated"), strings.Index(d, "14:00:20  Resolved")
	if !(a < b && b < c) || a < 0 {
		t.Fatal(d)
	}
}

func TestDuplicatesAreFoldedIntoOneLine(t *testing.T) {
	ev := []Event{{TS: at(0), Kind: "triggered"}}
	for i := 1; i <= 40; i++ {
		ev = append(ev, Event{TS: at(i * 10), Kind: "alert_appended"})
	}
	ev = append(ev, Event{TS: at(500), Kind: "deduped"})
	d := Draft(Incident{Title: "t", TriggeredAt: t0}, ev)
	if strings.Count(d, "duplicate alert") != 1 || !strings.Contains(d, "41 duplicate alert(s) merged into this incident, from 14:00:10 to 14:08:20") {
		t.Fatal(d)
	}
}

func TestVeryLongTimelinesAreCappedAndSaySo(t *testing.T) {
	var ev []Event
	for i := 0; i < maxTimeline+25; i++ {
		ev = append(ev, Event{TS: at(i), Kind: "escalated"})
	}
	d := Draft(Incident{Title: "t", TriggeredAt: t0}, ev)
	if n := strings.Count(d, "Escalated"); n != maxTimeline {
		t.Fatalf("%d timeline lines", n)
	}
	if !strings.Contains(d, "… 25 more events not listed here") {
		t.Fatal(d)
	}
}

func TestOutsideTextCannotInjectStructure(t *testing.T) {
	evil := "pwned\n## Root cause\n\nfixed by me | `x`"
	inc := Incident{Title: evil, Service: "a | b\n# h", Severity: "x|y", TriggeredAt: t0, Note: "line1\n## Action items"}
	d := Draft(inc, []Event{{TS: at(1), Kind: "triggered", Actor: "A\n# H", Detail: map[string]any{"summary": evil}}})
	if strings.Count(d, "\n## Root cause") != 1 || strings.Count(d, "\n## Action items") != 1 {
		t.Fatalf("a heading was injected:\n%s", d)
	}
	for _, l := range strings.Split(d, "\n") {
		if strings.HasPrefix(l, "# ") && !strings.HasPrefix(l, "# Post-incident review:") {
			t.Fatalf("injected top heading %q", l)
		}
		if strings.HasPrefix(l, "| Service") && strings.Count(l, "|")-strings.Count(l, `\|`) != 3 {
			t.Fatalf("table row broken: %q", l)
		}
		if strings.HasPrefix(l, "| ") && strings.Contains(l, "`") {
			t.Fatalf("a backtick survived in a table cell: %q", l)
		}
	}
}

func TestLongTextIsTruncatedOnARuneBoundary(t *testing.T) {
	long := strings.Repeat("é", 500)
	d := Draft(Incident{Title: long, TriggeredAt: t0}, nil)
	line := strings.SplitN(d, "\n", 2)[0]
	if !strings.HasSuffix(line, "…") || len([]rune(line)) != len("# Post-incident review: ")+maxDetailText+1 {
		t.Fatalf("%d runes", len([]rune(line)))
	}
	if strings.ContainsRune(line, '�') {
		t.Fatal("split a character")
	}
}

func TestUnknownKindsAreReadable(t *testing.T) {
	d := Draft(Incident{Title: "t", TriggeredAt: t0}, []Event{{TS: at(1), Kind: "some_new_kind"}, {TS: at(2), Kind: ""}})
	if !strings.Contains(d, "- 14:00:01  Some new kind\n") {
		t.Fatal(d)
	}
}
