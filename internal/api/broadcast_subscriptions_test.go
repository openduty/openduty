package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	secp "github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/google/uuid"
	"github.com/openduty/openduty/internal/broadcast"
)

func TestBroadcastSubscription(t *testing.T) {
	for _, scheme := range []string{"eip712", "adr36"} {
		t.Run(scheme, func(t *testing.T) {
			e, other := newEnv(t), newEnv(t)
			a := publicOpening(other)
			key, err := secp.GeneratePrivateKey()
			if err != nil {
				t.Fatal(err)
			}
			pin := broadcastSubscription{Issuer: a.Issuer, Network: a.Network, KeyID: uuid.NewString(), ServiceID: e.svc, Scheme: scheme, PublicKey: hex.EncodeToString(key.PubKey().SerializeCompressed())}
			if scheme == "adr36" {
				pin.Prefix = "cosmos"
			}
			const path = "/api/v1/broadcast-subscriptions"
			e.call("POST", path, e.makeMember("admin"), pin, 403, nil)
			pin.ServiceID = other.svc
			e.call("POST", path, e.token, pin, 409, nil)
			other.call("POST", path, other.token, pin, 400, nil)
			pin.ServiceID = e.svc
			e.call("POST", path, e.token, pin, 201, &pin)
			var pins []broadcastSubscription
			e.call("GET", path, e.token, nil, 200, &pins)
			if len(pins) != 1 || pins[0] != pin {
				t.Fatal(pins)
			}
			other.call("GET", path, other.token, nil, 200, &pins)
			if len(pins) != 0 {
				t.Fatal("pin leaked")
			}
			revoke := path + "/" + pin.ID + "/revoke"
			other.call("POST", revoke, other.token, nil, 404, nil)
			endpoint := "/api/v1/public/" + e.org + "/broadcast-subscriptions/" + pin.ID
			sign := func(a broadcast.Announcement) signedBroadcast {
				raw, err := a.Canonical()
				if err != nil {
					t.Fatal(err)
				}
				var sig []byte
				if scheme == "adr36" {
					sig, err = broadcast.SignADR36(a, key.Serialize(), pin.Prefix)
				} else {
					sig, err = broadcast.SignEIP712(a, key.Serialize())
				}
				if err != nil {
					t.Fatal(err)
				}
				return signedBroadcast{raw, pin.KeyID, sig}
			}
			next := func(a broadcast.Announcement) broadcast.Announcement {
				raw, _ := a.Canonical()
				a.Sequence++
				a.PreviousEventHash = fmt.Sprintf("%x", sha256.Sum256(raw))
				a.EventID = uuid.NewString()
				a.Event, a.Status = "updated", "degraded"
				return a
			}
			send := func(body any, status int) { e.call("POST", endpoint, "", body, status, nil) }
			open := sign(a)
			other.call("POST", "/api/v1/public/"+other.org+"/broadcast-subscriptions/"+pin.ID, "", open, 404, nil)
			wrong := a
			wrong.Issuer = "https://other.example.org"
			send(sign(wrong), 404)
			wrong = a
			wrong.Network = "eip155:1"
			send(sign(wrong), 404)
			forged := sign(a)
			forged.Signature[0] ^= 1
			send(forged, 403)
			forged = open
			forged.KeyID = uuid.NewString()
			send(forged, 403)
			update := next(a)
			send(sign(update), 503)
			if e.count("SELECT count(*) FROM broadcast_receipt WHERE org_id=$1", e.org) != 0 {
				t.Fatal("accepted invalid delivery")
			}
			e.archive(e.svc, true, 200)
			send(open, 409)
			e.archive(e.svc, false, 200)
			body, _ := json.Marshal(open)
			results := make(chan int, 4)
			for range cap(results) {
				go func() {
					resp, err := http.Post(e.srv.URL+endpoint, "application/json", bytes.NewReader(body))
					if err != nil {
						results <- 0
						return
					}
					resp.Body.Close()
					results <- resp.StatusCode
				}()
			}
			for range cap(results) {
				if code := <-results; code != 204 {
					t.Fatalf("concurrent retry: %d", code)
				}
			}
			wrong = a
			wrong.Summary = "conflict"
			send(sign(wrong), 409)
			resolved := next(update)
			resolved.Event, resolved.Status = "resolved", "operational"
			send(sign(resolved), 503)
			wrong = update
			wrong.PreviousEventHash = fmt.Sprintf("%064x", 0)
			send(sign(wrong), 409)
			send(sign(update), 204)
			send(open, 204)
			if len(e.openIncidents()) != 1 {
				t.Fatal("expected one open incident")
			}
			send(sign(resolved), 204)
			send(sign(next(resolved)), 409)
			if len(e.openIncidents()) != 0 || e.count("SELECT count(*) FROM alert WHERE org_id=$1 AND source='broadcast'", e.org) != 3 || e.count("SELECT count(*) FROM incident_broadcast WHERE org_id=$1", e.org) != 0 || len(other.openIncidents()) != 0 {
				t.Fatal("unexpected routing or replay")
			}
			expired := a
			expired.IncidentID, expired.EventID = uuid.NewString(), uuid.NewString()
			expired.IssuedAt -= 100
			expired.ExpiresAt = expired.IssuedAt + 1
			send(sign(expired), 409)
			fresh := next(expired)
			fresh.IssuedAt, fresh.ExpiresAt = a.IssuedAt, a.ExpiresAt
			batch := struct {
				signedBroadcast
				History []signedBroadcast `json:"history"`
			}{sign(fresh), []signedBroadcast{sign(expired)}}
			batch.Signature[0] ^= 1
			send(batch, 403)
			if e.count("SELECT count(*) FROM broadcast_receipt WHERE org_id=$1", e.org) != 3 {
				t.Fatal("partial history committed")
			}
			batch.signedBroadcast = sign(fresh)
			send(batch, 204)
			send(batch, 204)
			if len(e.openIncidents()) != 1 || e.count("SELECT count(*) FROM alert WHERE org_id=$1", e.org) != 4 {
				t.Fatal("history paged or live event lost")
			}
			e.call("POST", revoke, e.token, nil, 204, nil)
			send(open, 404)
			send(sign(next(fresh)), 404)
			pin.KeyID = uuid.NewString()
			e.call("POST", path, e.token, pin, 409, nil)
			key, err = secp.GeneratePrivateKey()
			if err != nil {
				t.Fatal(err)
			}
			pin.PublicKey = hex.EncodeToString(key.PubKey().SerializeCompressed())
			e.call("POST", path, e.token, pin, 201, &pin)
			endpoint = "/api/v1/public/" + e.org + "/broadcast-subscriptions/" + pin.ID
			send(open, 403)
			send(sign(a), 204)
			send(sign(next(fresh)), 204)
			if e.count("SELECT count(*) FROM alert WHERE org_id=$1", e.org) != 5 {
				t.Fatal("rotation lost replay history or incident continuity")
			}
		})
	}
}
