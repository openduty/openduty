package api

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func (e *env) contact(tok, kind, addr string) string {
	e.t.Helper()
	var c struct{ ID string }
	e.call("POST", "/api/v1/me/contact-methods", tok, map[string]any{"kind": kind, "address": addr}, 201, &c)
	return c.ID
}

type reminderPref struct {
	Enabled bool   `json:"enabled"`
	Minutes int    `json:"minutes_before"`
	Method  string `json:"contact_method_id"`
	Kind    string `json:"kind"`
}

func (e *env) pref(tok string) (p reminderPref) {
	e.t.Helper()
	e.call("GET", "/api/v1/me/shift-reminder", tok, nil, 200, &p)
	return
}

func TestShiftReminderSettingsAreValidatedAndPrivate(t *testing.T) {
	e := newEnv(t)
	if e.pref(e.token).Enabled {
		t.Fatal("off until set")
	}
	mail := e.contact(e.token, "email", "me@example.test")
	sms := e.contact(e.token, "sms", "+15551234567")
	voice := e.contact(e.token, "voice", "+15551234567")
	_, other := e.newResponder()
	theirs := e.contact(other, "email", "them@example.test")
	url := "/api/v1/me/shift-reminder"
	put := func(body map[string]any, want int) []byte { return e.call("PUT", url, e.token, body, want, nil) }

	put(map[string]any{"minutes_before": 60}, 400)
	put(map[string]any{"contact_method_id": mail}, 400)
	put(map[string]any{"minutes_before": 4, "contact_method_id": mail}, 400)
	put(map[string]any{"minutes_before": 2881, "contact_method_id": mail}, 400)
	put(map[string]any{"minutes_before": 5, "contact_method_id": mail}, 200)
	put(map[string]any{"minutes_before": 2880, "contact_method_id": mail}, 200)
	if b := put(map[string]any{"minutes_before": 60, "contact_method_id": voice}, 400); !strings.Contains(string(b), "voice") {
		t.Fatalf("a phone call is not a reminder channel: %s", b)
	}
	if b := put(map[string]any{"minutes_before": 60, "contact_method_id": theirs}, 400); !strings.Contains(string(b), "your contact methods") {
		t.Fatalf("someone else's contact method must be refused: %s", b)
	}
	put(map[string]any{"minutes_before": 60, "contact_method_id": "not-a-uuid"}, 400)
	put(map[string]any{"minutes_before": 60, "contact_method_id": "00000000-0000-0000-0000-000000000000"}, 400)
	e.call("PUT", url, e.token, "not an object", 400, nil)

	put(map[string]any{"minutes_before": 90, "contact_method_id": sms}, 200)
	if p := e.pref(e.token); !p.Enabled || p.Minutes != 90 || p.Method != sms || p.Kind != "sms" {
		t.Fatalf("%+v", p)
	}
	put(map[string]any{"minutes_before": 30, "contact_method_id": mail}, 200) // replaces
	if p := e.pref(e.token); p.Minutes != 30 || p.Method != mail || p.Kind != "email" {
		t.Fatalf("%+v", p)
	}
	if e.pref(other).Enabled {
		t.Fatal("one person's setting is visible to another")
	}

	// Removing the contact method switches the reminder off with it.
	e.call("DELETE", "/api/v1/me/contact-methods/"+mail, e.token, nil, 200, nil)
	if e.pref(e.token).Enabled {
		t.Fatal("a reminder must not outlive its contact method")
	}
	put(map[string]any{"minutes_before": 30, "contact_method_id": sms}, 200)
	e.call("DELETE", url, e.token, nil, 200, nil)
	if e.pref(e.token).Enabled {
		t.Fatal("off after delete")
	}
	e.call("DELETE", url, e.token, nil, 200, nil) // twice is harmless

	// Any member can use it, including a viewer who is on a rota.
	v := e.viewerToken()
	vm := e.contact(v, "email", "v@example.test")
	e.call("PUT", url, v, map[string]any{"minutes_before": 15, "contact_method_id": vm}, 200, nil)

	// Another organization sees none of it.
	b := newEnv(t)
	if b.pref(b.token).Enabled {
		t.Fatal("tenant leak")
	}
}

// remEnv is one person with a reminder set and a schedule to put shifts on.
type remEnv struct {
	e           *env
	sched, user string
	tok         string
}

