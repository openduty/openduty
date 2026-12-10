package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/notify"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

// Tier 3: several stateless api replicas behind a load balancer, several timer
// replicas, several competing notify workers, all on one Postgres. These tests
// run that shape in one process (separate Server, Engine and worker instances
// sharing only the database) and assert the properties that make it safe.

// lb is a round-robin load balancer over replica URLs. Down replicas are skipped.
type lb struct {
	urls []string
	down []atomic.Bool
	n    atomic.Uint64
}

func (l *lb) pick() string {
	for i := 0; i < len(l.urls); i++ {
		k := int(l.n.Add(1)) % len(l.urls)
		if !l.down[k].Load() {
			return l.urls[k]
		}
	}
	return ""
}

func (e *env) replica() (*httptest.Server, *Server) {
	s := &Server{Store: e.store, Engine: &incident.Engine{}, Signer: ackurl.Signer{Secret: []byte("test-secret")},
		BaseURL: "https://od.test", SlackSecret: "slack-secret", TelegramSecret: "tg-secret"}
	ts := httptest.NewServer(s.Handler())
	e.t.Cleanup(ts.Close)
	return ts, s
}

type countingNotifier struct {
	mu    sync.Mutex
	sends map[string]int
}

func (c *countingNotifier) Kind() string { return "sms" }
func (c *countingNotifier) Send(_ context.Context, d notify.Delivery) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sends[d.Message.IncidentID]++
	return "", nil
}

func post(t *testing.T, url string, body map[string]any) int {
	t.Helper()
	b := mustJSON(body)
	resp, err := http.Post(url+"/v2/enqueue", "application/json", strings.NewReader(string(b)))
	if err != nil {
		t.Error(err)
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestHAReplicasDedupConcurrentTriggersAndSurviveReplicaLoss(t *testing.T) {
	e := newEnv(t)
	r2, _ := e.replica()
	r3, _ := e.replica()
	l := &lb{urls: []string{e.srv.URL, r2.URL, r3.URL}, down: make([]atomic.Bool, 3)}

	// 1. The same alert hammering all replicas at once: exactly one incident.
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c := post(t, l.pick(), trigger(e.svcTok, "ha-same")); c != 202 {
				t.Errorf("status %d", c)
			}
		}()
	}
	wg.Wait()
	if n := len(e.openIncidents()); n != 1 {
		t.Fatalf("%d incidents from one alert sent through 3 replicas", n)
	}

	// 2. A replica dies mid-flight: the LB skips it and nothing is lost.
	l.down[0].Store(true)
	e.srv.CloseClientConnections()
	for i := 0; i < 10; i++ {
		if c := post(t, l.pick(), trigger(e.svcTok, fmt.Sprintf("ha-after-loss-%d", i))); c != 202 {
			t.Fatalf("status %d after replica loss", c)
		}
	}
	if n := len(e.openIncidents()); n != 11 {
		t.Fatalf("expected 11 open incidents, got %d", n)
	}
	// 3. Sessions are stored in Postgres, so any replica accepts a token issued by another.
	for _, u := range []string{r2.URL, r3.URL} {
		req, _ := http.NewRequest("GET", u+"/api/v1/incidents", nil)
		req.Header.Set("Authorization", "Bearer "+e.token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("session not valid on another replica: %v %v", err, resp)
		}
		resp.Body.Close()
	}
}

func TestHACompetingTimerAndNotifyWorkersFireEachThingExactlyOnce(t *testing.T) {
	e := newEnv(t)
	r2, _ := e.replica()
	const n = 24
	for i := 0; i < n; i++ {
		url := e.srv.URL
		if i%2 == 1 {
			url = r2.URL
		}
		if c := post(t, url, trigger(e.svcTok, fmt.Sprintf("ha-timer-%d", i))); c != 202 {
			t.Fatalf("status %d", c)
		}
	}
	ctx := context.Background()
	cn := &countingNotifier{sends: map[string]int{}}
	cfg := notify.Config{BaseURL: e.s.BaseURL, Signer: e.s.Signer}

	// Three timer replicas (separate Engines) and three notify workers race on the same queues.
	var wg sync.WaitGroup
	run := func(f func() (int, error)) {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			c, err := f()
			if err != nil {
				t.Error(err)
				return
			}
			if c == 0 {
				return
			}
		}
	}
	for i := 0; i < 3; i++ {
		tw := &timerq.Worker{ID: fmt.Sprintf("timer-%d", i), Store: e.store, ClaimPool: e.claim, Handlers: (&incident.Engine{}).Handlers()}
		wg.Add(1)
		go run(func() (int, error) { return tw.RunOnce(ctx) })
	}
	wg.Wait()
	for i := 0; i < 3; i++ {
		nw := &notify.Worker{ID: fmt.Sprintf("notify-%d", i), Store: e.store, ClaimPool: e.claim, Cfg: cfg, Notifiers: map[string]notify.Notifier{"sms": cn}}
		wg.Add(1)
		go run(func() (int, error) { return nw.RunOnce(ctx) })
	}
	wg.Wait()

	if len(cn.sends) != n {
		t.Fatalf("%d of %d incidents were paged", len(cn.sends), n)
	}
	for id, c := range cn.sends {
		if c != 1 {
			t.Errorf("incident %s paged %d times", id, c)
		}
	}
	var pending int
	e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM notification WHERE state NOT IN ('sent','cancelled')`).Scan(&pending)
	})
	if pending != 0 {
		t.Fatalf("%d notifications left undelivered", pending)
	}
}
