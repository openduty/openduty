package relay

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"sync"
	"time"
)

// Payload is everything the relay will ever send to a phone.
type Payload struct {
	Title      string `json:"title"` // always the constant Title
	Urgency    string `json:"urgency"`
	IncidentID string `json:"incident_id"`
}

// Title is the only text the relay sends. The app fetches the details from the
// user's own instance with its own credentials.
const Title = "OpenDuty alert"

// ErrTokenInvalid is returned by a Sender when the platform says the device
// token is no longer valid; the relay then forgets the device.
var ErrTokenInvalid = errors.New("relay: device token invalid")

// Sender delivers one payload to one device.
type Sender interface {
	Send(ctx context.Context, platform, token string, p Payload) error
}

// Server is the relay HTTP API.
type Server struct {
	Store  Store
	Sender Sender
	Now    func() time.Time

	// Per-instance and per-device rate limits (requests per second, burst).
	InstanceRate, DeviceRate   float64
	InstanceBurst, DeviceBurst float64
	RegisterRate               float64 // unauthenticated registrations per second, global
	MaxDevicesPerInstance      int

	once      sync.Once
	instLimit *limiter
	devLimit  *limiter
	regLimit  *limiter
	seenMu    sync.Mutex
	seen      map[string]time.Time
}

var (
	reUUID   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	reInstID = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
)

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) init() {
	s.once.Do(func() {
		def := func(v, d float64) float64 {
			if v > 0 {
				return v
			}
			return d
		}
		s.instLimit = newLimiter(def(s.InstanceRate, 10), def(s.InstanceBurst, 50), s.now)
		s.devLimit = newLimiter(def(s.DeviceRate, 0.1), def(s.DeviceBurst, 5), s.now)
		s.regLimit = newLimiter(def(s.RegisterRate, 1), 10, s.now)
		s.seen = map[string]time.Time{}
		if s.MaxDevicesPerInstance <= 0 {
			s.MaxDevicesPerInstance = 1000
		}
	})
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	s.init()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/instances", s.registerInstance)
	mux.HandleFunc("POST /v1/devices", s.signed(s.addDevice))
	mux.HandleFunc("DELETE /v1/devices/{handle}", s.signed(s.removeDevice))
	mux.HandleFunc("POST /v1/push", s.signed(s.push))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	return mux
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	reply(w, code, map[string]string{"error": msg})
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<10))
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "body too large")
		return nil, false
	}
	return b, true
}

// registerInstance accepts a signature made by the very key being registered:
// proof of possession. It stores only the opaque id, public key and org id.
func (s *Server) registerInstance(w http.ResponseWriter, r *http.Request) {
	if !s.regLimit.allow("global") {
		fail(w, http.StatusTooManyRequests, "slow down")
		return
	}
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var in struct {
		InstanceID string `json:"instance_id"`
		PublicKey  string `json:"public_key"`
		OrgID      string `json:"org_id"`
	}
	if json.Unmarshal(body, &in) != nil || !reInstID.MatchString(in.InstanceID) || !reUUID.MatchString(in.OrgID) {
		fail(w, http.StatusBadRequest, "instance_id, public_key and org_id are required")
		return
	}
	pub, err := base64.StdEncoding.DecodeString(in.PublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		fail(w, http.StatusBadRequest, "public_key must be a base64 Ed25519 key")
		return
	}
	if r.Header.Get(HeaderInstance) != in.InstanceID {
		fail(w, http.StatusUnauthorized, "bad signature")
		return
	}
	if _, err := VerifyRequest(r, pub, body, s.now()); err != nil {
		fail(w, http.StatusUnauthorized, "bad signature")
		return
	}
	switch err := s.Store.PutInstance(Instance{ID: in.InstanceID, PublicKey: pub, OrgID: in.OrgID}); {
	case errors.Is(err, ErrConflict):
		fail(w, http.StatusConflict, "instance id already registered with a different key")
	case err != nil:
		fail(w, http.StatusInternalServerError, "internal error")
	default:
		reply(w, http.StatusCreated, map[string]string{"instance_id": in.InstanceID})
	}
}

type signedHandler func(w http.ResponseWriter, r *http.Request, inst Instance, body []byte)

// signed authenticates by instance signature, rejects replays, and applies the
// per-instance rate limit before doing any work.
func (s *Server) signed(h signedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, ok := readBody(w, r)
		if !ok {
			return
		}
		inst, err := s.Store.Instance(r.Header.Get(HeaderInstance))
		if err != nil {
			fail(w, http.StatusUnauthorized, "bad signature") // same answer for unknown instance and bad signature
			return
		}
		sig, err := VerifyRequest(r, inst.PublicKey, body, s.now())
		if err != nil || s.replayed(sig) {
			fail(w, http.StatusUnauthorized, "bad signature")
			return
		}
		if !s.instLimit.allow(inst.ID) {
			w.Header().Set("Retry-After", "1")
			fail(w, http.StatusTooManyRequests, "instance rate limit")
			return
		}
		h(w, r, inst, body)
	}
}

