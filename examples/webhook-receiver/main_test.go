package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/notify"
)

// sign is written out independently of the OpenDuty sender so the documented
// scheme itself is what is tested.
func sign(secret, ts, body string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "." + body))
	return "v1=" + hex.EncodeToString(m.Sum(nil))
}

const body = `{"version":1,"event":"incident.notify","delivery_id":"n1","incident":{"id":"i","title":"DB down","urgency":"high","url":"u"},"actions":{"ack_url":"a"}}`

func call(h http.Handler, ts, sig string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/openduty", strings.NewReader(body))
	r.Header.Set("X-OpenDuty-Timestamp", ts)
	r.Header.Set("X-OpenDuty-Signature", sig)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestReceiverVerifiesDedupesAndRejects(t *testing.T) {
	calls := 0
	rc := &receiver{secret: "s", seen: map[string]string{}, deliver: func(p payload) (string, error) { calls++; return "ref-1", nil }}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	if w := call(rc, now, sign("s", now, body)); w.Code != 200 || !strings.Contains(w.Body.String(), "ref-1") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// A retry of the same delivery is answered the same way without delivering again.
	if w := call(rc, now, sign("s", now, body)); w.Code != 200 || calls != 1 {
		t.Fatalf("duplicate delivered: calls=%d", calls)
	}
	if w := call(rc, now, sign("wrong", now, body)); w.Code != 401 {
		t.Fatalf("bad signature: %d", w.Code)
	}
	old := strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)
	if w := call(rc, old, sign("s", old, body)); w.Code != 401 {
		t.Fatalf("replayed request accepted: %d", w.Code)
	}
}

// The real sender and this receiver agree on the wire format.
func TestRealSenderAgainstReferenceReceiver(t *testing.T) {
	var got payload
	rc := &receiver{secret: "shared", seen: map[string]string{}, deliver: func(p payload) (string, error) { got = p; return "sig-9", nil }}
	srv := httptest.NewServer(rc)
	defer srv.Close()
	cfg := notify.Config{BaseURL: "https://od.example.com", Signer: ackurl.Signer{Secret: []byte("k")}, HTTP: srv.Client()}
	n := notify.Notification{ID: "n-42", OrgID: "o", IncidentID: "i-7", UserID: "u", Urgency: "high"}
	ref, err := (notify.Webhook{Cfg: cfg, Secret: "shared"}).Send(context.Background(), notify.Delivery{
		Notification: n, Address: srv.URL + "/openduty", Message: cfg.BuildMessage(n, "Checkout is down", time.Now()),
	})
	if err != nil || ref != "sig-9" {
		t.Fatalf("%q %v", ref, err)
	}
	if got.DeliveryID != "n-42" || got.Incident.Title != "Checkout is down" || !strings.Contains(got.Actions.AckURL, "/a/") {
		t.Fatalf("%+v", got)
	}
	// Wrong shared secret: the receiver refuses and the sender treats 401 as permanent.
	_, err = (notify.Webhook{Cfg: cfg, Secret: "different"}).Send(context.Background(), notify.Delivery{
		Notification: n, Address: srv.URL + "/openduty", Message: cfg.BuildMessage(n, "x", time.Now()),
	})
	var perm notify.Permanent
	if !errors.As(err, &perm) {
		t.Fatalf("a rejected signature must not be retried forever: %v", err)
	}
}
