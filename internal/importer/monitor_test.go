package importer

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func httpMon() Monitor {
	zero := 10
	return Monitor{Provider: ProviderUptimeKuma, Instance: "kuma.example.org", ObjectID: "7", Name: "Shop", Kind: "http",
		Target: "https://shop.example.com/health", Interval: time.Minute, Timeout: 20 * time.Second,
		Statuses: []StatusRange{{200, 399}}, Redirects: &zero}
}

func reasons(it Item) string { return strings.Join(it.Reasons, " | ") }

func TestAPlainHTTPMonitorIsCreatedExactly(t *testing.T) {
	it := Classify(httpMon(), Options{})
	if it.Status != StatusCreate || it.Check == nil || len(it.Reasons) != 0 {
		t.Fatalf("%+v", it)
	}
	c := it.Check
	if c.Kind != "http" || c.Target != "https://shop.example.com/health" || c.IntervalSeconds != 60 || c.TimeoutSeconds != 20 || len(c.Config) != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestExplicitStatusListsAreExactAndRangesAreNeverWidened(t *testing.T) {
	m := httpMon()
	m.Statuses = []StatusRange{{200, 200}, {204, 204}, {301, 302}}
	it := Classify(m, Options{})
	got := fmt.Sprint(it.Check.Config["expect_status"])
	if it.Status != StatusCreate || got != "[200 204 301 302]" {
		t.Fatalf("%+v %s", it, got)
	}
	// 20 codes fit, 21 do not.
	m.Statuses = []StatusRange{{200, 219}}
	if it := Classify(m, Options{}); it.Status != StatusCreate || len(it.Check.Config["expect_status"].([]any)) != 20 {
		t.Fatalf("%+v", it)
	}
	m.Statuses = []StatusRange{{200, 220}}
	if it := Classify(m, Options{}); it.Status != StatusManual || !strings.Contains(reasons(it), "cannot be expressed exactly") || it.Check != nil {
		t.Fatalf("%+v", it)
	}
	// Overlapping and adjacent ranges are merged, so 200-299 given as two halves is the same as one.
	m.Statuses = []StatusRange{{250, 299}, {200, 260}}
	it = Classify(m, Options{})
	if it.Status != StatusManual || len(it.Approximations) != 1 || it.Approximations[0] != ApproxStatus2xx {
		t.Fatalf("%+v", it)
	}
	// Nothing said about status codes: nothing is guessed.
	m.Statuses = nil
	if it := Classify(m, Options{}); it.Status != StatusManual || !strings.Contains(reasons(it), "did not say which status codes") {
		t.Fatalf("%+v", it)
	}
}

func TestAnApproximationNeedsAcceptingByName(t *testing.T) {
	m := httpMon()
	m.Statuses = []StatusRange{{200, 299}}
	it := Classify(m, Options{})
	if it.Status != StatusManual || !strings.Contains(reasons(it), ApproxStatus2xx) {
		t.Fatalf("%+v", it)
	}
	if it := Classify(m, Options{Accept: map[string]bool{ApproxTimeoutDefault: true}}); it.Status != StatusManual {
		t.Fatalf("accepting a different code was enough: %+v", it)
	}
	it = Classify(m, Options{Accept: map[string]bool{ApproxStatus2xx: true}})
	if it.Status != StatusCreate || len(it.Approximations) != 1 || it.Check.Config["expect_status"] != nil {
		t.Fatalf("%+v", it)
	}
	// A missing redirect setting and a missing timeout are approximations too.
	m = httpMon()
	m.Redirects, m.Timeout = nil, 0
	it = Classify(m, Options{})
	if it.Status != StatusManual || len(it.Approximations) != 2 {
		t.Fatalf("%+v", it)
	}
	it = Classify(m, Options{Accept: map[string]bool{ApproxRedirectsUnknown: true, ApproxTimeoutDefault: true}})
	if it.Status != StatusCreate || it.Check.TimeoutSeconds != 10 {
		t.Fatalf("%+v", it)
	}
}

func TestIntervalsAndTimeoutsAreNeverRounded(t *testing.T) {
	for name, tc := range map[string]struct {
		interval, timeout time.Duration
		want              string
	}{
		"fractional interval": {1500 * time.Millisecond, 0, "whole number of seconds"},
		"too short":           {5 * time.Second, 2 * time.Second, "shorter than the 10 seconds"},
		"too long":            {25 * time.Hour, 10 * time.Second, "longer than the 24 hours"},
		"none":                {0, 10 * time.Second, "did not give an interval"},
		"timeout >= interval": {30 * time.Second, 30 * time.Second, "not shorter than the interval"},
		"timeout too long":    {5 * time.Minute, 90 * time.Second, "outside the 1 to 60 seconds"},
		"fractional timeout":  {time.Minute, 2500 * time.Millisecond, "whole number of seconds"},
	} {
		m := httpMon()
		m.Interval, m.Timeout = tc.interval, tc.timeout
		it := Classify(m, Options{})
		if it.Status != StatusManual || !strings.Contains(reasons(it), tc.want) || it.Check != nil {
			t.Errorf("%s: %+v", name, it)
		}
	}
	m := httpMon()
	m.Interval, m.Timeout = 10*time.Second, 9*time.Second
	if it := Classify(m, Options{}); it.Status != StatusCreate || it.Check.IntervalSeconds != 10 || it.Check.TimeoutSeconds != 9 {
		t.Fatalf("%+v", it)
	}
}

func TestCredentialsAndUnsupportedFeaturesNeedManualWorkAndNeverLeak(t *testing.T) {
	for name, mod := range map[string]func(*Monitor){
		"user in url":   func(m *Monitor) { m.Target = "https://admin:hunter2@shop.example.com/" },
		"token in url":  func(m *Monitor) { m.Target = "https://shop.example.com/health?api_key=s3cr3t&x=1" },
		"auth":          func(m *Monitor) { m.HasAuth = true },
		"headers":       func(m *Monitor) { m.HasHeaders = true },
		"body":          func(m *Monitor) { m.HasBody = true },
		"post":          func(m *Monitor) { m.Method = "POST" },
		"case folding":  func(m *Monitor) { m.Keyword, m.CaseFold = "ok", true },
		"source extras": func(m *Monitor) { m.Unsupported = []string{"upside-down mode"} },
	} {
		m := httpMon()
		mod(&m)
		it := Classify(m, Options{Accept: map[string]bool{ApproxStatus2xx: true, ApproxPrivateTarget: true, ApproxTimeoutDefault: true, ApproxRedirectsUnknown: true}})
		if it.Status != StatusManual || it.Check != nil || len(it.Reasons) == 0 {
			t.Errorf("%s: %+v", name, it)
		}
		for _, r := range it.Reasons {
			if strings.Contains(r, "hunter2") || strings.Contains(r, "s3cr3t") {
				t.Errorf("%s: a secret is in the reason %q", name, r)
			}
		}
	}
	if got := httpMonWith("https://u:p4ss@h.example.com/x?token=abc&n=1").Redacted(); strings.Contains(got, "p4ss") || strings.Contains(got, "abc") || !strings.Contains(got, "n=1") {
		t.Fatalf("redacted: %s", got)
	}
}

func httpMonWith(target string) Monitor { m := httpMon(); m.Target = target; return m }

func TestPrivateTargetsNeedAcceptanceAndUnsupportedTypesAreNamed(t *testing.T) {
	for _, target := range []string{"http://10.0.0.5/", "http://localhost:8080/", "https://db.internal/ready", "http://intranet/"} {
		it := Classify(httpMonWith(target), Options{})
		if it.Status != StatusManual || len(it.Approximations) != 1 || it.Approximations[0] != ApproxPrivateTarget {
			t.Errorf("%s: %+v", target, it)
		}
		if it := Classify(httpMonWith(target), Options{Accept: map[string]bool{ApproxPrivateTarget: true}}); it.Status != StatusCreate {
			t.Errorf("%s accepted: %+v", target, it)
		}
	}
	priv := Monitor{Provider: ProviderUptimeKuma, ObjectID: "4", Name: "cache", Kind: "tcp", Target: "10.1.2.3:6379", Interval: time.Minute, Timeout: 10 * time.Second}
	if it := Classify(priv, Options{}); it.Status != StatusManual || it.Approximations[0] != ApproxPrivateTarget {
		t.Fatalf("%+v", it)
	}
	if it := Classify(priv, Options{Accept: map[string]bool{ApproxPrivateTarget: true}}); it.Status != StatusCreate {
		t.Fatalf("%+v", it)
	}
	tcp := Monitor{Provider: ProviderUptimeKuma, ObjectID: "3", Name: "db", Kind: "tcp", Target: "db.example.com:5432", Interval: time.Minute, Timeout: 10 * time.Second}
	if it := Classify(tcp, Options{}); it.Status != StatusCreate || it.Check.Target != "db.example.com:5432" || it.Check.Kind != "tcp" {
		t.Fatalf("%+v", it)
	}
	tcp.Target = "db.example.com"
	if it := Classify(tcp, Options{}); it.Status != StatusManual || !strings.Contains(reasons(it), "not host:port") {
		t.Fatalf("%+v", it)
	}
	for _, kind := range []string{"ping", "dns", "docker", "keyword-with-json", ""} {
		m := httpMon()
		m.Kind = kind
		if it := Classify(m, Options{}); it.Status != StatusUnsupported || it.Check != nil || !strings.Contains(reasons(it), "not imported yet") {
			t.Errorf("%q: %+v", kind, it)
		}
	}
	hb := httpMon()
	hb.Kind = "heartbeat"
	if it := Classify(hb, Options{}); it.Status != StatusManual || it.Check != nil || !strings.Contains(reasons(it), "cannot be created disabled") {
		t.Fatalf("%+v", it)
	}
	m := httpMon()
	m.Name = " "
	if it := Classify(m, Options{}); it.Status != StatusUnsupported {
		t.Fatalf("%+v", it)
	}
}

func TestKeywordsRedirectsAndTLSMapExactly(t *testing.T) {
	m := httpMon()
	m.Keyword, m.IgnoreTLS = "All systems", true
	zero := 0
	m.Redirects = &zero
	it := Classify(m, Options{})
	if it.Status != StatusCreate || it.Check.Config["keyword"] != "All systems" || it.Check.Config["insecure_skip_verify"] != true || it.Check.Config["follow_redirects"] != false {
		t.Fatalf("%+v", it)
	}
	m.KeywordNot = true
	it = Classify(m, Options{})
	if it.Check.Config["keyword_absent"] != "All systems" || it.Check.Config["keyword"] != nil {
		t.Fatalf("%+v", it)
	}
}

func TestParseStatusRanges(t *testing.T) {
	got, err := ParseStatusRanges([]string{"200-299", "301, 404", " "})
	if err != nil || fmt.Sprint(got) != "[{200 299} {301 301} {404 404}]" {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"abc", "99", "600", "300-200", "200-", "-5", "200abc", "2xx"} {
		if _, err := ParseStatusRanges([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
