package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/notify"
	"github.com/openduty/openduty/internal/timerq"
)

func TestLifecycleSubscription(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	a.store.SetSigningSecret([]byte("test-secret"))
	path := "/api/v1/incident-webhooks"
	var hook struct{ ID, Secret string }
	a.call("POST", path, a.token, ruleBody{"url": "https://127.0.0.1/"}, 400, nil)
	a.call("POST", path, a.token, ruleBody{"url": "https://hooks.example.org/events", "service_id": b.svc}, 400, nil)
	a.call("POST", path, a.token, ruleBody{"url": "https://hooks.example.org/events", "service_id": a.svc}, 201, &hook)
	if hook.Secret == "" {
		t.Fatal("missing secret")
	}
	if strings.Contains(string(a.call("GET", path, a.token, nil, 200, nil)), hook.Secret) {
		t.Fatal("secret returned again")
	}
	b.enqueue(trigger(b.svcTok, "other"), 202)
	a.enqueue(trigger(a.svcTok, "ours"), 202)
	incidentID := a.openIncidents()[0].ID
	a.call("POST", "/api/v1/incidents/"+incidentID+"/notes", a.token, ruleBody{"text": "investigating"}, 201, nil)
	a.call("POST", "/api/v1/incidents/"+incidentID+"/route", a.token, ruleBody{"kind": "user", "target_id": a.user, "request_id": incidentID}, 202, nil)
	for _, action := range []string{"acknowledge", "resolve"} {
		a.enqueue(ruleBody{"event_action": action, "dedup_key": "ours", "routing_key": a.svcTok}, 202)
	}
	path += "/" + hook.ID
	var list struct {
		Deliveries []struct{ ID, Event, State string }
	}
	a.call("GET", path+"/deliveries", a.token, nil, 200, &list)
	if len(list.Deliveries) != 5 {
		t.Fatal(list)
	}
	for _, d := range list.Deliveries {
		if d.State != "pending" {
			t.Fatal(d)
		}
	}
	for _, want := range []string{"triggered", "acknowledged", "escalated", "resolved", "note_added"} {
		found := false
		for _, d := range list.Deliveries {
			found = found || d.Event == want
		}
		if !found {
			t.Fatal(want, list)
		}
	}
	id := list.Deliveries[0].ID
	a.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(t.Context(), "UPDATE notification SET state='failed' WHERE id=$1", id); err != nil {
			t.Fatal(err)
		}
	})
	replay := path + "/deliveries/" + id + "/replay"
	b.call("POST", replay, b.token, nil, 404, nil)
	a.call("POST", replay, a.token, nil, 202, nil)
	a.call("POST", replay, a.token, nil, 404, nil)
	a.call("DELETE", path, a.token, nil, 200, nil)
	if a.count("SELECT count(*) FROM notification WHERE org_id=$1 AND purpose='lifecycle' AND state='cancelled'", a.org) != 5 {
		t.Fatal("not cancelled")
	}
}

func TestMailedInvite(t *testing.T) {
	e := newEnv(t)
	e.s.Signer.Secret = []byte(uniq("invitation"))
	e.store.SetSigningSecret(e.s.Signer.Secret)
	path := "/api/v1/members/invites"
	email := uniq("invite") + "@x.test"
	var invite struct{ ID, URL string }
	for i := range 2 {
		e.call("POST", path, e.token, ruleBody{"email": email, "role": "viewer", "send_email": true}, 201, &invite)
		if invite.URL != "" || invite.ID == "" {
			t.Fatal("unexpected response")
		}
		if i == 0 {
			e.call("DELETE", "/api/v1/member-invites/"+invite.ID, e.token, nil, 200, nil)
		}
	}
	worker := notify.Worker{ID: "email", Store: e.store, ClaimPool: e.claim, Notifiers: map[string]notify.Notifier{"email": e.fake}, Cfg: notify.Config{BaseURL: e.s.BaseURL}}
	worker.Notifiers["email"] = retryMail{}
	if _, err := worker.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.ownerExec(func(c *pgx.Conn) {
		tag, err := c.Exec(t.Context(), "UPDATE notification SET claimed_until=now() WHERE purpose='member_invite' AND state='pending' AND attempts=1 AND org_id=$1", e.org)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatal(tag, err)
		}
	})
	worker.Notifiers["email"] = e.fake
	if _, err := worker.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(e.fake.got) != 1 || e.fake.got[0].Address != email || !strings.Contains(e.fake.got[0].Message.ViewURL, "#invite=odi_") {
		t.Fatal("missing email")
	}
	e.call("DELETE", "/api/v1/member-invites/"+invite.ID, e.token, nil, 200, nil)
	_, token, _ := strings.Cut(e.fake.got[0].Message.ViewURL, "#invite=")
	e.call("POST", "/api/v1/auth/invite", "", ruleBody{"token": token, "name": "X", "password": "testing1234"}, 400, nil)
}

