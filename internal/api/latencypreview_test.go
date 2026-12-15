package api

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/adaptive"
)

// seedLatency writes hourly rollups for a check: for each of the last `days` whole hours before now, the mean
// latency f(i) over 20 results, where i counts from the oldest hour. A negative value leaves the hour empty.
func (e *env) seedLatency(checkID string, days int, f func(i int, t time.Time) float64) {
	e.t.Helper()
	end := time.Now().UTC().Truncate(time.Hour)
	start := end.Add(-time.Duration(days) * 24 * time.Hour)
	e.ownerExec(func(c *pgx.Conn) {
		for i := 0; i < days*24; i++ {
			t := start.Add(time.Duration(i) * time.Hour)
			v := f(i, t)
			if v < 0 {
				continue
			}
			if _, err := c.Exec(context.Background(), `INSERT INTO check_rollup_1h (org_id, check_id, agent_id, bucket, total, failed, latency_sum_ms, latency_max_ms)
			    VALUES ($1::uuid, $2::uuid, gen_random_uuid(), $3, 20, 0, $4, $5)`, e.org, checkID, t, int64(v*20), int(v)+5); err != nil {
				e.t.Fatal(err)
			}
		}
	})
}

type previewResp struct {
	Preview struct {
		Enabled bool
		Note    string
	}
	Summary adaptive.Summary
	Windows []adaptive.Window
	Points  []adaptive.Point
	Period  struct{ Days int }
}

func (e *env) latencyPreview(id, query string, want int) (r previewResp) {
	e.t.Helper()
	e.call("GET", "/api/v1/checks/"+id+"/latency-preview"+query, e.token, nil, want, &r)
	return
}

func TestThePreviewShowsPeaksAsNormalAndARegressionWithItsRangeAndReason(t *testing.T) {
	e := newEnv(t)
	c := e.newExternal(uniq("api"), 300)
	// 21 days: 80 ms, a 300 ms peak at 18:00 UTC every day, and a regression to 250 ms for 8 hours on day 18.
	// The regression starts at the first 02:00 UTC after day 18, so it never meets the 18:00 peak whatever time of
	// day the test runs.
	regStart := -1
	e.seedLatency(c.ID, 21, func(i int, tm time.Time) float64 {
		if regStart < 0 && i >= 18*24 && tm.Hour() == 2 {
			regStart = i
		}
		if regStart >= 0 && i < regStart+8 {
			return 250
		}
		if tm.Hour() == 18 {
			return 300
		}
		return 80 + float64((i*7)%5)
	})
	r := e.latencyPreview(c.ID, "?fixed_ms=200", 200)
	if r.Preview.Enabled || !strings.Contains(r.Preview.Note, "nothing here raises an alert") {
		t.Fatalf("%+v", r.Preview)
	}
	if r.Period.Days != 21 || len(r.Points) != 21*24 {
		t.Fatalf("%d points", len(r.Points))
	}
	s := r.Summary
	if s.Learning == 0 || s.Judged == 0 || s.Hours != 21*24 {
		t.Fatalf("%+v", s)
	}
	// The regression is found by the baseline, and the daily peak is not.
	if len(r.Windows) != 1 || r.Windows[0].Hours != 8 || !r.Windows[0].Sustained {
		t.Fatalf("%+v", r.Windows)
	}
	var shown bool
	for _, p := range r.Points {
		if p.Anomaly {
			shown = true
			if p.Low == nil || p.High == nil || p.Observed == nil || p.Reason == "" || p.Basis == "" {
				t.Fatalf("%+v", p)
			}
		}
	}
	if !shown {
		t.Fatal("no anomaly")
	}
	// The fixed limit of 200 ms trips for the peaks and the regression; the baseline for the regression only.
	if s.OnlyFixed < 10 || s.Both != 8 || s.OnlyAdaptive != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestThePreviewHandlesNoDataAndMissingHoursAndLeavesNothingChanged(t *testing.T) {
	e := newEnv(t)
	c := e.newExternal(uniq("quiet"), 300)
	r := e.latencyPreview(c.ID, "", 200)
	if r.Summary.Missing != 21*24 || r.Summary.Judged != 0 || len(r.Windows) != 0 {
		t.Fatalf("%+v", r.Summary)
	}
	// The screen calls .length on these lists: they must be [] and never null when there is nothing to show.
	raw := e.call("GET", "/api/v1/checks/"+c.ID+"/latency-preview", e.token, nil, 200, nil)
	if !bytes.Contains(raw, []byte(`"windows":[]`)) || bytes.Contains(raw, []byte(`"points":null`)) {
		t.Fatalf("empty lists must be [] not null: %s", raw)
	}
	// Half the hours missing: they are counted, not judged.
	e.seedLatency(c.ID, 21, func(i int, tm time.Time) float64 {
		if i%2 == 0 {
			return -1
		}
		return 90
	})
	r = e.latencyPreview(c.ID, "", 200)
	if r.Summary.Missing != 21*12 {
		t.Fatalf("%+v", r.Summary)
	}
	// Nothing was created by looking: no incident and no timer for the preview.
	if open, _ := e.incidentsWithTitle(c.ID); open != 0 {
		t.Fatal("a preview raised something")
	}
}

func TestThePreviewValidatesItsInputAndHonoursTheOrganization(t *testing.T) {
	e := newEnv(t)
	c := e.newExternal(uniq("v"), 300)
	for _, q := range []string{"?days=7", "?days=61", "?days=x", "?sensitivity=1", "?sensitivity=7", "?sensitivity=x", "?fixed_ms=0", "?fixed_ms=-5", "?fixed_ms=x"} {
		e.latencyPreview(c.ID, q, 400)
	}
	e.latencyPreview(c.ID, "?days=8&sensitivity=2&fixed_ms=100", 200)
	e.latencyPreview("00000000-0000-4000-8000-000000000000", "", 404)
	e.latencyPreview("not-an-id", "", 400)
	other := newEnv(t)
	other.call("GET", "/api/v1/checks/"+c.ID+"/latency-preview", other.token, nil, 404, nil)
	_, _, viewer := e.newMember("viewer")
	e.call("GET", "/api/v1/checks/"+c.ID+"/latency-preview", viewer, nil, 200, nil)
}
