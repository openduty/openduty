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
	testHookWorker(t, false)
}

func TestBroadcastWorker(t *testing.T) {
	testHookWorker(t, true)
}

func testHookWorker(t *testing.T, public bool) {
	const envelope = `{"payload":{"summary":"hello \u0026 world"},"key_id":"854502f4-7a41-42ac-87d1-d7be679cf343","signature":"/+4="}`
	e := wsetup(t)
	ctx := t.Context()
	e.store.SetSigningSecret([]byte("stable"))
	blob, err := e.store.SealOutbound("hook/"+e.org+"/"+e.user, []byte(`{"url":"https://events.example.org/","key":"key"}`), 0)
	if err != nil {
		t.Fatal(err)
	}
	e.in(func(tx tenancy.TenantTx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO lifecycle_hook(id,org_id,destination,broadcast_only) VALUES($1,$2,$3,$4)", e.user, e.org, blob, public); err != nil {
			return err
		}
		if public {
			_, err := tx.Exec(ctx, `INSERT INTO notification(org_id,purpose,kind,urgency,idempotency_key,send_after,subject,message)
 VALUES($1,'lifecycle','webhook','low','broadcast:test',now(),$2,$3)`, e.org, e.user, envelope)
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO incident_event(org_id,incident_id,kind,detail_json) VALUES($1,$2,'note','{"text":"hello"}')`, e.org, e.inc)
		return err
	})
	orig := subscriberClient
	t.Cleanup(func() { subscriberClient = orig })
	var first string
	attempts := 0
	code := 503
	subscriberClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(b), "hello") || r.Header.Get("X-OpenDuty-Signature") == "" || r.URL.Host != "events.example.org" {
			t.Error("wrong request")
		}
		if (public && string(b) != envelope) || (first != "" && first != string(b)) {
			t.Error("changed body")
		}
		first = string(b)
		attempts++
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
	if attempts != 2 {
		t.Errorf("got %d attempts, want 2", attempts)
	}
}

func TestChannelWorker(t *testing.T) {
	e := wsetup(t)
	ctx := t.Context()
	e.store.SetSigningSecret([]byte("stable"))
	const url = "https://hooks.slack.com/services/T/B/private"
	blob, err := e.store.SealOutbound("channel/"+e.org+"/"+e.user, []byte(url), 0)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	e.in(func(tx tenancy.TenantTx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO escalation_channel(id,org_id,name,destination) VALUES($1,$2,'ops',$3)`, e.user, e.org, blob); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO notification(org_id,incident_id,kind,subject,idempotency_key,send_after) VALUES($1,$2,'slack',$3,'chan',now()) RETURNING id::text`, e.org, e.inc, e.user).Scan(&id)
	})
	human := e.add(0, 3)
	orig := subscriberClient
	t.Cleanup(func() { subscriberClient = orig })
	code := 503
	subscriberClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		if r.URL.String() != url || r.Header.Get("X-OpenDuty-Delivery") != id || !strings.Contains(string(b), "Disk full") || !strings.Contains(string(b), "/incidents/"+e.inc) || strings.Contains(string(b), "/a/") {
			t.Error("wrong channel request")
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	w := e.worker()
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if state, _, _ := e.row(human); state != "sent" {
		t.Fatal(state)
	}
	if state, msg, _ := e.row(id); state != "pending" || strings.Contains(msg, "private") {
		t.Fatal(state, msg)
	}
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, "UPDATE notification SET claimed_until=now() WHERE id=$1", id)
		return err
	})
	code = 200
	if _, err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if state, _, attempts := e.row(id); state != "sent" || attempts != 2 {
		t.Fatal(state, attempts)
	}
}
