package api

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestServiceTokenManagement(t *testing.T) {
	e := newEnv(t)
	path := "/api/v1/services/" + e.svc + "/tokens"
	viewer := e.makeMember("viewer")
	e.call("GET", path, viewer, nil, 403, nil)
	e.call("POST", path, e.token, map[string]any{"label": strings.Repeat("x", 121), "revoke_existing": true}, 400, nil)
	var minted map[string]string
	e.call("POST", path, e.token, map[string]string{"label": " Alertmanager "}, 201, &minted)
	tok := minted["ingest_token"]
	list := func() []map[string]any {
		var out struct{ Tokens []map[string]any }
		b := e.call("GET", path, e.token, nil, 200, &out)
		if strings.Contains(string(b), tok) || strings.Contains(string(b), e.svcTok) {
			t.Fatal("secret in list")
		}
		for _, row := range out.Tokens {
			if len(row) != 5 || row["id"] == nil || row["created_at"] == nil {
				t.Fatal("unexpected metadata")
			}
			for _, key := range []string{"label", "last_used_at", "revoked_at"} {
				if _, ok := row[key]; !ok {
					t.Fatalf("missing %s", key)
				}
			}
		}
		return out.Tokens
	}
	rows := list()
	if len(rows) != 2 || rows[0]["label"] != "Alertmanager" || rows[0]["last_used_at"] != nil || rows[1]["label"] != "Initial" {
		t.Fatal(rows)
	}
	target := path + "/" + rows[0]["id"].(string)
	e.call("DELETE", path+"/invalid", e.token, nil, 400, nil)
	e.call("DELETE", target, viewer, nil, 403, nil)
	var sibling struct{ ID string }
	e.call("POST", "/api/v1/services", e.token, map[string]string{"name": "worker", "slug": "worker", "escalation_policy_id": e.policy}, 201, &sibling)
	e.call("DELETE", "/api/v1/services/"+sibling.ID+"/tokens/"+rows[0]["id"].(string), e.token, nil, 404, nil)
	other := newEnv(t)
	other.call("GET", path, other.token, nil, 404, nil)
	other.call("DELETE", target, other.token, nil, 404, nil)
	e.enqueue(trigger(tok, "first"), 202)
	used := list()[0]["last_used_at"]
	e.enqueue(trigger(tok, "second"), 202)
	if used == nil || list()[0]["last_used_at"] != used {
		t.Fatal("last use missing or not throttled")
	}
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE service_token SET last_used_at = now() - interval '6 minutes' WHERE id = $1`, rows[0]["id"]); err != nil {
			t.Fatal(err)
		}
	})
	stale := list()[0]["last_used_at"]
	e.enqueue(trigger(tok, "refresh"), 202)
	if list()[0]["last_used_at"] == stale {
		t.Fatal("stale last use")
	}
	e.call("DELETE", target, e.token, nil, 200, nil)
	e.call("DELETE", target, e.token, nil, 404, nil)
	e.ownerExec(func(c *pgx.Conn) {
		var count int
		err := c.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE org_id = $1 AND actor = $2
        AND action = 'DELETE /api/v1/services/{id}/tokens/{token_id}' AND subject = $3 AND detail_json->>'token_id' = $4`,
			e.org, "user:"+e.user, e.svc, rows[0]["id"]).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("revoke audit count %d: %v", count, err)
		}
	})
	e.enqueue(trigger(tok, "revoked"), 400)
	e.enqueue(trigger(e.svcTok, "still live"), 202)
	if rows := list(); len(rows) != 1 || rows[0]["label"] != "Initial" {
		t.Fatal(rows)
	}
	e.call("DELETE", path+"/"+rows[1]["id"].(string), e.token, nil, 200, nil)
	if empty := list(); empty == nil || len(empty) != 0 {
		t.Fatal("expected empty array")
	}
}
