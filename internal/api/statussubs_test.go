package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func (e *env) seedSubscriber(pageID, channel, addr string, confirmed bool) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `INSERT INTO status_subscriber (org_id, page_id, channel, address, confirmed_at) VALUES ($1::uuid,$2::uuid,$3,$4, CASE WHEN $5 THEN now() END)`,
			e.org, pageID, channel, addr, confirmed); err != nil {
			e.t.Fatal(err)
		}
	})
}

func TestUpdatesGoToConfirmedSubscribersOnlyInTheirOwnChannelsWords(t *testing.T) {
	e := newEnv(t)
	pageID, _ := e.subPage(true, true)
	e.seedSubscriber(pageID, "email", "ann@example.test", true)
	e.seedSubscriber(pageID, "sms", "+15551234567", true)
	e.seedSubscriber(pageID, "email", "pending@example.test", false)

	var post struct{ ID string }
	e.call("POST", "/api/v1/status-pages/"+pageID+"/posts", e.token, map[string]any{"title": "Database slow", "body": strings.Repeat("Details. ", 400)}, 201, &post)
	if n := e.queuedFor(pageID, "status_update"); n != 2 {
		t.Fatalf("one message per confirmed subscriber, none for the pending one: %d", n)
	}
	got := map[string]string{}
	for _, d := range e.deliver(true, "https://od.test") {
		got[d.Address] = d.Message.Body
		if d.Message.Urgency != "low" || d.Message.UnsubscribeURL == "" {
			t.Fatalf("%+v", d.Message)
		}
	}
	mail, text := got["ann@example.test"], got["+15551234567"]
	if !strings.Contains(mail, "Acme Status\nInvestigating: Database slow\n\nDetails.") || !strings.Contains(mail, "Unsubscribe: https://od.test/status/") {
		t.Fatalf("email:\n%s", mail)
	}
	if !strings.HasPrefix(text, "Acme Status: Database slow (Investigating) Stop: https://") || strings.Contains(text, "Details.") {
		t.Fatalf("sms: %s", text)
	}
	if got["pending@example.test"] != "" {
		t.Fatal("a pending subscriber was written to")
	}

	// A move to the next stage tells people; an edit of the words alone, or setting the same stage, does not.
	patch := func(body map[string]any) {
		e.call("PATCH", "/api/v1/status-pages/"+pageID+"/posts/"+post.ID, e.token, body, 200, nil)
	}
	// The queue de-duplicates within a second, so let one pass or a wrongly sent message would go unseen.
	time.Sleep(1100 * time.Millisecond)
	patch(map[string]any{"body": "More detail."})
	patch(map[string]any{"state": "investigating"})
	if n := e.queuedFor(pageID, "status_update"); n != 2 {
		t.Fatalf("an edit or an unchanged stage sent messages: %d", n)
	}
	patch(map[string]any{"state": "resolved"})
	if n := e.queuedFor(pageID, "status_update"); n != 4 {
		t.Fatalf("resolving did not notify: %d", n)
	}
	var subjects []string
	for _, d := range e.deliver(true, "https://od.test") {
		subjects = append(subjects, d.Message.Subject)
	}
	if len(subjects) != 2 || !strings.Contains(subjects[0], "(Resolved)") {
		t.Fatalf("%v", subjects)
	}
	// A bad stage is refused and notifies nobody.
	e.call("PATCH", "/api/v1/status-pages/"+pageID+"/posts/"+post.ID, e.token, map[string]any{"state": "exploded"}, 400, nil)
	if n := e.queuedFor(pageID, "status_update"); n != 4 {
		t.Fatalf("%d", n)
	}
	e.call("PATCH", "/api/v1/status-pages/"+pageID+"/posts/00000000-0000-0000-0000-000000000000", e.token, map[string]any{"state": "resolved"}, 404, nil)

	// An unpublished page tells nobody, even though people subscribed while it was public.
	e.call("POST", "/api/v1/status-pages/"+pageID+"/publish", e.token, map[string]any{"published": false}, 200, nil)
	e.call("POST", "/api/v1/status-pages/"+pageID+"/posts", e.token, map[string]any{"title": "Quiet"}, 201, nil)
	if n := e.queuedFor(pageID, "status_update"); n != 4 {
		t.Fatalf("an unpublished page sent updates: %d", n)
	}
}

