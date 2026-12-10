package checks

import (
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestMeasureIngestCeiling measures sustained result ingest on whatever
// database the integration env points at. It is a measurement, not a
// pass/fail test: run with OPENDUTY_BENCH=1 and read the log. The numbers in
// guides/check-capacity.md came from this test.
func TestMeasureIngestCeiling(t *testing.T) {
	if os.Getenv("OPENDUTY_BENCH") == "" {
		t.Skip("set OPENDUTY_BENCH=1 to measure")
	}
	e := setup(t)
	const agents, checksPerAgent, batch = 8, 250, 100
	var ag []string
	for i := 0; i < agents; i++ {
		ag = append(ag, e.enrol(`{}`))
	}
	var cs []string
	for i := 0; i < checksPerAgent; i++ {
		cs = append(cs, e.check(fmt.Sprintf("bench-%d", i), `{}`, 1, 1))
	}
	dur := 10 * time.Second
	var results, batches atomic.Int64
	var wg sync.WaitGroup
	stop := time.Now().Add(dur)
	for ai, a := range ag {
		wg.Add(1)
		go func() {
			defer wg.Done()
			seq := int64(0)
			for time.Now().Before(stop) {
				seq++
				var rs []Result
				for j := 0; j < batch; j++ {
					rs = append(rs, Result{CheckID: cs[(int(seq)*batch+j+ai)%len(cs)], TS: time.Now().Add(time.Duration(j) * time.Microsecond), OK: true, LatencyMS: 20})
				}
				e.ingest(a, 0, Batch{Seq: seq, Results: rs})
				results.Add(int64(len(rs)))
				batches.Add(1)
			}
		}()
	}
	wg.Wait()
	rps := float64(results.Load()) / dur.Seconds()
	t.Logf("%d agents x %d checks: %.0f results/s sustained (%d batches of %d, %.1f ms/batch/agent) => supports about %.0f checks at 60s interval",
		agents, checksPerAgent, rps, batches.Load(), batch, dur.Seconds()*1000*float64(agents)/float64(batches.Load()), rps*60)
}
