package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMetricsRequireTheTokenWhenOneIsSet(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("gauges")) })
	get := func(h http.Handler, auth string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/metrics", nil)
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	open := metricsAuth("", next)
	if w := get(open, ""); w.Code != 200 || w.Body.String() != "gauges" {
		t.Errorf("with no token configured the endpoint is open: %d", w.Code)
	}
	locked := metricsAuth("s3cret-token", next)
	for _, auth := range []string{"", "Bearer nope", "s3cret-token", "Bearer s3cret-token ", "bearer s3cret-token"} {
		if w := get(locked, auth); w.Code != 401 || strings.Contains(w.Body.String(), "gauges") {
			t.Errorf("%q must be refused, got %d", auth, w.Code)
		}
	}
	if w := get(locked, "Bearer s3cret-token"); w.Code != 200 || w.Body.String() != "gauges" {
		t.Errorf("the right token must pass: %d", w.Code)
	}
}

func TestEnvHelpers(t *testing.T) {
	t.Setenv("OD_T_STR", "")
	if env("OD_T_STR", "fallback") != "fallback" {
		t.Error("an empty setting uses the default")
	}
	t.Setenv("OD_T_STR", "set")
	if env("OD_T_STR", "fallback") != "set" {
		t.Error("a set value wins")
	}
	for val, want := range map[string]time.Duration{"": time.Minute, "30s": 30 * time.Second, "2h": 2 * time.Hour, "junk": time.Minute, "-5s": time.Minute, "0s": time.Minute} {
		t.Setenv("OD_T_DUR", val)
		if got := envDuration("OD_T_DUR", time.Minute); got != want {
			t.Errorf("%q: got %v want %v", val, got, want)
		}
	}
}

func TestSplitListAcceptsCommasSpacesAndLines(t *testing.T) {
	for in, want := range map[string][]string{
		"a,b, c\nd\te": {"a", "b", "c", "d", "e"},
		"":             {},
		" , ,\n":       {},
		"single":       {"single"},
	} {
		got := splitList(in)
		if len(got) == 0 && len(want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestHealthProbeExitCodes(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	if probe(addr) != 0 {
		t.Error("a healthy server probes as 0")
	}
	_, port, _ := net.SplitHostPort(addr)
	if probe(":"+port) != 0 {
		t.Error("a bare :port listen address is probed on loopback")
	}
	status = http.StatusServiceUnavailable
	if probe(addr) != 1 {
		t.Error("an unhealthy server probes as 1")
	}
	srv.Close()
	if probe(addr) != 1 {
		t.Error("an unreachable server probes as 1")
	}
}
