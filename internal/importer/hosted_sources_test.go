package importer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const urKey = "u1234567-REDACTEDKEY"
const bsToken = "bs-token-do-not-leak"

// everything a plan or an error could say, to prove no secret is in it
var secrets = []string{urKey, bsToken, "pa55-w0rd", "hdr-secret", "TOKEN-DO-NOT-KEEP", "HEARTBEAT-SECRET-TOKEN"}

func noSecrets(t *testing.T, what, text string) {
	t.Helper()
	for _, s := range secrets {
		if strings.Contains(text, s) {
			t.Errorf("%s contains %q", what, s)
		}
	}
}

func TestUptimeRobotPagesNormalizeAndPlan(t *testing.T) {
	var mons []Monitor
	for _, f := range []string{"uptimerobot-page1.json", "uptimerobot-page2.json"} {
		src, err := ParseUptimeRobot(fixture(t, f), "main-account")
		if err != nil {
			t.Fatal(err)
		}
		if src.Complete { // each page alone holds 6 of 12 monitors
			t.Fatalf("%s: a single page was reported complete", f)
		}
		mons = append(mons, src.Monitors...)
	}
	if len(mons) != 12 {
		t.Fatal(len(mons))
	}
	accept := Options{Accept: map[string]bool{ApproxRedirectsUnknown: true, ApproxTimeoutDefault: true}}
	want := map[string]string{
		"801000001": StatusCreate, "801000002": StatusCreate,
		"801000003": StatusManual, // keyword match ignores case
		"801000004": StatusCreate, // custom tcp port, no timeout in the source: accepted
		"801000005": StatusManual, // service-specific port check
		"801000006": StatusCreate, // paused, created disabled
		"801000007": StatusManual, // credentials
		"801000008": StatusManual, // headers
		"801000009": StatusUnsupported,
		"801000010": StatusManual, // heartbeat
		"801000011": StatusManual, // custom status rules
		"801000012": StatusManual, // POST with a body
	}
	for _, m := range mons {
		it := Classify(m, accept)
		if it.Status != want[m.ObjectID] {
			t.Errorf("%s %q: %s want %s: %v", m.ObjectID, m.Name, it.Status, want[m.ObjectID], it.Reasons)
		}
		b, _ := json.Marshal(it)
		noSecrets(t, m.Name, string(b))
	}
	if it := Classify(mons[0], Options{}); it.Status != StatusManual {
		t.Fatalf("an unknown redirect setting was imported without being accepted: %+v", it)
	}
	if m := mons[5]; !m.Paused || m.SourceStatus != "paused" {
		t.Fatalf("%+v", m)
	}
	if it := Classify(mons[2], accept); !strings.Contains(strings.Join(it.Reasons, ""), "ignores case") || !it.Monitor.KeywordNot {
		t.Fatalf("%+v", it)
	}
}

func TestUptimeRobotAPIErrorsNeverEchoTheKey(t *testing.T) {
	_, err := ParseUptimeRobot(fixture(t, "uptimerobot-bad-key.json"), "main")
	if !errors.Is(err, ErrPermission) {
		t.Fatalf("%v", err)
	}
	noSecrets(t, "error", err.Error())
	if _, err := ParseUptimeRobot([]byte(`{"stat":"ok","monitors":[]}`), " "); err == nil {
		t.Fatal("no account name")
	}
}

func urServer(t *testing.T, handler func(n int, offset string, w http.ResponseWriter)) *httptest.Server {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || strings.Contains(r.URL.String(), urKey) {
			t.Errorf("the key or a query string is in the address: %s", r.URL)
		}
		if r.Method != "POST" {
			t.Errorf("method %s", r.Method)
		}
		_ = r.ParseForm()
		if r.PostForm.Get("api_key") != urKey || r.PostForm.Get("logs") != "0" {
			t.Errorf("form %v", r.PostForm)
		}
		handler(int(n.Add(1)), r.PostForm.Get("offset"), w)
	}))
	old := UptimeRobotBase
	UptimeRobotBase = srv.URL
	t.Cleanup(func() { srv.Close(); UptimeRobotBase = old })
	return srv
}

