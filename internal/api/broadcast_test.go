package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/broadcast"
	"github.com/openduty/openduty/internal/tenancy"
)

func publicOpening(e *env) broadcast.Announcement {
	now := time.Now().Unix()
	return broadcast.Announcement{
		Schema: broadcast.Schema, Issuer: e.s.BaseURL + "/" + e.org,
		EventID:    "854502f4-7a41-42ac-87d1-d7be679cf343",
		IncidentID: "f13492db-55d4-45ca-9105-4341870298ec", Sequence: 1,
		Network: "cosmos:cosmoshub-4", Service: "public-rpc", Event: "opened", Severity: "critical",
		Status: "degraded", Summary: "Zürich & 東京", IssuedAt: now, ExpiresAt: now + 3600,
	}
}

func TestBroadcastHistory(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	a := publicOpening(e)
	const publish = "/api/v1/broadcasts"
	feed := "/api/v1/public/" + e.org + "/broadcasts"
	req := ruleBody{"payload": a, "key_id": e.user}
	e.call("POST", publish, "", req, 401, nil)
	e.call("POST", publish, e.token, req, 400, nil)
	req["reviewed"] = true
	_, _, responder := e.newMember("responder")
	e.call("POST", publish, responder, req, 403, nil)
	other.call("POST", publish, other.token, req, 400, nil)
	raw, err := a.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	sig := []byte{0xff, 0xee}
	e.store.SetSigningSecret([]byte("test-secret"))
	var hook struct{ ID string }
	e.call("POST", "/api/v1/broadcast-webhooks", e.token, ruleBody{"url": "https://events.example.org/"}, 201, &hook)
	e.enqueue(trigger(e.svcTok, "private"), 202)
	e.call("POST", "/api/v1/incidents/"+e.openIncidents()[0].ID+"/notes", e.token, ruleBody{"text": "private note"}, 201, nil)
	envelope := signedBroadcast{raw, e.user, sig}
	rollback := errors.New("rollback")
	if err := e.store.InTenant(t.Context(), e.org, e.user, func(tx tenancy.TenantTx) error {
		if err := storeBroadcast(t.Context(), tx, a, envelope); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	e.call("GET", feed+"/"+a.EventID, "", nil, 404, nil)
	if e.count("SELECT count(*) FROM notification WHERE subject=$1", hook.ID) != 0 {
		t.Fatal("uncommitted delivery")
	}
	if err := e.store.InTenant(t.Context(), e.org, e.user, func(tx tenancy.TenantTx) error {
		return storeBroadcast(t.Context(), tx, a, envelope)
	}); err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(envelope)
	for _, got := range [][]byte{e.call("POST", publish, e.token, req, 200, nil), e.call("GET", feed+"/"+a.EventID, "", nil, 200, nil)} {
		if !bytes.Equal(bytes.TrimSpace(got), want) {
			t.Fatalf("got %s want %s", got, want)
		}
	}
	if e.count("SELECT count(*) FROM notification WHERE subject=$1", hook.ID) != 1 || e.count("SELECT count(*) FROM notification WHERE subject=$1 AND message=$2", hook.ID, string(want)) != 1 {
		t.Fatal("expected only the signed envelope")
	}
	e.call("GET", "/api/v1/public/"+other.org+"/broadcasts/"+a.EventID, e.token, nil, 404, nil)
	e.call("GET", feed+"?limit=101", "", nil, 400, nil)
	var page struct {
		Events []signedBroadcast
		Next   int `json:"next_after"`
	}
	e.call("GET", feed+"?limit=1", "", nil, 200, &page)
	if page.Next != 1 || len(page.Events) != 1 || !bytes.Equal(page.Events[0].Payload, raw) {
		t.Fatal(page)
	}
	e.call("GET", feed+"?after=1", "", nil, 200, &page)
	if len(page.Events) != 0 {
		t.Fatal(page)
	}
	a.Summary = "different"
	req["payload"] = a
	e.call("POST", publish, e.token, req, 409, nil)
	a.EventID = other.org
	a.Sequence, a.Event, a.PreviousEventHash = 2, "updated", strings.Repeat("0", 64)
	req["payload"] = a
	e.call("POST", publish, e.token, req, 409, nil)
}
