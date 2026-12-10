package checks

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func minute(i int, agent string, total, failed int) sample {
	return sample{At: t0.Add(-time.Duration(i) * time.Minute), AgentID: agent, Total: total, Failed: failed, LatSum: int64(total) * 100, LatMax: 100, Span: time.Minute}
}

func pct(u *Uptime) float64 {
	if u.Percent == nil {
		return -1
	}
	return *u.Percent
}

func TestUptimeIsQuorumAware(t *testing.T) {
	// Ten minutes, three agents. Agent a fails the whole time; b and c are fine.
	var s []sample
	for i := 1; i <= 10; i++ {
		s = append(s, minute(i, "a", 1, 1), minute(i, "b", 1, 0), minute(i, "c", 1, 0))
	}
	// Quorum 1: any single failing agent is downtime. Quorum 2: it is not.
	if p := pct(compute(s, 1, Ranges["24h"], t0).Uptime["24h"]); p != 0 {
		t.Fatalf("quorum 1: %v", p)
	}
	if p := pct(compute(s, 2, Ranges["24h"], t0).Uptime["24h"]); p != 100 {
		t.Fatalf("one vantage point's failure must not count as downtime at quorum 2: %v", p)
	}
	// Add a second failing agent for 5 of the 10 minutes: now quorum 2 sees 50% down.
	s = nil
	for i := 1; i <= 10; i++ {
		bf := 0
		if i <= 5 {
			bf = 1
		}
		s = append(s, minute(i, "a", 1, 1), minute(i, "b", 1, bf), minute(i, "c", 1, 0))
	}
	if p := pct(compute(s, 2, Ranges["24h"], t0).Uptime["24h"]); p != 50 {
		t.Fatalf("%v", p)
	}
}

func TestMissingDataIsNotDowntimeAndCoverageSaysSo(t *testing.T) {
	// One agent, results only for the first 12 of the last 24 hours (it was offline after).
	var s []sample
	for i := 12 * 60; i < 24*60; i++ {
		s = append(s, minute(i, "a", 1, 0))
	}
	u := compute(s, 1, Ranges["24h"], t0).Uptime["24h"]
	if pct(u) != 100 {
		t.Fatalf("silence was counted as downtime: %v", pct(u))
	}
	if u.Coverage < 0.49 || u.Coverage > 0.51 {
		t.Fatalf("coverage %v", u.Coverage)
	}
	if empty := compute(nil, 1, Ranges["24h"], t0).Uptime["24h"]; empty.Percent != nil || empty.Coverage != 0 {
		t.Fatalf("no data must read as unknown, not 100%%: %+v", empty)
	}
}

func TestHourlyRollupsWeighByFailureRatioNotAnyBlip(t *testing.T) {
	// 20 days ago the data is hourly. One hour had 6 of 60 probes fail: 10% of that hour, not a full down hour.
	old := sample{At: t0.Add(-20 * 24 * time.Hour).Truncate(time.Hour), AgentID: "a", Total: 60, Failed: 6, Span: time.Hour}
	ok := sample{At: old.At.Add(-time.Hour), AgentID: "a", Total: 60, Failed: 0, Span: time.Hour}
	h := compute([]sample{old, ok}, 1, Ranges["30d"], t0)
	if p := pct(h.Uptime["30d"]); p < 94.9 || p > 95.1 {
		t.Fatalf("%v", p)
	}
	if h.Uptime["24h"].Percent != nil {
		t.Fatal("a 24h figure invented from 20-day-old data")
	}
}

func TestSeriesBucketsAverageLatencyAndFlagDownShare(t *testing.T) {
	s := []sample{
		{At: t0.Add(-3 * time.Minute), AgentID: "a", Total: 1, Failed: 0, LatSum: 100, LatMax: 100, Span: time.Minute},
		{At: t0.Add(-2 * time.Minute), AgentID: "a", Total: 1, Failed: 1, LatSum: 300, LatMax: 300, Span: time.Minute},
	}
	h := compute(s, 1, Ranges["24h"], t0)
	var tot, failed, maxMS int
	var avg int
	var down float64
	for _, p := range h.Series {
		tot += p.Total
		failed += p.Failed
		maxMS = max(maxMS, p.MaxMS)
		if p.Total > 0 {
			avg, down = p.AvgMS, max(down, p.DownPct)
		}
	}
	if tot != 2 || failed != 1 || maxMS != 300 || avg != 200 || down != 50 {
		t.Fatalf("total=%d failed=%d max=%d avg=%d down=%v", tot, failed, maxMS, avg, down)
	}
	if len(h.Series) < 288 {
		t.Fatalf("expected a point per 5 minutes across 24h, got %d", len(h.Series))
	}
}