func TestSubscriberAdministration(t *testing.T) {
	e := newEnv(t)
	b := newEnv(t)
	pageID, _ := e.subPage(false, false)
	_, responder := e.newResponder()
	viewer := e.viewerToken()
	url := "/api/v1/status-pages/" + pageID + "/subscriptions"

	e.call("PUT", url, e.token, map[string]any{}, 400, nil)
	e.call("PUT", url, e.token, "nope", 400, nil)
	e.call("PUT", url, responder, map[string]any{"email": true}, 403, nil)
	e.call("PUT", url, viewer, map[string]any{"email": true}, 403, nil)
	b.call("PUT", url, b.token, map[string]any{"email": true}, 404, nil)
	e.call("PUT", "/api/v1/status-pages/00000000-0000-0000-0000-000000000000/subscriptions", e.token, map[string]any{"email": true}, 404, nil)
	var set struct{ Email, SMS bool }
	e.call("PUT", url, e.token, map[string]any{"email": true}, 200, &set)
	if !set.Email || set.SMS {
		t.Fatalf("%+v", set)
	}
	e.call("PUT", url, e.token, map[string]any{"sms": true}, 200, &set) // email is left as it was
	if !set.Email || !set.SMS {
		t.Fatalf("%+v", set)
	}

	e.seedSubscriber(pageID, "email", "a@example.test", true)
	e.seedSubscriber(pageID, "email", "b@example.test", false)
	e.seedSubscriber(pageID, "sms", "+15551230000", true)
	var pages struct {
		Pages []struct {
			ID            string `json:"id"`
			Subscriptions struct {
				Email, SMS         bool
				Confirmed, Pending int
			}
		} `json:"status_pages"`
		Available bool `json:"subscribers_available"`
	}
	e.call("GET", "/api/v1/status-pages", e.token, nil, 200, &pages)
	if len(pages.Pages) != 1 || pages.Pages[0].Subscriptions.Confirmed != 2 || pages.Pages[0].Subscriptions.Pending != 1 || !pages.Pages[0].Subscriptions.Email || !pages.Pages[0].Subscriptions.SMS {
		t.Fatalf("%+v", pages)
	}
	if pages.Available {
		t.Fatal("subscribers_available reported without a signing secret")
	}
	e.s.StatusSubscribers = true
	e.call("GET", "/api/v1/status-pages", e.token, nil, 200, &pages)
	if !pages.Available {
		t.Fatal("subscribers_available not reported")
	}

	var list struct {
		Subscribers []struct {
			ID, Channel, Address string
			ConfirmedAt          *string `json:"confirmed_at"`
		}
	}
	e.call("GET", "/api/v1/status-pages/"+pageID+"/subscribers", e.token, nil, 200, &list)
	if len(list.Subscribers) != 3 {
		t.Fatalf("%+v", list)
	}
	e.call("GET", "/api/v1/status-pages/"+pageID+"/subscribers?limit=2", e.token, nil, 200, &list)
	if len(list.Subscribers) != 2 {
		t.Fatalf("limit: %d", len(list.Subscribers))
	}
	e.call("GET", "/api/v1/status-pages/"+pageID+"/subscribers?limit=2&offset=2", e.token, nil, 200, &list)
	if len(list.Subscribers) != 1 {
		t.Fatalf("offset: %d", len(list.Subscribers))
	}
	// Customers' addresses are for people who manage the page.
	e.call("GET", "/api/v1/status-pages/"+pageID+"/subscribers", responder, nil, 403, nil)
	e.call("GET", "/api/v1/status-pages/"+pageID+"/subscribers", viewer, nil, 403, nil)
	b.call("GET", "/api/v1/status-pages/"+pageID+"/subscribers", b.token, nil, 404, nil)

	e.call("GET", "/api/v1/status-pages/"+pageID+"/subscribers", e.token, nil, 200, &list)
	victim := list.Subscribers[0].ID
	e.call("DELETE", "/api/v1/status-pages/"+pageID+"/subscribers/"+victim, responder, nil, 403, nil)
	b.call("DELETE", "/api/v1/status-pages/"+pageID+"/subscribers/"+victim, b.token, nil, 404, nil)
	otherPage, _ := e.subPage(true, false)
	e.call("DELETE", "/api/v1/status-pages/"+otherPage+"/subscribers/"+victim, e.token, nil, 404, nil) // not through another page
	e.call("DELETE", "/api/v1/status-pages/"+pageID+"/subscribers/"+victim, e.token, nil, 200, nil)
	e.call("DELETE", "/api/v1/status-pages/"+pageID+"/subscribers/"+victim, e.token, nil, 404, nil)
	e.call("DELETE", "/api/v1/status-pages/"+pageID+"/subscribers/not-a-uuid", e.token, nil, 404, nil)
	if len(e.subscribers(pageID)) != 2 {
		t.Fatal("exactly one subscriber should be gone")
	}
}

func TestSubscribersBelongToTheirOrganizationEverywhere(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	pageID, _ := a.subPage(true, false)
	a.seedSubscriber(pageID, "email", "a@example.test", true)
	var pages struct {
		Pages []struct{ ID string } `json:"status_pages"`
	}
	b.call("GET", "/api/v1/status-pages", b.token, nil, 200, &pages)
	if len(pages.Pages) != 0 {
		t.Fatal("org B sees org A's pages")
	}
	bPage, _ := b.subPage(true, false)
	b.call("POST", "/api/v1/status-pages/"+bPage+"/posts", b.token, map[string]any{"title": "x"}, 201, nil)
	if n := a.queuedFor(pageID, "status_update"); n != 0 {
		t.Fatalf("a post in org B notified org A's subscribers: %d", n)
	}
}
