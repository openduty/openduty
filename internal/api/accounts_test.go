package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/notify"
)

func TestInviteAndRecovery(t *testing.T) {
	e := newEnv(t)
	// Keep persisted per-IP rate counters independent across test runs.
	e.s.Signer.Secret = []byte(uniq("recovery"))
	_, existing, member := e.newMember("viewer")
	invite := func(email string) string {
		var result struct{ URL string }
		e.call("POST", "/api/v1/members/invites", e.token, map[string]string{"email": email, "role": "responder"}, 201, &result)
		_, token, ok := strings.Cut(result.URL, "#invite=")
		if !ok {
			t.Fatal("no invitation")
		}
		return token
	}
	e.call("POST", "/api/v1/members/invites", member, nil, 403, nil)
	e.call("POST", "/api/v1/members/invites", e.token, map[string]string{"email": existing, "role": "owner"}, 400, nil)
	email := uniq("invited") + "@x.test"
	accept := map[string]any{"token": invite(email), "name": "Invited", "password": "old-password"}
	token := invite(email)
	e.call("POST", "/api/v1/auth/invite", "", accept, 400, nil)
	accept["token"] = token
	e.call("POST", "/api/v1/auth/invite", "", accept, 200, nil)
	e.call("POST", "/api/v1/auth/invite", "", accept, 400, nil)
	login := func(p string) string {
		var result struct{ Token string }
		e.call("POST", "/api/v1/auth/login", "", map[string]string{"email": email, "password": p}, 200, &result)
		return result.Token
	}
	session := login("old-password")
	var me struct{ Role string }
	e.call("GET", "/api/v1/me", session, nil, 200, &me)
	if me.Role != "responder" {
		t.Fatal(me.Role)
	}
	accept["token"] = invite(existing)
	e.call("POST", "/api/v1/auth/invite", "", accept, 400, nil)
	accept["existing"] = true
	e.call("POST", "/api/v1/auth/invite", session, accept, 400, nil)
	e.call("POST", "/api/v1/auth/invite", member, accept, 200, nil)
	e.call("POST", "/api/v1/me/password", session, map[string]string{"current": "wrong", "password": "new-password"}, 400, nil)
	e.call("POST", "/api/v1/me/password", session, map[string]string{"current": "old-password", "password": "new-password"}, 204, nil)
	e.call("GET", "/api/v1/me", session, nil, 401, nil)
	session = login("new-password")
	for _, address := range []string{"unknown@x.test", email} {
		e.call("POST", "/api/v1/auth/forgot-password", "", map[string]string{"email": address}, 202, nil)
	}
	worker := notify.Worker{ID: "recovery", Store: e.store, ClaimPool: e.claim, Notifiers: map[string]notify.Notifier{"email": e.fake}, Cfg: notify.Config{BaseURL: e.s.BaseURL}}
	if _, err := worker.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var link string
	for _, d := range e.fake.got {
		if d.Address == email {
			link = d.Message.ViewURL
		}
	}
	_, reset, ok := strings.Cut(link, "#reset=")
	if !ok {
		t.Fatal("no reset link")
	}
	body := map[string]string{"token": reset, "password": "third-password"}
	e.call("POST", "/api/v1/auth/reset-password", "", body, 204, nil)
	e.call("POST", "/api/v1/auth/reset-password", "", body, 400, nil)
	e.call("GET", "/api/v1/me", session, nil, 401, nil)
	session = login("third-password")
	if err := e.store.OperatorResetPassword(context.Background(), email, "operator-password"); err != nil {
		t.Fatal(err)
	}
	e.call("GET", "/api/v1/me", session, nil, 401, nil)
	login("operator-password")
}

func TestBrowserSession(t *testing.T) {
	e := newEnv(t)
	h := e.s.Handler()
	call := func(path, method, body, origin string, c *http.Cookie, header bool, want int) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://od.test/api/v1/"+path, strings.NewReader(body))
		if c != nil {
			r.AddCookie(c)
		}
		if header {
			r.Header.Set("X-OpenDuty-Web", "1")
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s got %d want %d", path, w.Code, want)
		}
		return w
	}
	w := call("auth/login", "POST", `{"email":"`+e.email+`","password":"correct-horse-1"}`, "", nil, true, 200)
	c := w.Result().Cookies()[0]
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.MaxAge <= 0 || strings.Contains(w.Body.String(), c.Value) {
		t.Fatal("invalid cookie response")
	}
	call("me", "GET", "", "", c, true, 200)
	call("me/password", "POST", "{}", "", c, false, 401)
	call("auth/logout", "POST", "", "https://bad.test", c, true, 403)
	call("me", "GET", "", "", c, true, 200)
	call("auth/logout", "POST", "", "https://od.test", c, true, 204)
	call("me", "GET", "", "", c, true, 401)
}

func TestContactDelivery(t *testing.T) {
	e := newEnv(t)
	var contact struct{ ID string }
	e.call("POST", "/api/v1/me/contact-methods", e.token, map[string]string{"kind": "sms", "address": "+15559876543"}, 201, &contact)
	path := "/api/v1/me/contact-methods/" + contact.ID + "/test"
	_, _, other := e.newMember("viewer")
	e.call("POST", path, other, nil, 404, nil)
	worker := notify.Worker{ID: "contact", Store: e.store, ClaimPool: e.claim, Notifiers: map[string]notify.Notifier{"sms": e.fake}}
	for _, want := range []string{"sent", "failed"} {
		var queued struct{ ID string }
		e.call("POST", path, e.token, nil, 202, &queued)
		if _, err := worker.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		var result struct{ State, Error string }
		e.call("GET", path+"/"+queued.ID, other, nil, 404, nil)
		e.call("GET", path+"/"+queued.ID, e.token, nil, 200, &result)
		if result.State != want || (want == "failed" && !strings.Contains(result.Error, "no adapter")) {
			t.Fatalf("%+v", result)
		}
		worker.Notifiers = nil
	}
	if len(e.fake.got) == 0 || e.fake.got[0].Message.AckToken != "" {
		t.Fatal("expected a real, actionless test")
	}
}