func TestIncidentRoute(t *testing.T) {
	e := newEnv(t)
	_, responder := e.newResponder()
	id := e.freshIncident()
	leased, err := timerq.Claim(t.Context(), e.claim, "old-worker", 10, time.Minute)
	if err != nil || len(leased) == 0 {
		t.Fatal(leased, err)
	}
	path := "/api/v1/incidents/" + id + "/route"
	req := ruleBody{"kind": "user", "target_id": e.user, "request_id": id}
	for range 2 {
		e.call("POST", path, responder, req, 202, nil)
	}
	if e.count("SELECT count(*) FROM timer WHERE subject_id=$1 AND kind='escalate' AND lease_token IS NOT NULL", id) != 0 {
		t.Fatal("lease still valid")
	}
	if e.count("SELECT count(*) FROM incident_event WHERE incident_id=$1 AND kind='manual_route'", id) != 1 {
		t.Fatal("duplicate")
	}
	req["kind"] = "policy"
	req["target_id"] = e.policy
	e.call("POST", path, responder, req, 409, nil)
	req["request_id"] = e.user
	e.call("POST", path, responder, req, 202, nil)
	e.call("POST", path, responder, ruleBody{"kind": "next", "request_id": e.svc}, 202, nil)
	if e.count("SELECT count(*) FROM timer WHERE subject_id=$1 AND kind='escalate'", id) != 1 || e.count("SELECT count(*) FROM notification WHERE incident_id=$1 AND state='pending'", id) != 0 {
		t.Fatal("old work remained")
	}
	worker := timerq.Worker{Store: e.store, ID: "manual", ClaimPool: e.claim, Handlers: e.s.Engine.Handlers()}
	if _, err := worker.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.call("POST", path, responder, ruleBody{"kind": "next", "request_id": e.policy}, 202, nil)
	if _, err := worker.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e.count("SELECT count(*) FROM notification WHERE incident_id=$1 AND step_index=1 AND state='pending'", id) != 1 {
		t.Fatal("second step did not page immediately")
	}
	e.call("POST", path, responder, ruleBody{"kind": "next", "request_id": e.org}, 409, nil)
	for i, action := range []string{"ack", "ack", "resolve"} {
		var got struct{ Results map[string]string }
		e.call("POST", "/api/v1/incidents/bulk", responder, ruleBody{"action": action, "ids": []string{id, id, e.user, "bad"}}, 200, &got)
		if got.Results[e.user] != "not_found" || got.Results["bad"] != "invalid" || got.Results[id] != []string{"acknowledged", "unchanged", "resolved"}[i] {
			t.Fatal(got)
		}
	}
	if e.count("SELECT count(*) FROM incident_event WHERE incident_id=$1 AND kind IN ('acknowledged','resolved')", id) != 2 {
		t.Fatal("bad timeline")
	}
}

type retryMail struct{}

func (retryMail) Kind() string { return "email" }
func (retryMail) Send(context.Context, notify.Delivery) (string, error) {
	return "", errors.New("temporary failure")
}

func TestMailedInviteSSO(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	a.s.Signer.Secret = []byte(uniq("sso"))
	a.s.DisablePasswordLogin = true
	a.call("POST", "/api/v1/auth/forgot-password", "", ruleBody{"email": a.email}, 202, nil)
	a.call("POST", "/api/v1/auth/reset-password", "", ruleBody{}, 403, nil)
	if a.count("SELECT count(*) FROM notification WHERE purpose='password_reset' AND org_id=$1", a.org) != 0 {
		t.Fatal("password reset sent")
	}
	var out struct{ URL, ID string }
	for i := range 2 {
		a.call("POST", "/api/v1/members/invites", a.token, ruleBody{"email": b.email, "role": "responder"}, 201, &out)
		_, token, _ := strings.Cut(out.URL, "#invite=")
		a.call("POST", "/api/v1/auth/invite", "", ruleBody{"name": "new", "token": token, "password": "long-password"}, 400, nil)
		want := 200
		if i == 0 {
			a.ownerExec(func(c *pgx.Conn) {
				if _, err := c.Exec(t.Context(), "UPDATE member_invite SET expires_at=now() WHERE id=$1", out.ID); err != nil {
					t.Fatal(err)
				}
			})
			want = 400
		}
		a.call("POST", "/api/v1/auth/invite", b.token, ruleBody{"existing": true, "token": token}, want, nil)
	}
	if a.count("SELECT count(*) FROM audit_log WHERE action='member_invite.accept' AND subject=$1", out.ID) != 1 {
		t.Fatal("missing acceptance audit")
	}
	a.orgHeader = true
	b.orgHeader = true
	a.call("GET", "/api/v1/me", b.token, nil, 200, nil)
	b.call("GET", "/api/v1/me", b.token, nil, 200, nil)
}
