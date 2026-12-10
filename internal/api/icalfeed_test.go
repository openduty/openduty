package api

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func (e *env) feedURL(tok string) string {
	e.t.Helper()
	var out struct{ URL string }
	e.call("POST", "/api/v1/me/ical", tok, nil, 201, &out)
	if !strings.HasSuffix(out.URL, ".ics") || !strings.Contains(out.URL, "/ical/") {
		e.t.Fatalf("address: %q", out.URL)
	}
	return out.URL[strings.Index(out.URL, "/ical/"):]
}

func (e *env) fetchFeed(path string) (int, http.Header, string) {
	e.t.Helper()
	resp, err := http.Get(e.srv.URL + path)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

func TestCalendarFeedShowsOnlyMyShiftsAndRotationRevokesTheOldAddress(t *testing.T) {
	e := newEnv(t)
	r := e.newRotation()
	var st struct{ Enabled bool }
	e.call("GET", "/api/v1/me/ical", e.token, nil, 200, &st)
	if st.Enabled {
		t.Fatal("no address exists until one is made")
	}
	path := e.feedURL(e.token)
	e.call("GET", "/api/v1/me/ical", e.token, nil, 200, &st)
	if !st.Enabled {
		t.Fatal("enabled after creating")
	}

	code, h, body := e.fetchFeed(path)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if ct := h.Get("Content-Type"); !strings.HasPrefix(ct, "text/calendar") {
		t.Fatal(ct)
	}
	if cc := h.Get("Cache-Control"); !strings.Contains(cc, "private") || !strings.Contains(cc, "max-age=300") {
		t.Fatal(cc)
	}
	if h.Get("Referrer-Policy") != "no-referrer" || h.Get("X-Robots-Tag") != "noindex" {
		t.Fatal("the address must not leak through referrers or search engines")
	}
	if !strings.HasPrefix(body, "BEGIN:VCALENDAR\r\n") || !strings.Contains(body, "SUMMARY:On call: ") {
		t.Fatalf("%s", body)
	}
	// A daily two-person rotation gives the owner about every other day; the responder's days must not appear.
	mine, theirs := 0, 0
	for _, s := range e.shifts(r.sched, 14) {
		if s.UserID == e.user {
			mine++
		} else {
			theirs++
			if strings.Contains(body, "DTSTART:"+s.Start.UTC().Format("20060102T150405Z")) {
				t.Fatalf("someone else's shift is in my calendar: %v", s.Start)
			}
		}
	}
	if mine == 0 || theirs == 0 || strings.Count(body, "BEGIN:VEVENT") < mine-1 {
		t.Fatalf("mine=%d theirs=%d events=%d", mine, theirs, strings.Count(body, "BEGIN:VEVENT"))
	}

	// The stored value is a hash: the address cannot be read back from the server.
	e.call("GET", "/api/v1/me/ical", e.token, nil, 200, &struct{ URL string }{})
	var leaked string
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT encode(token_hash, 'hex') FROM ical_token WHERE user_id = $1::uuid`, e.user).Scan(&leaked)
	})
	tok := strings.TrimSuffix(strings.TrimPrefix(path, "/ical/"), ".ics")
	if leaked == "" || strings.Contains(leaked, tok) {
		t.Fatal("token stored in the clear")
	}

	// Making a new address revokes the old one.
	path2 := e.feedURL(e.token)
	if path2 == path {
		t.Fatal("a new address must differ")
	}
	if c, _, _ := e.fetchFeed(path); c != 404 {
		t.Fatalf("the old address still works: %d", c)
	}
	if c, _, _ := e.fetchFeed(path2); c != 200 {
		t.Fatalf("the new one: %d", c)
	}
	e.call("DELETE", "/api/v1/me/ical", e.token, nil, 200, nil)
	if c, _, _ := e.fetchFeed(path2); c != 404 {
		t.Fatalf("revoked address still works: %d", c)
	}
	e.call("GET", "/api/v1/me/ical", e.token, nil, 200, &st)
	if st.Enabled {
		t.Fatal("disabled after revoking")
	}
	e.call("DELETE", "/api/v1/me/ical", e.token, nil, 200, nil) // revoking twice is harmless
}

func TestCalendarFeedRejectsJunkAndSeesOnlyItsOwner(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	pa := a.feedURL(a.token)
	pb := b.feedURL(b.token)
	if pa == pb {
		t.Fatal("two people share an address")
	}
	tokA := strings.TrimSuffix(strings.TrimPrefix(pa, "/ical/"), ".ics")
	for name, p := range map[string]string{
		"no extension":     "/ical/" + tokA,
		"wrong extension":  "/ical/" + tokA + ".ical",
		"short":            "/ical/abc.ics",
		"padded":           "/ical/" + tokA + "AA.ics",
		"one char changed": "/ical/" + flip(tokA) + ".ics",
		"punctuation":      "/ical/" + strings.Repeat("!", 43) + ".ics",
		"sql":              "/ical/" + strings.Repeat("'", 43) + ".ics",
		"empty":            "/ical/.ics",
	} {
		if c, _, body := a.fetchFeed(p); c != 404 {
			t.Errorf("%s: %d %q", name, c, body)
		}
	}
	// An address works with no login, and does not accept a login in its place.
	req, _ := http.NewRequest("GET", a.srv.URL+pa, nil)
	req.Header.Set("Authorization", "Bearer "+b.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || strings.Contains(string(body), "Owner B") {
		t.Fatalf("%d", resp.StatusCode)
	}
}

func flip(s string) string {
	c := byte('A')
	if s[0] == 'A' {
		c = 'B'
	}
	return string(c) + s[1:]
}

func TestCalendarFeedIsEmptyNotMissingWithoutShiftsAndGoneAfterLeaving(t *testing.T) {
	e := newEnv(t)
	resp, tok := e.newResponder()
	path := e.feedURL(tok)
	code, _, body := e.fetchFeed(path)
	if code != 200 || strings.Contains(body, "BEGIN:VEVENT") || !strings.Contains(body, "END:VCALENDAR") {
		t.Fatalf("a person with no shifts gets a valid empty calendar: %d %s", code, body)
	}
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `DELETE FROM membership WHERE user_id = $1::uuid`, resp); err != nil {
			t.Fatal(err)
		}
	})
	if c, _, _ := e.fetchFeed(path); c != 404 {
		t.Fatalf("someone who left the organization keeps their calendar: %d", c)
	}
}

func TestCalendarFeedCoversTheLastWeekAndNoMore(t *testing.T) {
	e := newEnv(t)
	var sch struct{ ID string }
	e.call("POST", "/api/v1/schedules", e.token, ruleBody{"name": "Old", "timezone": "UTC"}, 201, &sch)
	e.ownerExec(func(c *pgx.Conn) {
		ctx := context.Background()
		for _, d := range [][2]string{{"-20 days", "-19 days"}, {"-6 days", "-5 days"}, {"+3 days", "+4 days"}} {
			if _, err := c.Exec(ctx, `INSERT INTO shift (org_id, schedule_id, user_id, starts_at_utc, ends_at_utc, source) VALUES ($1::uuid,$2::uuid,$3::uuid, now() + $4::interval, now() + $5::interval, 'layer')`, e.org, sch.ID, e.user, d[0], d[1]); err != nil {
				t.Fatal(err)
			}
		}
	})
	_, _, body := e.fetchFeed(e.feedURL(e.token))
	if n := strings.Count(body, "BEGIN:VEVENT"); n != 2 {
		t.Fatalf("a shift from 20 days ago is left out, the last week's and the coming one are in: %d events\n%s", n, body)
	}
	_ = time.Now
}
