package notify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
)

func TestLifecycleSignatureAndRetry(t *testing.T) {
	n := Notification{ID: "delivery", Message: `{"event_id":"stable"}`}
	count := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mac := hmac.New(sha256.New, []byte("secret"))
		io.WriteString(mac, "100."+string(b))
		if string(b) != n.Message || r.Header.Get("X-OpenDuty-Delivery") != "delivery" || r.Header.Get("X-OpenDuty-Signature") != "v1="+hex.EncodeToString(mac.Sum(nil)) {
			t.Error("wrong envelope")
		}
		count++
		if count == 1 {
			w.WriteHeader(503)
		}
	}))
	defer server.Close()
	for i := range 2 {
		err := sendLifecycle(t.Context(), server.Client(), destination{server.URL, "secret"}, n, time.Unix(100, 0))
		if (err == nil) != (i == 1) {
			t.Fatal(err)
		}
		if _, ok := err.(Permanent); ok {
			t.Fatal("retryable status marked permanent")
		}
	}
}

func TestLifecycleWorker(t *testing.T) {
	e := wsetup(t)
	ctx := t.Context()
	e.store.SetSigningSecret([]byte("stable"))
	blob, err := e.store.SealOutbound("hook/"+e.org+"/"+e.user, []byte(`{"url":"https://events.example.org/","key":"key"}`), 0)
	if err != nil {
		t.Fatal(err)
	}
	e.in(func(tx tenancy.TenantTx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO lifecycle_hook(id,org_id,destination) VALUES($1,$2,$3)", e.user, e.org, blob); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO incident_event(org_id,incident_id,kind,detail_json) VALUES($1,$2,'note','{"text":"hello"}')`, e.org, e.inc)
		return err
	})
	orig := subscriberClient
	t.Cleanup(func() { subscriberClient = orig })
	var first string
	code := 503
	subscriberClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), "hello") || r.Header.Get("X-OpenDuty-Signature") == "" || r.URL.Host != "events.example.org" {
			t.Error("wrong request")
		}
		if first != "" && first != string(b) {
			t.Error("changed body")
		}
		first = string(b)
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	w := e.worker()
	for _, state := range []string{"pending", "sent"} {
		if _, err := w.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		e.in(func(tx tenancy.TenantTx) error {
			tag, err := tx.Exec(ctx, "UPDATE notification SET claimed_until=now() WHERE purpose='lifecycle' AND state=$1", state)
			if tag.RowsAffected() != 1 {
				t.Error(state, err)
			}
			return err
		})
		code = 204
	}
	if first == "" {
		t.Error("no webhook")
	}
}
