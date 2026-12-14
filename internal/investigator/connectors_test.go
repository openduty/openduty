package investigator

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type recorder struct {
	mu      sync.Mutex
	methods []string
	paths   []string
	auth    []string
	queries []url.Values
}

func (r *recorder) note(req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.methods = append(r.methods, req.Method)
	r.paths = append(r.paths, req.URL.Path)
	r.auth = append(r.auth, req.Header.Get("Authorization"))
	r.queries = append(r.queries, req.URL.Query())
}

func (r *recorder) onlyGets(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range r.methods {
		if m != "GET" {
			t.Fatalf("a connector sent %s", m)
		}
	}
}

var started = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func TestTheReadOnlyClientRefusesRedirectsOversizeAnswersAndSlowOnes(t *testing.T) {
	var hits int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
		case "/big":
			w.Write([]byte(strings.Repeat("x", maxBody+10)))
		case "/slow":
			<-r.Context().Done()
		default:
			w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()
	c, err := newReadOnly(srv.URL, http.Header{"Authorization": {"Bearer secret-token"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := c.get(ctx, "/redirect", nil); err == nil || hits != 0 {
		t.Fatalf("a redirect was followed or accepted: %v hits=%d", err, hits)
	}
	if _, err := c.get(ctx, "/big", nil); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Fatalf("%v", err)
	}
	slow, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.get(slow, "/slow", nil); err == nil || time.Since(start) > 2*time.Second || strings.Contains(err.Error(), srv.URL) || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
	if _, err := newReadOnly("ftp://x", nil, nil); err == nil {
		t.Fatal("a non-http address was accepted")
	}
	if b, err := c.get(ctx, "/ok", nil); err != nil || string(b) != `{"ok":true}` {
		t.Fatalf("%s %v", b, err)
	}
}

func TestPrometheusSummarisesSeriesWithinTheWindowAndOnlyReads(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.note(r)
		var series []string
		for i := 0; i < 13; i++ {
			series = append(series, fmt.Sprintf(`{"metric":{"__name__":"restarts","pod":"web-%d","token":"password=hunter2hunter2"},"values":[[%d,"1"],[%d,"1"],[%d,"4"]]}`,
				i, started.Add(-10*time.Minute).Unix(), started.Unix(), started.Add(5*time.Minute).Unix()))
		}
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[%s]}}`, strings.Join(series, ","))
	}))
	defer srv.Close()
	p, _ := NewPrometheus(srv.URL, "tok-123", nil)
	p.Now = func() time.Time { return started.Add(2 * time.Minute) } // "now" is only two minutes after the start
	f, err := p.Call(context.Background(), Call{Tool: "prometheus_range", Args: map[string]string{"query": "restarts", "minutes_before": "9999", "minutes_after": "9999"}}, started)
	if err != nil {
		t.Fatal(err)
	}
	rec.onlyGets(t)
	q := rec.queries[0]
	if rec.paths[0] != "/api/v1/query_range" || rec.auth[0] != "Bearer tok-123" || q.Get("query") != "restarts" {
		t.Fatalf("%v %v", rec.paths, q)
	}
	// Clamped to 120 minutes before, and the end is not in the future.
	if q.Get("start") != ts(started.Add(-120*time.Minute)) || q.Get("end") != ts(started.Add(2*time.Minute)) {
		t.Fatalf("window %s .. %s", q.Get("start"), q.Get("end"))
	}
	if strings.Contains(f.Text, "hunter2hunter2") || strings.Count(f.Text, "restarts{") != maxSeries || !strings.Contains(f.Text, "and 3 more series") || !strings.Contains(f.Text, "max 4") {
		t.Fatalf("%s", f.Text)
	}
	if f.Source != "prometheus" || !strings.Contains(f.Query, "restarts") || !strings.Contains(f.Query, "step") {
		t.Fatalf("%+v", f)
	}
}

func TestPrometheusReportsAnEmptyResultAnErrorAndABadQuery(t *testing.T) {
	mode := "empty"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mode == "empty" {
			w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
			return
		}
		w.Write([]byte(`{"status":"error","error":"parse error: password=hunter2hunter2"}`))
	}))
	defer srv.Close()
	p, _ := NewPrometheus(srv.URL, "", nil)
	p.Now = func() time.Time { return started.Add(time.Hour) }
	f, err := p.Call(context.Background(), Call{Args: map[string]string{"query": "up"}}, started)
	if err != nil || f.Text != "no series matched" {
		t.Fatalf("%+v %v", f, err)
	}
	mode = "error"
	_, err = p.Call(context.Background(), Call{Args: map[string]string{"query": "up"}}, started)
	if err == nil || strings.Contains(err.Error(), "hunter2hunter2") {
		t.Fatalf("%v", err)
	}
	for _, q := range []string{"", strings.Repeat("a", maxQuery+1)} {
		if _, err := p.Call(context.Background(), Call{Args: map[string]string{"query": q}}, started); err == nil {
			t.Fatalf("query %q accepted", q[:min(len(q), 10)])
		}
	}
}

func TestLokiReturnsAFewCleanedLinesOldestFirst(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.note(r)
		fmt.Fprintf(w, `{"status":"success","data":{"result":[{"values":[["%d","later: \u001b[2J connect failed token=abcdef123456789\nsecond line"],["%d","earlier %s"]]}]}}`,
			started.Add(time.Minute).UnixNano(), started.UnixNano(), strings.Repeat("y", 900))
	}))
	defer srv.Close()
	l, _ := NewLoki(srv.URL, "", nil)
	l.Now = func() time.Time { return started.Add(time.Hour) }
	f, err := l.Call(context.Background(), Call{Args: map[string]string{"query": `{app="x"}`}}, started)
	if err != nil {
		t.Fatal(err)
	}
	rec.onlyGets(t)
	if rec.queries[0].Get("limit") != fmt.Sprint(maxLogLines) {
		t.Fatalf("%v", rec.queries[0])
	}
	lines := strings.Split(f.Text, "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "10:00:00 earlier") || !strings.Contains(lines[1], "later") ||
		strings.ContainsAny(f.Text, "\x1b") || strings.Contains(f.Text, "abcdef123456789") || len([]rune(lines[0])) > maxLogLine+20 {
		t.Fatalf("%q", f.Text)
	}
}

const podsJSON = `{"items":[
 {"metadata":{"name":"web-7d9f-x2"},"status":{"phase":"Running","containerStatuses":[{"name":"app","ready":false,"restartCount":6,"state":{"waiting":{"reason":"CrashLoopBackOff"}},"lastState":{"terminated":{"reason":"OOMKilled","exitCode":137,"finishedAt":"2026-12-01T09:58:00Z"}}}]}},
 {"metadata":{"name":"db-0"},"status":{"phase":"Running","containerStatuses":[{"name":"pg","ready":true,"restartCount":0,"state":{}}]}}]}`

const eventsJSON = `{"items":[
 {"type":"Warning","reason":"BackOff","message":"Back-off restarting failed container","count":12,"lastTimestamp":"2026-12-01T09:59:00Z","involvedObject":{"kind":"Pod","name":"web-7d9f-x2"}},
 {"type":"Normal","reason":"Pulled","message":"pulled","count":1,"lastTimestamp":"2026-12-01T09:50:00Z","involvedObject":{"kind":"Pod","name":"web-7d9f-x2"}},
 {"type":"Warning","reason":"Unhealthy","message":"probe failed","count":2,"lastTimestamp":"2026-12-01T09:59:30Z","involvedObject":{"kind":"Pod","name":"db-0"}}]}`

func newKube(t *testing.T, rec *recorder) *Kube {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.note(r)
		switch r.URL.Path {
		case "/api/v1/namespaces/shop/pods":
			w.Write([]byte(podsJSON))
		case "/api/v1/namespaces/shop/events":
			w.Write([]byte(eventsJSON))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	tok := filepath.Join(dir, "token")
	os.WriteFile(tok, []byte("sa-token\n"), 0o600)
	k, err := NewKube(srv.URL, tok, filepath.Join(dir, "no-ca"))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestKubernetesPodsAndEventsAreReadWithTheServiceAccountOnly(t *testing.T) {
	rec := &recorder{}
	k := newKube(t, rec)
	ctx := context.Background()
	f, err := k.Call(ctx, Call{Tool: "kube_pods", Args: map[string]string{"namespace": "shop", "pod": "web"}}, started)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.Text, "web-7d9f-x2 Running") || !strings.Contains(f.Text, "restarts=6") || !strings.Contains(f.Text, "CrashLoopBackOff") ||
		!strings.Contains(f.Text, "OOMKilled(137)") || strings.Contains(f.Text, "db-0") {
		t.Fatalf("%s", f.Text)
	}
	f, err = k.Call(ctx, Call{Tool: "kube_events", Args: map[string]string{"namespace": "shop"}}, started)
	if err != nil || !strings.Contains(f.Text, "BackOff") || strings.Contains(f.Text, "Pulled") || !strings.Contains(f.Text, "Unhealthy") {
		t.Fatalf("%v %s", err, f.Text)
	}
	// Newest first.
	if strings.Index(f.Text, "Unhealthy") > strings.Index(f.Text, "BackOff") {
		t.Fatalf("%s", f.Text)
	}
	rec.onlyGets(t)
	for _, a := range rec.auth {
		if a != "Bearer sa-token" {
			t.Fatalf("%q", a)
		}
	}
}

func TestKubernetesNamesFromAlertTextCannotReachOtherPaths(t *testing.T) {
	rec := &recorder{}
	k := newKube(t, rec)
	for _, ns := range []string{"../secrets", "shop/../../x", "shop?watch=true", "Shop", "shop%2f..", "", "a b", strings.Repeat("a", 300)} {
		if _, err := k.Call(context.Background(), Call{Tool: "kube_pods", Args: map[string]string{"namespace": ns}}, started); err == nil {
			t.Fatalf("namespace %q was accepted", ns)
		}
	}
	if _, err := k.Call(context.Background(), Call{Tool: "kube_events", Args: map[string]string{"namespace": "shop", "object": "x/../y"}}, started); err == nil {
		t.Fatal("a bad object name was accepted")
	}
	if len(rec.paths) != 0 {
		t.Fatalf("requests were sent for refused names: %v", rec.paths)
	}
	if _, err := k.Call(context.Background(), Call{Tool: "kube_delete_pod", Args: map[string]string{"namespace": "shop"}}, started); err == nil {
		t.Fatal("an unknown tool ran")
	}
}

func TestGitHubUsesOnlyTheRepositoryTheOperatorMappedToTheService(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.note(r)
		fmt.Fprintf(w, `[{"sha":"abcdef1234567","ref":"main","environment":"production","description":"ship it","created_at":%q,"creator":{"login":"dev1"}}]`, started.Add(-30*time.Minute).Format(time.RFC3339))
	}))
	defer srv.Close()
	g, err := NewGitHub(srv.URL, "gh-token", map[string]string{"web": "acme/web"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f, err := g.Call(context.Background(), Call{Tool: "github_deployments", Args: map[string]string{"_service": "web"}}, started)
	if err != nil || !strings.Contains(f.Text, "abcdef1 main to production by dev1 (before") {
		t.Fatalf("%v %s", err, f.Text)
	}
	if rec.paths[0] != "/repos/acme/web/deployments" || rec.auth[0] != "Bearer gh-token" {
		t.Fatalf("%v %v", rec.paths, rec.auth)
	}
	rec.onlyGets(t)
	if _, err := g.Call(context.Background(), Call{Tool: "github_deployments", Args: map[string]string{"_service": "other", "repo": "evil/repo"}}, started); err == nil {
		t.Fatal("a service without a mapping used a repository")
	}
	if len(rec.paths) != 1 {
		t.Fatalf("%v", rec.paths)
	}
	if _, err := NewGitHub(srv.URL, "t", map[string]string{"web": "acme/web/../../x"}, nil); err == nil {
		t.Fatal("a bad repository mapping was accepted")
	}
}
