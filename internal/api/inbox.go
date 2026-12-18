package api

import (
	"bytes"
	"crypto/hmac"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/openduty/openduty/internal/redact"
)

const (
	inboxPath     = "/api/v1/webhook-inboxes"
	inboxTTL      = 15 * time.Minute
	inboxCapacity = 128
	captureBytes  = 32 << 10
	captureCount  = 10
)

type webhookInbox struct {
	readHash, writeHash []byte
	expires             time.Time
	timer               *time.Timer
	limits              agentLimiter
	events              []capture
}

type capture struct {
	Received time.Time       `json:"received_at"`
	Body     json.RawMessage `json:"body"`
}

type inboxes struct {
	mu      sync.Mutex
	active  map[string]*webhookInbox
	creates agentLimiter
}

func (s *Server) inboxRoutes(mux *routeMux) {
	boxes := &inboxes{active: make(map[string]*webhookInbox)}
	for _, pattern := range []string{
		"POST " + inboxPath,
		"GET " + inboxPath + "/{id}",
		"DELETE " + inboxPath + "/{id}",
		"POST " + inboxPath + "/{id}/{write}",
		"OPTIONS " + inboxPath,
		"OPTIONS " + inboxPath + "/{id}",
		"OPTIONS " + inboxPath + "/{id}/{write}",
	} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE")
			switch {
			case r.Method == "OPTIONS":
				w.WriteHeader(204)
			case r.PathValue("id") == "":
				boxes.create(w, s, r)
			default:
				boxes.access(w, s, r)
			}
		})
	}
}

func (b *inboxes) create(w http.ResponseWriter, s *Server, r *http.Request) {
	now := s.now().UTC()
	if ok, _ := b.creates.allow("global", 120, now); !ok {
		httpErr(w, 429, "creation limit")
		return
	}
	if ok, _ := b.creates.allow("ip:"+string(hashToken(s.clientAddr(r))), 5, now); !ok {
		httpErr(w, 429, "creation limit")
		return
	}
	id, read, write := newToken(""), newToken("odread_"), newToken("odwrite_")
	box := &webhookInbox{readHash: hashToken(read), writeHash: hashToken(write), expires: now.Add(inboxTTL), events: []capture{}}
	b.mu.Lock()
	if len(b.active) >= inboxCapacity {
		b.mu.Unlock()
		httpErr(w, 429, "inbox capacity reached")
		return
	}
	b.active[id] = box
	box.timer = time.AfterFunc(inboxTTL, func() {
		b.mu.Lock()
		delete(b.active, id)
		b.mu.Unlock()
	})
	b.mu.Unlock()
	url := strings.TrimRight(s.BaseURL, "/") + inboxPath + "/" + id
	writeJSON(w, 201, map[string]any{"inbox_url": url, "capture_url": url + "/" + write, "read_token": read, "expires_at": box.expires})
}

func (b *inboxes) access(w http.ResponseWriter, s *Server, r *http.Request) {
	id := r.PathValue("id")
	b.mu.Lock()
	box := b.active[id]
	now := s.now().UTC()
	if box != nil && !now.Before(box.expires) {
		box.timer.Stop()
		delete(b.active, id)
		box = nil
	}
	writing := r.Method == "POST"
	if box == nil || (writing && !hmac.Equal(box.writeHash, hashToken(r.PathValue("write")))) ||
		(!writing && !hmac.Equal(box.readHash, hashToken(bearer(r)))) {
		b.mu.Unlock()
		httpErr(w, 404, "inbox unavailable")
		return
	}
	if r.Method == "DELETE" {
		box.timer.Stop()
		delete(b.active, id)
		b.mu.Unlock()
		w.WriteHeader(204)
		return
	}
	events := box.events
	b.mu.Unlock()
	if !writing {
		if ok, _ := box.limits.allow("poll", 60, now); !ok {
			httpErr(w, 429, "poll limit")
			return
		}
		writeJSON(w, 200, map[string]any{"expires_at": box.expires, "events": events})
		return
	}
	if ok, _ := box.limits.allow("capture", 20, now); !ok {
		httpErr(w, 429, "capture limit")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, min(s.maxBody(), captureBytes)))
	if _, large := err.(*http.MaxBytesError); large {
		httpErr(w, 413, "payload too large")
		return
	}
	var body map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err != nil || dec.Decode(&body) != nil || body == nil || dec.Decode(new(any)) != io.EOF {
		httpErr(w, 400, "expected JSON object")
		return
	}
	clean, err := json.Marshal(redact.Value(body))
	if err != nil || len(clean) > captureBytes {
		httpErr(w, 413, "payload too large")
		return
	}

	// A slow upload may outlive deletion or expiry.
	b.mu.Lock()
	now = s.now().UTC()
	if b.active[id] != box || !now.Before(box.expires) {
		b.mu.Unlock()
		httpErr(w, 404, "inbox unavailable")
		return
	}
	if len(box.events) >= captureCount {
		b.mu.Unlock()
		httpErr(w, 429, "inbox full")
		return
	}
	box.events = append(box.events, capture{Received: now, Body: clean})
	b.mu.Unlock()
	w.WriteHeader(204)
}
