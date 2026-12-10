package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/openduty/openduty/internal/relay"
	"github.com/openduty/openduty/internal/tenancy"
)

type recSender struct {
	mu   sync.Mutex
	toks []string
}

func (r *recSender) Send(_ context.Context, _, tok string, _ relay.Payload) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.toks = append(r.toks, tok)
	return nil
}

func TestDeviceRegistrationStoresOnlyAnOpaqueHandleAndUnregisterRemovesIt(t *testing.T) {
	e := newEnv(t)
	e.orgHeader = true
	// Not configured: a clear 503, not a crash.
	e.call("POST", "/api/v1/me/devices", e.token, map[string]any{"platform": "fcm", "token": "fcm-token-123456"}, 503, nil)

	rs := &recSender{}
	st, _ := relay.NewMemStore("")
	rsrv := httptest.NewServer((&relay.Server{Store: st, Sender: rs}).Handler())
	defer rsrv.Close()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	cl := &relay.Client{BaseURL: rsrv.URL, InstanceID: "instance-api-test", Key: priv}
	if err := cl.Register(context.Background(), e.org); err != nil {
		t.Fatal(err)
	}
	e.s.Push = cl

	e.call("POST", "/api/v1/me/devices", e.token, map[string]any{"platform": "windows-phone", "token": "x"}, 400, nil)
	var d struct {
		ID string `json:"contact_method_id"`
	}
	e.call("POST", "/api/v1/me/devices", e.token, map[string]any{"platform": "fcm", "token": "fcm-token-123456"}, 201, &d)
	// The relay has the token; the instance's contact method holds a handle, never the token.
	if len(st.Devices) != 1 {
		t.Fatalf("relay devices: %d", len(st.Devices))
	}
	var addr string
	if err := e.store.InUser(context.Background(), e.user, func(tx tenancy.UserTx) error {
		return tx.QueryRow(context.Background(), `SELECT address FROM contact_method WHERE id = $1::uuid`, d.ID).Scan(&addr)
	}); err != nil {
		t.Fatal(err)
	}
	if addr == "" || addr == "fcm-token-123456" {
		t.Fatalf("contact method address is %q", addr)
	}
	if _, ok := st.Devices[addr]; !ok {
		t.Fatal("address is not a relay handle")
	}
	// It can be used in a plan because a non-push rule already exists for this user.
	e.call("POST", "/api/v1/me/notification-rules", e.token, map[string]any{"contact_method_id": d.ID, "delay_seconds": 0}, 201, nil)

	e.call("DELETE", "/api/v1/me/devices/"+d.ID, e.token, nil, 200, nil)
	if len(st.Devices) != 0 {
		t.Fatal("device left at the relay")
	}
	e.call("DELETE", "/api/v1/me/devices/"+d.ID, e.token, nil, 404, nil)
}
