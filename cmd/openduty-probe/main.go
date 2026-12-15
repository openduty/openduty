// Command openduty-probe runs one-off regional checks for a trusted coordinator.
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/openduty/openduty/internal/version"
)

const timeout = 8 * time.Second

type job struct {
	Site string `json:"site"`
	Tool string `json:"tool"`
}

type server struct {
	location, token string
	run             func(context.Context, job) outcome
	mu              sync.Mutex
	reset           time.Time
	active, total   int
	targets         map[string]int
}

// Bound the number of keys as well as running checks. A busy location rejects
// work immediately so that the coordinator can return a partial result.
func (s *server) acquire(host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if !now.Before(s.reset) {
		s.targets = make(map[string]int)
		s.reset = now.Add(time.Minute)
		s.total = 0
	}
	if s.active >= 4 || s.total >= 60 || s.targets[host] >= 10 {
		return false
	}
	s.total++
	s.active++
	s.targets[host]++
	return true
}
func (s *server) release() { s.mu.Lock(); s.active--; s.mu.Unlock() }

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	send := func(code int, v any) { w.WriteHeader(code); _ = json.NewEncoder(w).Encode(v) }
	fail := func(code int, msg string) { send(code, map[string]string{"error": msg}) }
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.token)) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(401, "unauthorized")
		return
	}
	switch r.URL.Path {
	case "/healthz":
		if r.Method != "GET" {
			fail(405, "GET required")
			return
		}
		send(200, map[string]any{"location": s.location, "version": version.Version, "tools": []string{"http", "tls", "dns"}})
	case "/v1/check":
		if r.Method != "POST" {
			fail(405, "POST required")
			return
		}
		var j job
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		dec.DisallowUnknownFields()
		if dec.Decode(&j) != nil || dec.Decode(&struct{}{}) != io.EOF || !j.normalize() {
			fail(400, "expected a public domain and tool http, tls or dns")
			return
		}
		if !s.acquire(j.Site) {
			fail(429, "location busy or quota reached")
			return
		}
		defer s.release()
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		started := time.Now().UTC()
		result := s.run(ctx, j)
		send(200, struct {
			Location string    `json:"location"`
			Started  time.Time `json:"started_at"`
			job
			outcome
		}{s.location, started, j, result})
	default:
		fail(404, "unknown route")
	}
}

var locationID = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,62}$")

func main() {
	show := flag.Bool("version", false, "print version and exit")
	port := flag.Int("port", 9187, "loopback HTTP port")
	location := flag.String("location", os.Getenv("OPENDUTY_PROBE_LOCATION"), "stable location ID")
	flag.Parse()
	if *show {
		fmt.Println(version.Version)
		return
	}
	token := os.Getenv("OPENDUTY_PROBE_TOKEN")
	if !locationID.MatchString(*location) || len(token) < 32 || strings.ContainsAny(token, " \r\n\t") {
		log.Fatal("set OPENDUTY_PROBE_LOCATION and a random OPENDUTY_PROBE_TOKEN (at least 32 characters)")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{
		Addr: net.JoinHostPort("127.0.0.1", fmt.Sprint(*port)), Handler: &server{location: *location, token: token, run: measure},
		ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 4 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192,
	}
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		grace, cancel := context.WithTimeout(context.Background(), timeout+time.Second)
		defer cancel()
		if err := srv.Shutdown(grace); err != nil {
			log.Print(err)
		}
		close(done)
	}()
	log.Printf("openduty-probe %s location=%s listen=%s", version.Version, *location, srv.Addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-done
}
