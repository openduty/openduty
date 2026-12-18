// Command openduty-probe runs one-off regional checks for a trusted coordinator.
package main

import (
	"context"
	"crypto/sha256"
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
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/openduty/openduty/internal/publicnet"
	"github.com/openduty/openduty/internal/version"
)

const timeout = 8 * time.Second

// Record and Resolver are only for the dns tool and only ever added: a request without them is the original
// address lookup through the machine's resolver, exactly as before. With either one the probe asks a named public
// recursive resolver for one record type (A when only the resolver is given, cloudflare when only the record is).
type job struct {
	destination string
	Site        string `json:"site"`
	Tool        string `json:"tool"`
	Record      string `json:"record,omitempty"`
	Resolver    string `json:"resolver,omitempty"`
}

type server struct {
	destinations map[string]string
	resolver     interface {
		LookupTXT(context.Context, string) ([]string, error)
		LookupHost(context.Context, string) ([]string, error)
	}
	location, token string
	run             func(context.Context, job) outcome
	limits
}

type limits struct {
	clients       map[string]int
	mu            sync.Mutex
	reset         time.Time
	active, total int
	targets       map[string]int
}

// Bound the number of keys as well as running checks. A busy location rejects
// work immediately so that the coordinator can return a partial result.
func (s *limits) acquire(host string) bool { return s.reserve(host, "", 1, 4) }
func (s *limits) reserve(host, client string, n, capacity int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if !now.Before(s.reset) {
		s.clients = make(map[string]int)
		s.targets = make(map[string]int)
		s.reset = now.Add(time.Minute)
		s.total = 0
	}
	if s.active+n > capacity || s.total+n > 60 || s.targets[host]+n > 10 || (client != "" && s.clients[client]+n > 15) {
		return false
	}
	s.total += n
	s.active += n
	s.targets[host] += n
	s.clients[client] += n
	return true
}
func (s *limits) release() { s.mu.Lock(); s.active--; s.mu.Unlock() }

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	send := func(code int, v any) { w.WriteHeader(code); _ = json.NewEncoder(w).Encode(v) }
	// Every refusal has a stable machine-readable code next to the sentence.
	fail := func(code int, msg string) { send(code, map[string]string{"error": msg, "code": errorCode(code)}) }
	if s.token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.token)) != 1 {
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
		tools := []string{"http", "tls", "dns"}
		if len(s.destinations) > 0 {
			tools = append(tools, "tcp", "icmp")
		}
		send(200, map[string]any{"location": s.location, "version": version.Version, "tools": tools, "features": features()})
	case "/v1/check":
		if r.Method != "POST" {
			fail(405, "POST required")
			return
		}
		var j job
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		dec.DisallowUnknownFields()
		if dec.Decode(&j) != nil || dec.Decode(&struct{}{}) != io.EOF {
			fail(400, "expected a JSON object with site, tool and, for dns, optionally record and resolver")
			return
		}
		if msg := j.problem(); msg != "" {
			fail(400, msg)
			return
		}
		key := j.Site
		if j.Tool == "tcp" || j.Tool == "icmp" {
			j.destination = s.destinations[j.Site]
			if !publicnet.IsPublic(net.ParseIP(j.destination)) || len(r.Header.Get("X-OpenDuty-Owner")) != 64 {
				fail(403, "verified destination required")
				return
			}
			key = j.destination
		}
		if !s.acquire(key) {
			fail(429, "location busy or quota reached")
			return
		}
		defer s.release()
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		if j.destination != "" {
			want := fmt.Sprintf("openduty-probe=%x", sha256.Sum256([]byte(j.Site+" "+j.destination+" "+r.Header.Get("X-OpenDuty-Owner"))))
			records, err := s.resolver.LookupTXT(ctx, "_openduty-probe."+j.Site+".")
			if err != nil || !slices.Contains(records, want) {
				fail(403, "verified destination required")
				return
			}
			ips, err := s.resolver.LookupHost(ctx, j.Site+".")
			if err != nil || !slices.Contains(ips, j.destination) {
				fail(403, "verified destination required")
				return
			}
		}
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var handler http.Handler
	if cfg := os.Getenv("OPENDUTY_PROBE_COORDINATOR"); cfg != "" {
		c, err := newCoordinator(cfg)
		if err != nil || token != "" {
			log.Fatal("invalid coordinator configuration or worker token set")
		}
		c.refresh(ctx)
		go c.poll(ctx)
		handler = c
	} else {
		if !locationID.MatchString(*location) || !validToken(token) {
			log.Fatal("set OPENDUTY_PROBE_LOCATION and a random OPENDUTY_PROBE_TOKEN (at least 32 characters)")
		}
		destinations := map[string]string{}
		if raw := os.Getenv("OPENDUTY_PROBE_DESTINATIONS"); raw != "" {
			if err := json.Unmarshal([]byte(raw), &destinations); err != nil {
				log.Fatal("invalid OPENDUTY_PROBE_DESTINATIONS")
			}
			for host, addr := range destinations {
				j := job{Site: host, Tool: "tcp"}
				ip := net.ParseIP(addr)
				if j.problem() != "" || j.Site != host || !publicnet.IsPublic(ip) || ip.String() != addr {
					log.Fatal("expected canonical public hostname and IP in OPENDUTY_PROBE_DESTINATIONS")
				}
			}
		}
		handler = &server{location: *location, token: token, run: measure, destinations: destinations, resolver: net.DefaultResolver}
	}
	srv := &http.Server{
		Addr: net.JoinHostPort("127.0.0.1", fmt.Sprint(*port)), Handler: handler,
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

func validToken(token string) bool { return len(token) >= 32 && !strings.ContainsAny(token, " \r\n\t") }
