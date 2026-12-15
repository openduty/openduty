package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestAlertIntakeUnderConcurrentLoad fires many alerts at once through the real HTTP handlers into Postgres.
// Every distinct alert must become exactly one incident (a repeat of the same key adds none), nothing may be
// refused or fail, and the slowest requests must stay reasonable. OPENDUTY_LOAD_EVENTS raises the volume for a
// manual run, for example OPENDUTY_LOAD_EVENTS=20000.
func TestAlertIntakeUnderConcurrentLoad(t *testing.T) {
	e := newEnv(t)
	unique := 400
	if v, err := strconv.Atoi(os.Getenv("OPENDUTY_LOAD_EVENTS")); err == nil && v > 0 {
		unique = v
	}
	const workers = 24
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: workers}}

	var mu sync.Mutex
	var lat []time.Duration
	var bad []string
	post := func(key string) {
		b, _ := json.Marshal(trigger(e.svcTok, key))
		start := time.Now()
		resp, err := client.Post(e.srv.URL+"/v2/enqueue", "application/json", bytes.NewReader(b))
		d := time.Since(start)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			bad = append(bad, err.Error())
			return
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			bad = append(bad, fmt.Sprintf("%s: %d", key, resp.StatusCode))
		}
		lat = append(lat, d)
	}

	jobs := make(chan string)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range jobs {
				post(k)
			}
		}()
	}
	run := uniq("load")
	started := time.Now()
	for i := 0; i < unique; i++ {
		k := fmt.Sprintf("%s-%d", run, i)
		jobs <- k
		jobs <- k // the same alert again, as a noisy sender would
	}
	close(jobs)
	wg.Wait()
	elapsed := time.Since(started)

	if len(bad) > 0 {
		t.Fatalf("%d of %d requests failed, first: %v", len(bad), 2*unique, bad[:min(5, len(bad))])
	}
	// Counted as the table owner: the application role sees only one organization per transaction.
	oc, err := pgx.Connect(t.Context(), os.Getenv("OPENDUTY_TEST_OWNER_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer oc.Close(t.Context())
	var n int
	if err := oc.QueryRow(t.Context(), `SELECT count(*) FROM incident WHERE org_id = $1::uuid`, e.org).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != unique {
		t.Fatalf("%d incidents for %d distinct alerts (each sent twice)", n, unique)
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	p50, p99 := lat[len(lat)/2], lat[len(lat)*99/100]
	t.Logf("%d requests in %s (%.0f/s), p50 %s, p99 %s, max %s", len(lat), elapsed.Round(time.Millisecond), float64(len(lat))/elapsed.Seconds(), p50, p99, lat[len(lat)-1])
	if p99 > 5*time.Second {
		t.Fatalf("p99 %s is too slow", p99)
	}
}
