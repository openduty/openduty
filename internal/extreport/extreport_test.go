package extreport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTheReporterRetriesTransientFailuresAndStopsOnARefusal(t *testing.T) {
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch atomic.AddInt32(&n, 1) {
		case 1:
			w.WriteHeader(503)
		case 2:
			w.WriteHeader(429)
		default:
			w.WriteHeader(200)
		}
	}))
	defer srv.Close()
	rep := &Reporter{Server: srv.URL, Backoff: time.Millisecond}
	if err := rep.Report(context.Background(), "c1", "t", map[string]any{"status": "ok"}); err != nil || n != 3 {
		t.Fatalf("%v after %d", err, n)
	}
	refuse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "invalid token", 401) }))
	defer refuse.Close()
	n = 0
	rep = &Reporter{Server: refuse.URL, Backoff: time.Millisecond}
	err := rep.Report(context.Background(), "c1", "t", map[string]any{"status": "ok"})
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "invalid token") {
		t.Fatal(err)
	}
}