func (e *env) remSetup(minutes int) remEnv {
	e.t.Helper()
	var sch struct{ ID string }
	e.call("POST", "/api/v1/schedules", e.token, ruleBody{"name": "Primary", "timezone": "UTC"}, 201, &sch)
	cm := e.contact(e.token, "email", uniq("rem")+"@example.test")
	e.call("PUT", "/api/v1/me/shift-reminder", e.token, map[string]any{"minutes_before": minutes, "contact_method_id": cm}, 200, nil)
	return remEnv{e: e, sched: sch.ID, user: e.user, tok: e.token}
}

// shifts puts the person on call for each [from, to] pair (Postgres interval text, e.g. "1 hour",
// measured from now). They go in one transaction so that now() is the same for all, which is what
// makes one shift end exactly where the next begins, as generated shifts do.
func (r remEnv) shifts(sched string, pairs ...[2]string) {
	r.e.t.Helper()
	r.e.ownerExec(func(c *pgx.Conn) {
		ctx := context.Background()
		tx, err := c.Begin(ctx)
		if err != nil {
			r.e.t.Fatal(err)
		}
		for _, p := range pairs {
			if _, err := tx.Exec(ctx, `INSERT INTO shift (org_id, schedule_id, user_id, starts_at_utc, ends_at_utc, source) VALUES ($1::uuid,$2::uuid,$3::uuid, now() + $4::interval, now() + $5::interval, 'layer')`,
				r.e.org, sched, r.user, p[0], p[1]); err != nil {
				r.e.t.Fatal(err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			r.e.t.Fatal(err)
		}
	})
}

func (r remEnv) shift(sched, from, to string) { r.e.t.Helper(); r.shifts(sched, [2]string{from, to}) }

func (e *env) queue() (n int) {
	e.t.Helper()
	var err error
	n, err = e.store.EnqueueShiftReminders(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return
}

type remRow struct{ Kind, Urgency, Message, State string }

func (e *env) reminders(userID string) (out []remRow) {
	e.t.Helper()
	e.ownerExec(func(c *pgx.Conn) {
		rows, err := c.Query(context.Background(), `SELECT kind, urgency, message, state FROM notification WHERE org_id = $1::uuid AND user_id = $2::uuid AND purpose = 'shift_reminder' ORDER BY message`, e.org, userID)
		if err != nil {
			e.t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var r remRow
			if err := rows.Scan(&r.Kind, &r.Urgency, &r.Message, &r.State); err != nil {
				e.t.Fatal(err)
			}
			out = append(out, r)
		}
	})
	return
}

func TestRemindersAreQueuedOncePerShiftInsideTheLeadTime(t *testing.T) {
	e := newEnv(t)
	r := e.remSetup(600) // ten hours ahead
	r.shifts(r.sched,
		[2]string{"1 hour", "3 hours"},      // queued
		[2]string{"3 hours", "5 hours"},     // continues the same person's shift: not announced again
		[2]string{"6 hours", "7 hours"},     // a separate shift after a gap: queued
		[2]string{"11 hours", "12 hours"},   // beyond the lead time
		[2]string{"-1 hour", "30 minutes"},  // already under way
		[2]string{"-30 hours", "-29 hours"}) // long past
	var second struct{ ID string }
	e.call("POST", "/api/v1/schedules", e.token, ruleBody{"name": "Secondary", "timezone": "UTC"}, 201, &second)
	r.shift(second.ID, "1 hour", "2 hours") // same moment on another schedule: its own reminder

	if n := e.queue(); n < 3 {
		t.Fatalf("queued %d", n)
	}
	got := e.reminders(r.user)
	if len(got) != 3 {
		t.Fatalf("want 3 reminders (two on Primary, one on Secondary), got %d: %+v", len(got), got)
	}
	primary, secondary := 0, 0
	for _, g := range got {
		if g.Kind != "email" || g.Urgency != "low" || g.State != "pending" {
			t.Fatalf("%+v", g)
		}
		if !strings.HasPrefix(g.Message, "You are on call for ") || !strings.HasSuffix(g.Message, "(UTC).") {
			t.Fatalf("%q", g.Message)
		}
		if strings.Contains(g.Message, "for Primary from") {
			primary++
		}
		if strings.Contains(g.Message, "for Secondary from") {
			secondary++
		}
	}
	if primary != 2 || secondary != 1 {
		t.Fatalf("primary %d secondary %d", primary, secondary)
	}

	// Running again, any number of times, adds nothing.
	for i := 0; i < 3; i++ {
		e.queue()
	}
	if got2 := e.reminders(r.user); len(got2) != 3 {
		t.Fatalf("a repeat run queued duplicates: %d", len(got2))
	}
	// Changing the lead time later does not re-announce shifts that were already announced.
	cm := e.pref(e.token).Method
	e.call("PUT", "/api/v1/me/shift-reminder", e.token, map[string]any{"minutes_before": 2880, "contact_method_id": cm}, 200, nil)
	e.queue()
	if got3 := e.reminders(r.user); len(got3) != 4 {
		t.Fatalf("a longer lead time should add only the shift that newly falls inside it: %d", len(got3))
	}
}

func TestRemindersFollowThePersonsTimezoneAndSkipPeopleWhoShouldNotGetThem(t *testing.T) {
	e := newEnv(t)
	r := e.remSetup(300)
	r.shift(r.sched, "2 hours", "4 hours")
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE app_user SET timezone = 'Asia/Tokyo' WHERE id = $1::uuid`, e.user); err != nil {
			t.Fatal(err)
		}
	})
	e.queue()
	var want string
	e.ownerExec(func(c *pgx.Conn) {
		_ = c.QueryRow(context.Background(), `SELECT to_char((now() + interval '2 hours') AT TIME ZONE 'Asia/Tokyo', 'Dy DD Mon HH24:MI')`).Scan(&want)
	})
	got := e.reminders(r.user)
	if len(got) != 1 || !strings.Contains(got[0].Message, "(Asia/Tokyo)") {
		t.Fatalf("%+v", got)
	}
	// Local time of the start, to the minute (the shift starts at now+2h, so allow the minute that elapsed).
	if !strings.Contains(got[0].Message, "from "+want[:len(want)-1]) {
		t.Fatalf("message %q should show the start in Tokyo time like %q", got[0].Message, want)
	}

	// A zone the database does not know falls back to UTC instead of failing every reminder.
	f := newEnv(t)
	fr := f.remSetup(300)
	fr.shift(fr.sched, "2 hours", "3 hours")
	f.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE app_user SET timezone = 'Mars/Olympus' WHERE id = $1::uuid`, f.user); err != nil {
			t.Fatal(err)
		}
	})
	f.queue()
	if g := f.reminders(fr.user); len(g) != 1 || !strings.Contains(g[0].Message, "(UTC)") {
		t.Fatalf("%+v", g)
	}

	// No setting, no reminder; a setting that was switched off, none either; someone who left, none.
	n := newEnv(t)
	var sch struct{ ID string }
	n.call("POST", "/api/v1/schedules", n.token, ruleBody{"name": "P", "timezone": "UTC"}, 201, &sch)
	nr := remEnv{e: n, sched: sch.ID, user: n.user}
	nr.shift(sch.ID, "1 hour", "2 hours")
	n.queue()
	if len(n.reminders(n.user)) != 0 {
		t.Fatal("reminded someone who never asked")
	}
	off := newEnv(t)
	or := off.remSetup(300)
	or.shift(or.sched, "1 hour", "2 hours")
	off.call("DELETE", "/api/v1/me/shift-reminder", off.token, nil, 200, nil)
	off.queue()
	if len(off.reminders(or.user)) != 0 {
		t.Fatal("reminded someone who switched it off")
	}
	gone := newEnv(t)
	gr := gone.remSetup(300)
	gr.shift(gr.sched, "1 hour", "2 hours")
	gone.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `DELETE FROM membership WHERE user_id = $1::uuid AND org_id = $2::uuid`, gone.user, gone.org); err != nil {
			t.Fatal(err)
		}
	})
	gone.queue()
	if len(gone.reminders(gr.user)) != 0 {
		t.Fatal("reminded someone who left the organization")
	}
}

