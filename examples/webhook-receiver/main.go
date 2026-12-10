// A reference receiver for OpenDuty's delivery webhook (contract version 1).
// Copy it and replace deliver() with your own channel: a Signal bridge, an SMS
// gateway, an internal chat. Standard library only.
//
//	OPENDUTY_WEBHOOK_SECRET=... go run ./examples/webhook-receiver
//
// then add a contact method of kind "webhook" pointing at http://host:8099/openduty.
package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

type payload struct {
	Version    int    `json:"version"`
	Event      string `json:"event"`
	DeliveryID string `json:"delivery_id"`
	Incident   struct {
		ID, Title, Urgency, URL string
	} `json:"incident"`
	Actions struct {
		AckURL     string `json:"ack_url"`
		SnoozeURL  string `json:"snooze_url"`
		ResolveURL string `json:"resolve_url"`
	} `json:"actions"`
}

// verify checks signature = "v1=" + hex(HMAC-SHA256(secret, timestamp + "." + body)) and that the
// timestamp is recent, so a captured request cannot be replayed later.
func verify(secret, ts, sig string, body []byte, now time.Time) bool {
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	if d := now.Sub(time.Unix(n, 0)); d > 5*time.Minute || d < -5*time.Minute {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "."))
	m.Write(body)
	return hmac.Equal([]byte("v1="+hex.EncodeToString(m.Sum(nil))), []byte(sig))
}

type receiver struct {
	secret  string
	deliver func(payload) (ref string, err error)
	mu      sync.Mutex
	seen    map[string]string // delivery_id -> ref: OpenDuty retries, so answer repeats identically
}

func (rc *receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	if !verify(rc.secret, r.Header.Get("X-OpenDuty-Timestamp"), r.Header.Get("X-OpenDuty-Signature"), body, time.Now()) {
		http.Error(w, "bad signature", http.StatusUnauthorized) // 4xx: OpenDuty will not retry
		return
	}
	var p payload
	if json.Unmarshal(body, &p) != nil || p.Version != 1 {
		http.Error(w, "unsupported payload", http.StatusBadRequest)
		return
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	ref, done := rc.seen[p.DeliveryID]
	if !done {
		if ref, err = rc.deliver(p); err != nil {
			log.Printf("deliver %s: %v", p.DeliveryID, err)
			http.Error(w, "try again", http.StatusServiceUnavailable) // 5xx/429: OpenDuty retries
			return
		}
		rc.seen[p.DeliveryID] = ref
	}
	json.NewEncoder(w).Encode(map[string]string{"ref": ref}) // optional: shown on the incident timeline
}

func main() {
	secret := os.Getenv("OPENDUTY_WEBHOOK_SECRET")
	if secret == "" {
		log.Fatal("OPENDUTY_WEBHOOK_SECRET is required: an unsigned receiver would accept anyone's request")
	}
	rc := &receiver{secret: secret, seen: map[string]string{}, deliver: func(p payload) (string, error) {
		// Replace with: send to Signal / SMS gateway / chat. Include p.Actions.AckURL so people can respond.
		log.Printf("[%s] %s  ack: %s", p.Incident.Urgency, p.Incident.Title, p.Actions.AckURL)
		return "logged-" + p.DeliveryID, nil
	}}
	http.Handle("/openduty", rc)
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = ":8099"
	}
	log.Printf("listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, nil))
}
