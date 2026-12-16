package api

import (
	"bytes"
	"context"
	"encoding/hex"
	"net/url"
	"os"
	"testing"

	"github.com/openduty/openduty/internal/broadcast"
	"github.com/openduty/openduty/internal/tenancy"
)

func TestBroadcastKeys(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	const path = "/api/v1/broadcast-keys"
	input := map[string]string{"scheme": "eip712"}
	e.call("POST", path, e.token, input, 503, nil)
	e.s.BroadcastSecret = []byte(uniq("secret"))
	other.s.BroadcastSecret = e.s.BroadcastSecret
	e.call("POST", path, e.makeMember("admin"), input, 403, nil)
	e.call("POST", path, e.token, map[string]string{"scheme": "adr36"}, 400, nil)
	ctx := context.Background()
	b, err := os.ReadFile("../broadcast/testdata/opened.json")
	if err != nil {
		t.Fatal(err)
	}
	a, err := broadcast.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	a.Issuer = e.s.broadcastIssuer(e.org)
	discovery := "/.well-known/openduty/keys?issuer=" + url.QueryEscape(a.Issuer)
	e.call("GET", discovery+"x", "", nil, 404, nil)
	tenant := func(org string, fn func(tenancy.TenantTx) error) {
		t.Helper()
		if err := e.store.InTenant(ctx, org, "", fn); err != nil {
			t.Fatal(err)
		}
	}
	for _, scheme := range []string{"eip712", "adr36"} {
		input["scheme"] = scheme
		if scheme == "adr36" {
			input["cosmos_prefix"] = "cosmos"
		}
		var k, next broadcastKey
		e.call("POST", path, e.token, input, 201, &k)
		e.call("POST", path, e.token, input, 409, nil)
		route := path + "/" + k.ID
		other.call("POST", route+"/rotate", other.token, nil, 404, nil)
		other.call("POST", route+"/revoke", other.token, nil, 404, nil)
		var sig []byte
		tenant(e.org, func(tx tenancy.TenantTx) error {
			var encrypted []byte
			if err := tx.QueryRow(ctx, "SELECT sealed_key FROM broadcast_key WHERE id=$1", k.ID).Scan(&encrypted); err != nil {
				return err
			}
			if len(encrypted) <= 32 {
				t.Fatal("unsealed key")
			}
			wrong := &Server{BaseURL: e.s.BaseURL, BroadcastSecret: []byte("wrong")}
			if _, err := wrong.signBroadcast(ctx, tx, a, k.ID); err == nil {
				t.Fatal("wrong installation secret")
			}
			sig, err = e.s.signBroadcast(ctx, tx, a, k.ID)
			return err
		})
		tenant(other.org, func(tx tenancy.TenantTx) error {
			foreign := a
			foreign.Issuer = e.s.broadcastIssuer(other.org)
			if _, err := e.s.signBroadcast(ctx, tx, foreign, k.ID); err == nil || e.s.verifyBroadcast(ctx, tx, a, k.ID, sig) == nil {
				t.Fatal("cross-tenant key access")
			}
			return nil
		})
		e.call("POST", route+"/rotate", e.token, nil, 201, &next)
		tenant(e.org, func(tx tenancy.TenantTx) error {
			if _, err := e.s.signBroadcast(ctx, tx, a, k.ID); err == nil || e.s.verifyBroadcast(ctx, tx, a, next.ID, sig) == nil {
				t.Fatal("rotation")
			}
			return e.s.verifyBroadcast(ctx, tx, a, k.ID, sig)
		})
		var history struct{ Keys []broadcastKey }
		body := e.call("GET", discovery, "", nil, 200, &history)
		if bytes.Contains(body, []byte("sealed")) || bytes.Contains(body, []byte("private")) {
			t.Fatal("secret fields")
		}
		var pinned broadcastKey
		for _, item := range history.Keys {
			if item.Issuer != a.Issuer {
				t.Fatal("issuer mismatch")
			}
			if item.ID == k.ID {
				pinned = item
			}
		}
		if pinned.Retired == nil || pinned.PublicKey != k.PublicKey || pinned.PublicKey == next.PublicKey {
			t.Fatal("missing retired pin")
		}
		pub, err := hex.DecodeString(pinned.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		if scheme == "adr36" {
			addr, _ := broadcast.CosmosAddress(pub, pinned.Prefix)
			err = broadcast.VerifyADR36(a, addr, pub, sig)
		} else {
			addr, _ := broadcast.EthereumAddress(pub)
			err = broadcast.VerifyEIP712(a, addr, sig)
		}
		if err != nil {
			t.Fatal(err)
		}
		e.call("POST", route+"/revoke", e.token, nil, 200, nil)
		e.call("POST", path+"/"+next.ID+"/revoke", e.token, nil, 200, nil)
		tenant(e.org, func(tx tenancy.TenantTx) error {
			if e.s.verifyBroadcast(ctx, tx, a, k.ID, sig) == nil {
				t.Fatal("trusted compromised key")
			}
			if _, err := e.s.signBroadcast(ctx, tx, a, next.ID); err == nil {
				t.Fatal("signed with revoked key")
			}
			var count int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE subject=$1 AND (action LIKE 'POST /api/v1/broadcast-keys%' OR action='broadcast.sign')`, k.ID).Scan(&count); err != nil {
				return err
			}
			if count != 4 {
				t.Fatalf("audit count %d", count)
			}
			return nil
		})
		e.call("GET", discovery, "", nil, 200, &history)
		for _, item := range history.Keys {
			if item.Revoked == nil {
				t.Fatal("revocation missing")
			}
		}
	}
}