func TestRemindersAreOnlyForTheirOwnOrganization(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	ar := a.remSetup(300)
	ar.shift(ar.sched, "1 hour", "2 hours")
	b.queue()
	if len(a.reminders(ar.user)) != 1 {
		t.Fatal("expected the reminder")
	}
	if len(b.reminders(ar.user)) != 0 {
		t.Fatal("org B can see org A's reminder")
	}
}

// Shift reminders are not pages, so they must not inflate "incidents paged" in the analytics.
func TestReminderDeliveriesDoNotCountAsPages(t *testing.T) {
	e := newEnv(t)
	r := e.remSetup(300)
	r.shift(r.sched, "1 hour", "2 hours")
	e.queue()
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `UPDATE notification SET state = 'sent', delivered_at = now() WHERE org_id = $1::uuid AND purpose = 'shift_reminder'`, e.org); err != nil {
			t.Fatal(err)
		}
	})
	if len(e.reminders(r.user)) != 1 {
		t.Fatal("precondition: a sent reminder")
	}
	a := e.analytics("?days=7", 200)
	for _, p := range a.People {
		if p.ID == e.user && p.Paged != 0 {
			t.Fatalf("a delivered reminder was counted as a page: %+v", p)
		}
	}
}

// A handoff is the ordinary case: someone else's shift ends at the very moment mine begins. That is
// not a continuation of my own shift, so I am still reminded; so is a shift that follows my own
// shift on a different schedule.
func TestHandoffsAndShiftsOnOtherSchedulesStillGetReminders(t *testing.T) {
	e := newEnv(t)
	r := e.remSetup(600)
	other, _ := e.newResponder()
	var second struct{ ID string }
	e.call("POST", "/api/v1/schedules", e.token, ruleBody{"name": "Secondary", "timezone": "UTC"}, 201, &second)
	e.ownerExec(func(c *pgx.Conn) {
		ctx := context.Background()
		tx, err := c.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		ins := func(sched, user, from, to string) {
			if _, err := tx.Exec(ctx, `INSERT INTO shift (org_id, schedule_id, user_id, starts_at_utc, ends_at_utc, source) VALUES ($1::uuid,$2::uuid,$3::uuid, now() + $4::interval, now() + $5::interval, 'layer')`, e.org, sched, user, from, to); err != nil {
				t.Fatal(err)
			}
		}
		ins(r.sched, other, "-2 hours", "2 hours")   // the colleague hands over at +2h ...
		ins(r.sched, r.user, "2 hours", "4 hours")   // ... to me: a reminder is due
		ins(second.ID, r.user, "5 hours", "6 hours") // my shift on another schedule starts at +5h ...
		ins(r.sched, r.user, "6 hours", "7 hours")   // ... and this one on Primary follows it on the hour: still a new shift on Primary
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	})
	e.queue()
	got := e.reminders(r.user)
	primary, secondary := 0, 0
	for _, g := range got {
		if strings.Contains(g.Message, "for Primary from") {
			primary++
		}
		if strings.Contains(g.Message, "for Secondary from") {
			secondary++
		}
	}
	if primary != 2 || secondary != 1 {
		t.Fatalf("a handoff and a shift after a different schedule's shift each need a reminder: primary %d secondary %d: %+v", primary, secondary, got)
	}
}

