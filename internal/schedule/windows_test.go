package schedule

import (
	"testing"
	"time"
)

func TestLocalCoverage(t *testing.T) {
	loc := mustLoc(t, "America/New_York")
	base := Layer{Users: []string{"fallback"}, Kind: "weekly", Anchor: ts("2026-01-01T00:00:00Z")}
	upper := base
	upper.Users = []string{"day"}
	upper.Index = 1
	upper.Windows = []Window{{Days: []time.Weekday{time.Friday, time.Monday}, Start: "09:00", End: "17:00"}}
	got, err := Generate(loc, []Layer{base, upper}, nil, ts("2026-03-06T00:00:00Z"), ts("2026-03-10T00:00:00Z"))
	if err != nil || len(got) != 5 || got[2].UserID != "fallback" || !got[1].Start.Equal(ts("2026-03-06T14:00:00Z")) || !got[3].Start.Equal(ts("2026-03-09T13:00:00Z")) {
		t.Fatalf("%v %v", got, err)
	}
	upper.Windows = []Window{{Days: []time.Weekday{time.Saturday}, Start: "22:00", End: "06:00"}}
	got, err = Generate(loc, []Layer{upper}, nil, ts("2026-03-08T04:00:00Z"), ts("2026-03-09T00:00:00Z"))
	if err != nil || len(got) != 1 || got[0].End.Sub(got[0].Start) != 6*time.Hour {
		t.Fatalf("overnight %v %v", got, err)
	}
	upper.Windows = []Window{{Days: []time.Weekday{time.Sunday}, Start: "01:15", End: "01:45"}}
	got, err = Generate(loc, []Layer{upper}, nil, ts("2026-11-01T00:00:00Z"), ts("2026-11-02T00:00:00Z"))
	if err != nil || len(got) != 2 || got[1].Start.Sub(got[0].Start) != time.Hour {
		t.Fatalf("repeat %v %v", got, err)
	}
	upper.Windows[0].Days = []time.Weekday{8}
	if _, err := Generate(loc, []Layer{upper}, nil, base.Anchor, base.Anchor.Add(time.Hour)); err == nil {
		t.Fatal("invalid weekday accepted")
	}
}
