package api

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestInboundEmail(t *testing.T) {
	const hook = "/api/v1/inbound-email"
	const secret = "0123456789abcdef0123456789abcdef"
	a, b := newEnv(t), newEnv(t)
	path := "/api/v1/services/" + a.svc + "/email-address"
	a.call("POST", hook, "", nil, 401, nil)
	a.s.EmailBridgeSecret = secret
	a.call("POST", hook, secret, nil, 503, nil)
	issue := func(e *env) string {
		e.s.EmailDomain = "alerts.example.org"
		e.s.EmailBridgeSecret = secret
		var out struct{ Address string }
		e.call("POST", "/api/v1/services/"+e.svc+"/email-address", e.token, nil, 201, &out)
		if !strings.HasSuffix(out.Address, "@alerts.example.org") || strings.Contains(out.Address, e.svcTok) {
			t.Fatal("invalid address")
		}
		return out.Address
	}
	old, other := issue(a), issue(b)
	b.call("POST", path, b.token, nil, 404, nil)
	b.call("DELETE", path, b.token, nil, 404, nil)
	a.call("POST", path, a.makeMember("viewer"), nil, 403, nil)
	address := issue(a)
	msg := map[string]string{"delivery_id": "private-id", "subject": "Disk full " + address + " " + a.svcTok, "body": "private-body", "org_id": b.org, "service_id": b.svc}
	for _, addr := range []string{"", old, a.svcTok + "@alerts.example.org", address + ".bad", address + "," + other, newToken("odmail-") + "@alerts.example.org"} {
		msg["recipient"] = addr
		a.call("POST", hook, secret, msg, 400, nil)
	}
	msg["recipient"] = address
	a.call("POST", hook, a.svcTok, msg, 401, nil)
	a.call("POST", hook, "", msg, 401, nil)
	a.call("POST", hook, secret, make([]byte, 16385), 413, nil)
	for _, field := range []string{"delivery_id", "subject"} {
		value := msg[field]
		msg[field] = strings.Repeat("x", 1025)
		a.call("POST", hook, secret, msg, 400, nil)
		msg[field] = value
	}
	target, _ := a.newService("email target")
	rule := a.rule(ruleBody{"conditions": []ruleBody{{"field": "source", "op": "eq", "value": "email"}}, "route_service_id": target})
	b.orgHeader = true
	t.Run("concurrent deliveries", func(t *testing.T) {
		for range 2 {
			t.Run("retry", func(t *testing.T) {
				t.Parallel()
				client := *b
				client.t = t
				client.call("POST", hook, secret, msg, 202, nil)
			})
		}
	})
	check := func(e *env, service string) string {
		t.Helper()
		var id string
		e.ownerExec(func(c *pgx.Conn) {
			var count int
			var svc, summary, payload, key string
			err := c.QueryRow(t.Context(), `SELECT count(*) OVER (), service_id::text, incident_id::text, summary, payload_json::text, dedup_key
 FROM alert WHERE org_id=$1 AND source='email'`, e.org).Scan(&count, &svc, &id, &summary, &payload, &key)
			if err != nil {
				t.Fatal(err)
			}
			if count != 1 || svc != service {
				t.Fatalf("got %d alerts on %s, want one on %s", count, svc, service)
			}
			if payload != "{}" || len(key) != 64 || strings.Contains(key, "private-id") || summary != "Disk full [REDACTED]@alerts.example.org [REDACTED]" {
				t.Fatal("unredacted email")
			}
		})
		return id
	}
	id := check(a, target)
	a.call("DELETE", "/api/v1/alert-rules/"+rule, a.token, nil, 200, nil)
	a.call("POST", "/api/v1/incidents/"+id+"/resolve", a.token, map[string]string{"note": "fixed"}, 200, nil)
	a.call("POST", hook, secret, msg, 202, nil)
	check(a, target)
	a.call("DELETE", path, a.token, nil, 200, nil)
	a.call("POST", hook, secret, msg, 400, nil)
	a.enqueue(trigger(a.svcTok, "still live"), 202)
	msg["recipient"] = other
	a.call("POST", hook, secret, msg, 202, nil)
	check(b, b.svc)
}
