package api

import (
	"context"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/tenancy"
)

// newResponder registers a second user in the env's org and returns a session for them.
func (e *env) newResponder() (id, token string) {
	e.t.Helper()
	ctx := context.Background()
	email := uniq("r") + "@x.test"
	uid, err := e.store.Register(ctx, e.org, email, "R", "correct-horse-1")
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1,$2,'responder')`, uid, e.org)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	var login struct{ Token string }
	e.call("POST", "/api/v1/auth/login", "", map[string]any{"email": email, "password": "correct-horse-1"}, 200, &login)
	return uid, login.Token
}

func TestContactMethodsValidationMaskingAndPrivacy(t *testing.T) {
	e := newEnv(t)
	e.orgHeader = true
	bad := []map[string]any{
		{"kind": "sms", "address": "5551234"},
		{"kind": "sms", "address": "+1 555 123 4567"},
		{"kind": "email", "address": "a@b@c"},
		{"kind": "email", "address": "x@y.test\r\nBcc: evil@z.test"},
		{"kind": "ntfy", "address": "http://insecure.test/topic"},
		{"kind": "ntfy", "address": "https://ntfy.test/"},
		{"kind": "telegram", "address": "@name"},
		{"kind": "carrier-pigeon", "address": "x"},
		{"kind": "discord", "address": "https://discord.com.evil.io/api/webhooks/1/x"},
		{"kind": "discord", "address": "https://discord.com/not-a-webhook"},
		{"kind": "gchat", "address": "https://example.com/v1/spaces/A/messages"},
		{"kind": "matrix", "address": "#alias:example.org"},
		{"kind": "webhook", "address": "http://plain-http.test/hook"},
		{"kind": "teams", "address": "https://user:pw@example.com/hook"},
		{"kind": "mattermost", "address": "https://chat.example.com/api/v4/posts"},
		{"kind": "mattermost", "address": "http://chat.example.com/hooks/abcdefghij1234567890123456"},
		{"kind": "mattermost", "address": "https://chat.example.com/hooks/abcdefghij1234567890123456?x=1"},
	}
	for _, b := range bad {
		e.call("POST", "/api/v1/me/contact-methods", e.token, b, 400, nil)
	}
	for _, ok := range []map[string]any{
		{"kind": "discord", "address": "https://discord.com/api/webhooks/123/abc"},
		{"kind": "gchat", "address": "https://chat.googleapis.com/v1/spaces/A/messages?key=k&token=t"},
		{"kind": "matrix", "address": "!room:example.org"},
		{"kind": "webhook", "address": "https://hooks.example.com/openduty"},
		{"kind": "teams", "address": "https://prod-1.westus.logic.azure.com/workflows/x"},
		{"kind": "mattermost", "address": "https://chat.example.com/hooks/abcdefghij1234567890123456"},
	} {
		e.call("POST", "/api/v1/me/contact-methods", e.token, ok, 201, nil)
	}
	var c struct {
		ID, Address string
	}
	e.call("POST", "/api/v1/me/contact-methods", e.token, map[string]any{"kind": "sms", "address": "+15551234567"}, 201, &c)
	if c.Address != "…4567" || strings.Contains(c.Address, "555123") {
		t.Fatalf("address not masked: %q", c.Address)
	}
	var l struct {
		ContactMethods []struct{ ID, Kind, Address string } `json:"contact_methods"`
	}
	e.call("GET", "/api/v1/me/contact-methods", e.token, nil, 200, &l)
	if len(l.ContactMethods) != 8 { // the seeded sms method, six chat/webhook methods, and the one just added
		t.Fatalf("%+v", l)
	}
	for _, m := range l.ContactMethods {
		if strings.Contains(m.Address, "+1555") {
			t.Fatalf("address leaked: %+v", m)
		}
	}
	// Another user in the same org cannot see or delete it.
	_, otherTok := e.newResponder()
	var l2 struct {
		ContactMethods []struct{ ID string } `json:"contact_methods"`
	}
	e.call("GET", "/api/v1/me/contact-methods", otherTok, nil, 200, &l2)
	if len(l2.ContactMethods) != 0 {
		t.Fatal("another user's contact methods are visible")
	}
	e.call("DELETE", "/api/v1/me/contact-methods/"+c.ID, otherTok, nil, 404, nil)
	e.call("DELETE", "/api/v1/me/contact-methods/"+c.ID, e.token, nil, 200, nil)
}

func TestPushIsNeverTheOnlyContactMethod(t *testing.T) {
	e := newEnv(t)
	e.orgHeader = true
	ctx := context.Background()
	uid, tok := e.newResponder()
	mk := func(kind, addr string) string {
		var c struct{ ID string }
		e.call("POST", "/api/v1/me/contact-methods", tok, map[string]any{"kind": kind, "address": addr}, 201, &c)
		return c.ID
	}
	push := mk("push", "abcdefghijklmnop0123")
	mail := mk("email", "me@example.test")
	// Push first, with nothing else configured: refused.
	e.call("POST", "/api/v1/me/notification-rules", tok, map[string]any{"contact_method_id": push}, 400, nil)
	var r1, r2 struct{ ID string }
	e.call("POST", "/api/v1/me/notification-rules", tok, map[string]any{"contact_method_id": mail}, 201, &r1)
	e.call("POST", "/api/v1/me/notification-rules", tok, map[string]any{"contact_method_id": push}, 201, &r2)
	// Removing the last non-push rule while push remains: refused. Removing push first: fine.
	e.call("DELETE", "/api/v1/me/notification-rules/"+r1.ID, tok, nil, 400, nil)
	e.call("DELETE", "/api/v1/me/notification-rules/"+r2.ID, tok, nil, 200, nil)
	// An org-scoped plan is judged on its own: a default email rule does not make an org-only push rule legal.
	e.call("POST", "/api/v1/me/notification-rules", tok, map[string]any{"contact_method_id": push, "scope": "org"}, 400, nil)
	var plan []tenancy.PlanStep
	if err := e.store.InTenant(ctx, e.org, uid, func(tx tenancy.TenantTx) (err error) {
		plan, err = tx.EffectivePlan(ctx, uid)
		return
	}); err != nil {
		t.Fatal(err)
	}
	if len(plan) != 1 || plan[0].Kind != "email" {
		t.Fatalf("plan %+v", plan)
	}
}