func TestCollectUptimeRobotReadsEveryPage(t *testing.T) {
	urServer(t, func(_ int, offset string, w http.ResponseWriter) {
		name := map[string]string{"0": "uptimerobot-page1.json", "6": "uptimerobot-page2.json"}[offset]
		if name == "" {
			t.Errorf("unexpected offset %s", offset)
		}
		_, _ = w.Write(fixture(t, name))
	})
	src, err := CollectUptimeRobot(context.Background(), http.DefaultClient, urKey, "main")
	if err != nil || !src.Complete || len(src.Monitors) != 12 || src.Provider != ProviderUptimeRobot {
		t.Fatalf("%+v %v", src, err)
	}
}

func TestCollectUptimeRobotFailuresAreNamedAndKeepApplyBlocked(t *testing.T) {
	for name, tc := range map[string]struct {
		handler func(int, string, http.ResponseWriter)
		check   func(error) bool
	}{
		"rate limited": {func(_ int, _ string, w http.ResponseWriter) { w.WriteHeader(429) }, func(e error) bool { return errors.Is(e, ErrRateLimited) }},
		"forbidden":    {func(_ int, _ string, w http.ResponseWriter) { w.WriteHeader(403) }, func(e error) bool { return errors.Is(e, ErrPermission) }},
		"bad key":      {func(_ int, _ string, w http.ResponseWriter) { _, _ = w.Write(fixture(t, "uptimerobot-bad-key.json")) }, func(e error) bool { return errors.Is(e, ErrPermission) }},
		"server error": {func(_ int, _ string, w http.ResponseWriter) { w.WriteHeader(502) }, func(e error) bool { return strings.Contains(e.Error(), "HTTP 502") }},
		"second page fails": {func(n int, _ string, w http.ResponseWriter) {
			if n == 1 {
				_, _ = w.Write(fixture(t, "uptimerobot-page1.json"))
				return
			}
			w.WriteHeader(429)
		}, func(e error) bool { return errors.Is(e, ErrRateLimited) }},
		"interrupted": {func(n int, _ string, w http.ResponseWriter) {
			if n == 1 {
				_, _ = w.Write(fixture(t, "uptimerobot-page1.json"))
				return
			}
			w.Header().Set("Content-Length", "5000")
			_, _ = w.Write([]byte(`{"stat":"ok"`))
		}, func(e error) bool { return strings.Contains(e.Error(), "interrupted") }},
		"empty page": {func(n int, _ string, w http.ResponseWriter) {
			if n == 1 {
				_, _ = w.Write(fixture(t, "uptimerobot-page1.json"))
				return
			}
			_, _ = w.Write([]byte(`{"stat":"ok","pagination":{"total":12},"monitors":[]}`))
		}, func(e error) bool { return strings.Contains(e.Error(), "came back empty") }},
	} {
		urServer(t, tc.handler)
		src, err := CollectUptimeRobot(context.Background(), http.DefaultClient, urKey, "main")
		if err == nil || !tc.check(err) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if src == nil || src.Complete {
			t.Errorf("%s: a failed read reported complete", name)
		}
		noSecrets(t, name, err.Error())
		UptimeRobotBase = "unset"
	}
}