// replayed remembers signatures for the whole acceptance window.
func (s *Server) replayed(sig string) bool {
	s.seenMu.Lock()
	defer s.seenMu.Unlock()
	now := s.now()
	if len(s.seen) > 10000 {
		for k, t := range s.seen {
			if now.Sub(t) > 2*MaxSkew {
				delete(s.seen, k)
			}
		}
	}
	if _, dup := s.seen[sig]; dup {
		return true
	}
	s.seen[sig] = now
	return false
}

func newHandle() string {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) addDevice(w http.ResponseWriter, _ *http.Request, inst Instance, body []byte) {
	var in struct{ Platform, Token string }
	if json.Unmarshal(body, &in) != nil || (in.Platform != "apns" && in.Platform != "fcm") || len(in.Token) < 8 || len(in.Token) > 4096 {
		fail(w, http.StatusBadRequest, "platform (apns|fcm) and token are required")
		return
	}
	if s.Store.CountDevices(inst.ID) >= s.MaxDevicesPerInstance {
		fail(w, http.StatusForbidden, "device limit reached for this instance")
		return
	}
	d := Device{Handle: newHandle(), InstanceID: inst.ID, Platform: in.Platform, Token: in.Token}
	if err := s.Store.PutDevice(d); err != nil {
		fail(w, http.StatusInternalServerError, "internal error")
		return
	}
	reply(w, http.StatusCreated, map[string]string{"handle": d.Handle})
}

func (s *Server) removeDevice(w http.ResponseWriter, r *http.Request, inst Instance, _ []byte) {
	if err := s.Store.DeleteDevice(inst.ID, r.PathValue("handle")); err != nil {
		fail(w, http.StatusNotFound, "unknown device")
		return
	}
	reply(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) push(w http.ResponseWriter, r *http.Request, inst Instance, body []byte) {
	var in struct {
		Handle     string `json:"handle"`
		IncidentID string `json:"incident_id"`
		Urgency    string `json:"urgency"`
	}
	if json.Unmarshal(body, &in) != nil || in.Handle == "" || !reUUID.MatchString(in.IncidentID) || (in.Urgency != "high" && in.Urgency != "low") {
		fail(w, http.StatusBadRequest, "handle, incident_id (uuid) and urgency (high|low) are required")
		return
	}
	// A device belonging to another instance is "not found", never "forbidden".
	d, err := s.Store.Device(in.Handle)
	if err != nil || d.InstanceID != inst.ID {
		fail(w, http.StatusNotFound, "unknown device")
		return
	}
	if !s.devLimit.allow(in.Handle) {
		w.Header().Set("Retry-After", "10")
		fail(w, http.StatusTooManyRequests, "device rate limit")
		return
	}
	// The payload is built here from constants and two validated fields; nothing
	// the caller sent is copied into it as free text.
	err = s.Sender.Send(r.Context(), d.Platform, d.Token, Payload{Title: Title, Urgency: in.Urgency, IncidentID: in.IncidentID})
	switch {
	case errors.Is(err, ErrTokenInvalid):
		_ = s.Store.DeleteDevice(inst.ID, in.Handle)
		fail(w, http.StatusGone, "device token is no longer valid")
	case err != nil:
		fail(w, http.StatusBadGateway, "delivery failed")
	default:
		reply(w, http.StatusOK, map[string]string{"status": "sent"})
	}
}

// ---- rate limiting ----

type bucket struct {
	tokens float64
	at     time.Time
}

type limiter struct {
	mu          sync.Mutex
	rate, burst float64
	now         func() time.Time
	m           map[string]*bucket
}

func newLimiter(rate, burst float64, now func() time.Time) *limiter {
	return &limiter{rate: rate, burst: burst, now: now, m: map[string]*bucket{}}
}

func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.now()
	b, ok := l.m[key]
	if !ok {
		if len(l.m) > 50000 { // bound memory: forget idle keys
			for k, v := range l.m {
				if t.Sub(v.at) > time.Hour {
					delete(l.m, k)
				}
			}
		}
		b = &bucket{tokens: l.burst, at: t}
		l.m[key] = b
	}
	b.tokens += t.Sub(b.at).Seconds() * l.rate
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.at = t
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