// Someone who belongs to two organizations is reminded only about the shifts of the organization
// whose setting they made.
func TestShiftsInAnotherOrganizationDoNotTriggerThisOnesReminder(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	ar := a.remSetup(600)
	a.ownerExec(func(c *pgx.Conn) {
		ctx := context.Background()
		if _, err := c.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1::uuid, $2::uuid, 'responder')`, a.user, b.org); err != nil {
			t.Fatal(err)
		}
	})
	var sch struct{ ID string }
	b.call("POST", "/api/v1/schedules", b.token, ruleBody{"name": "Other org rota", "timezone": "UTC"}, 201, &sch)
	b.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `INSERT INTO shift (org_id, schedule_id, user_id, starts_at_utc, ends_at_utc, source) VALUES ($1::uuid,$2::uuid,$3::uuid, now() + interval '1 hour', now() + interval '2 hours', 'layer')`, b.org, sch.ID, a.user); err != nil {
			t.Fatal(err)
		}
	})
	_ = ar
	a.queue()
	for _, org := range []*env{a, b} {
		var n int
		org.ownerExec(func(c *pgx.Conn) {
			_ = c.QueryRow(context.Background(), `SELECT count(*) FROM notification WHERE user_id = $1::uuid AND purpose = 'shift_reminder'`, a.user).Scan(&n)
		})
		if n != 0 {
			t.Fatalf("a shift in another organization produced a reminder (%d)", n)
		}
	}
}