func TestBetterStackMonitorsAndHeartbeatsNormalizeAndPlan(t *testing.T) {
	var mons []Monitor
	for _, f := range []string{"betterstack-monitors-page1.json", "betterstack-monitors-page2.json", "betterstack-heartbeats.json"} {
		src, err := ParseBetterStack(fixture(t, f), "acme")
		if err != nil {
			t.Fatal(err)
		}
		if wantComplete := f != "betterstack-monitors-page1.json"; src.Complete != wantComplete {
			t.Fatalf("%s: complete=%v", f, src.Complete)
		}
		mons = append(mons, src.Monitors...)
	}
	if len(mons) != 10 {
		t.Fatal(len(mons))
	}
	accept := Options{Accept: map[string]bool{ApproxStatus2xx: true, ApproxTimeoutDefault: true}}
	want := map[string]string{
		"900001": StatusCreate,      // status: 200-299 accepted
		"900002": StatusCreate,      // explicit 200, 204
		"900003": StatusManual,      // keyword monitor: accepted status codes not in the API
		"900004": StatusCreate,      // tcp
		"900005": StatusUnsupported, // ping
		"900006": StatusCreate,      // paused
		"900007": StatusManual,      // auth and headers
		"900008": StatusCreate,      // no redirects, TLS not verified
		"900009": StatusManual,      // POST with a body
		"700001": StatusManual,      // heartbeat
	}
	for _, m := range mons {
		it := Classify(m, accept)
		if it.Status != want[m.ObjectID] {
			t.Errorf("%s %q: %s want %s: %v", m.ObjectID, m.Name, it.Status, want[m.ObjectID], it.Reasons)
		}
		b, _ := json.Marshal(it)
		noSecrets(t, m.Name, string(b))
	}
	by := map[string]Monitor{}
	for _, m := range mons {
		by[m.ObjectID] = m
	}
	if m := by["900008"]; m.Redirects == nil || *m.Redirects != 0 || !m.IgnoreTLS || m.Team != "Platform" {
		t.Fatalf("%+v", m)
	}
	if it := Classify(by["900008"], accept); it.Check.Config["follow_redirects"] != false || it.Check.Config["insecure_skip_verify"] != true {
		t.Fatalf("%+v", it.Check)
	}
	if hb := by["700001"]; hb.Kind != "heartbeat" || hb.Interval != 24*time.Hour || hb.Grace != 5*time.Minute || hb.Target != "" {
		t.Fatalf("%+v", hb)
	}
	if m := by["900004"]; m.Target != "db.example.com:5432" || m.Timeout != 0 {
		t.Fatalf("%+v", m) // a tcp timeout is not taken: its unit differs between monitor types
	}
}

func bsServer(t *testing.T, handler func(r *http.Request, w http.ResponseWriter)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+bsToken || r.Method != "GET" || strings.Contains(r.URL.String(), bsToken) {
			t.Errorf("bad request %s %s %s", r.Method, r.URL, r.Header.Get("Authorization"))
		}
		handler(r, w)
	}))
	old := BetterStackBase
	BetterStackBase = srv.URL
	t.Cleanup(func() { srv.Close(); BetterStackBase = old })
	return srv
}

func TestCollectBetterStackFollowsNextLinksAndReadsHeartbeats(t *testing.T) {
	var srv *httptest.Server
	srv = bsServer(t, func(r *http.Request, w http.ResponseWriter) {
		switch {
		case r.URL.Path == "/api/v2/monitors" && r.URL.Query().Get("page") == "":
			b := strings.ReplaceAll(string(fixture(t, "betterstack-monitors-page1.json")), "https://uptime.betterstack.com", srv.URL)
			_, _ = io.WriteString(w, b)
		case r.URL.Path == "/api/v2/monitors" && r.URL.Query().Get("page") == "2":
			_, _ = w.Write(fixture(t, "betterstack-monitors-page2.json"))
		case r.URL.Path == "/api/v2/heartbeats":
			_, _ = w.Write(fixture(t, "betterstack-heartbeats.json"))
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	})
	src, err := CollectBetterStack(context.Background(), http.DefaultClient, bsToken, "acme")
	if err != nil || !src.Complete || len(src.Monitors) != 10 {
		t.Fatalf("%+v %v", src, err)
	}
}

func TestCollectBetterStackRefusesToSendTheTokenElsewhere(t *testing.T) {
	var other atomic.Int32
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { other.Add(1) }))
	defer evil.Close()
	bsServer(t, func(r *http.Request, w http.ResponseWriter) {
		_, _ = io.WriteString(w, `{"data":[],"pagination":{"next":"`+evil.URL+`/steal"}}`)
	})
	src, err := CollectBetterStack(context.Background(), http.DefaultClient, bsToken, "acme")
	if err == nil || !strings.Contains(err.Error(), "another host") || src.Complete || other.Load() != 0 {
		t.Fatalf("%v complete=%v requests=%d", err, src.Complete, other.Load())
	}
}

func TestCollectBetterStackFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		handler func(*http.Request, http.ResponseWriter)
		check   func(error) bool
	}{
		"unauthorized": {func(_ *http.Request, w http.ResponseWriter) { w.WriteHeader(401) }, func(e error) bool { return errors.Is(e, ErrPermission) }},
		"rate limited": {func(_ *http.Request, w http.ResponseWriter) { w.WriteHeader(429) }, func(e error) bool { return errors.Is(e, ErrRateLimited) }},
		"not json":     {func(_ *http.Request, w http.ResponseWriter) { _, _ = io.WriteString(w, "<html>") }, func(e error) bool { return strings.Contains(e.Error(), "not JSON") }},
		"interrupted": {func(_ *http.Request, w http.ResponseWriter) {
			w.Header().Set("Content-Length", "5000")
			_, _ = w.Write([]byte(`{"data":[`))
		}, func(e error) bool { return strings.Contains(e.Error(), "interrupted") }},
	} {
		bsServer(t, tc.handler)
		src, err := CollectBetterStack(context.Background(), http.DefaultClient, bsToken, "acme")
		if err == nil || !tc.check(err) || src.Complete {
			t.Errorf("%s: %v", name, err)
			continue
		}
		noSecrets(t, name, err.Error())
	}
	// A transport failure names the operation and the cause, not the request address with its query string.
	BetterStackBase = "http://127.0.0.1:1"
	_, err := CollectBetterStack(context.Background(), http.DefaultClient, bsToken, "acme")
	if err == nil || strings.Contains(err.Error(), "http://") || strings.Contains(err.Error(), bsToken) {
		t.Fatalf("%v", err)
	}
	if _, err := url.Parse(BetterStackBase); err != nil {
		t.Fatal(err)
	}
}

func TestSavedPagesAreMergedAndOnlyWholeSetsAreComplete(t *testing.T) {
	ur := func(names ...string) *Source {
		var parts []*Source
		for _, n := range names {
			s, err := ParseUptimeRobot(fixture(t, n), "main")
			if err != nil {
				t.Fatal(err)
			}
			parts = append(parts, s)
		}
		m, err := MergeSources(parts...)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := ur("uptimerobot-page1.json", "uptimerobot-page2.json"); !m.Complete || len(m.Monitors) != 12 {
		t.Fatalf("%+v", m)
	}
	if m := ur("uptimerobot-page1.json"); m.Complete || !strings.Contains(strings.Join(m.Warnings, " "), "12 monitors and 6 were read") {
		t.Fatalf("%+v", m)
	}
	if m := ur("uptimerobot-page1.json", "uptimerobot-page1.json"); m.Complete {
		t.Fatal("a page read twice made an incomplete set look complete")
	}
	bs := func(names ...string) *Source {
		var parts []*Source
		for _, n := range names {
			s, err := ParseBetterStack(fixture(t, n), "acme")
			if err != nil {
				t.Fatal(err)
			}
			parts = append(parts, s)
		}
		m, err := MergeSources(parts...)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := bs("betterstack-monitors-page1.json", "betterstack-monitors-page2.json", "betterstack-heartbeats.json"); !m.Complete || len(m.Monitors) != 10 {
		t.Fatalf("%+v", m)
	}
	if m := bs("betterstack-monitors-page1.json", "betterstack-heartbeats.json"); m.Complete || !strings.Contains(strings.Join(m.Warnings, " "), "monitors pages are not a whole set") {
		t.Fatalf("a missing page went unnoticed: %+v", m)
	}
	if m := bs("betterstack-monitors-page2.json"); !m.Complete {
		t.Fatal("a single last page is a whole set")
	}
	a, _ := ParseBetterStack(fixture(t, "betterstack-monitors-page2.json"), "acme")
	b, _ := ParseBetterStack(fixture(t, "betterstack-monitors-page2.json"), "other")
	if _, err := MergeSources(a, b); err == nil {
		t.Fatal("two accounts were merged")
	}
	if _, err := MergeSources(); err == nil {
		t.Fatal("nothing")
	}
}

func FuzzParseHostedPages(f *testing.F) {
	for _, n := range []string{"uptimerobot-page1.json", "uptimerobot-bad-key.json", "betterstack-monitors-page1.json", "betterstack-heartbeats.json"} {
		b, _ := os.ReadFile("testdata/" + n)
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, parse := range []func([]byte, string) (*Source, error){ParseUptimeRobot, ParseBetterStack} {
			src, err := parse(b, "acct")
			if err != nil {
				continue
			}
			for _, m := range src.Monitors {
				it := Classify(m, Options{})
				if _, err := json.Marshal(it); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
}
