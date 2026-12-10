package notify

import (
	"context"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/tenancy"
)

const reminderText = "You are on call for Primary from Mon 14 Dec 09:00 until Tue 15 Dec 09:00 (UTC)."

// addReminder queues a shift reminder of the given contact kind, due now.
func (e *wenv) addReminder(kind string) (id string) {
	e.t.Helper()
	e.in(func(tx tenancy.TenantTx) error {
		return tx.QueryRow(context.Background(), `INSERT INTO notification (org_id, user_id, contact_method_id, kind, urgency, idempotency_key, send_after, purpose, message)
			VALUES ($1,$2,$3,$4,'low',$5, now(), 'shift_reminder', $6) RETURNING id::text`, e.org, e.user, e.cm, kind, uniq("rem"), reminderText).Scan(&id)
	})
	return
}

func (e *wenv) reminderWorker() *Worker {
	w := e.worker()
	w.Notifiers["voice"] = e.fake // a channel reminders must refuse, even if an adapter exists
	return w
}

func TestShiftReminderIsDeliveredAsPlainTextWithoutIncidentLinks(t *testing.T) {
	e := wsetup(t)
	id := e.addReminder("sms")
	if n, err := e.reminderWorker().RunOnce(context.Background()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if st, _, _ := e.row(id); st != "sent" {
		t.Fatalf("state %s", st)
	}
	if len(e.fake.got) != 1 {
		t.Fatalf("sent %d", len(e.fake.got))
	}
	d := e.fake.got[0]
	m := d.Message
	if d.Address != "+15551230000" {
		t.Fatalf("the address is resolved at send time: %q", d.Address)
	}
	if m.Body != reminderText || m.Title != "On-call shift starting soon" {
		t.Fatalf("%+v", m)
	}
	if m.Urgency != "low" {
		t.Fatal("a reminder must never be high urgency: that rings through and repeats")
	}
	if m.ViewURL != "https://od/app/oncall/" {
		t.Fatalf("link: %q", m.ViewURL)
	}
	if m.IncidentID != "" || m.AckToken != "" || m.AckURL != "" || m.Snooze1hURL != "" || m.ResolveURL != "" || m.ShortAck != "" {
		t.Fatalf("a reminder carries no incident or acknowledge links: %+v", m)
	}
	if smsBody(e.reminderWorker().Cfg, m) != reminderText || strings.Contains(smsBody(e.reminderWorker().Cfg, m), "Reply ACK") {
		t.Fatalf("an SMS reminder must not offer to acknowledge anything: %q", smsBody(e.reminderWorker().Cfg, m))
	}
	if k := e.events(); len(k) != 0 {
		t.Fatalf("a reminder must not write to an incident timeline: %v", k)
	}
}

func TestShiftReminderIsNotSentOverChannelsMeantForPages(t *testing.T) {
	e := wsetup(t)
	for _, kind := range []string{"voice", "push"} {
		id := e.addReminder(kind)
		w := e.reminderWorker()
		w.Notifiers[kind] = e.fake
		if _, err := w.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		st, lastErr, _ := e.row(id)
		if st != "failed" || !strings.Contains(lastErr, "cannot be sent over "+kind) {
			t.Fatalf("%s: %s %q", kind, st, lastErr)
		}
	}
	if len(e.fake.got) != 0 {
		t.Fatal("a reminder went out over a page-only channel")
	}
	if k := e.events(); len(k) != 0 {
		t.Fatalf("no incident, so no timeline entry for the failure either: %v", k)
	}
}

func TestShiftReminderFailsCleanlyWhenTheContactMethodIsGone(t *testing.T) {
	e := wsetup(t)
	id := e.addReminder("sms")
	if err := e.store.InUser(context.Background(), e.user, func(tx tenancy.UserTx) error {
		_, err := tx.Exec(context.Background(), `DELETE FROM notification_rule WHERE user_id = $1`, e.user)
		if err == nil {
			_, err = tx.Exec(context.Background(), `DELETE FROM contact_method WHERE id = $1::uuid`, e.cm)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.reminderWorker().RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st, lastErr, _ := e.row(id); st != "failed" || !strings.Contains(lastErr, "no longer reachable") {
		t.Fatalf("%s %q", st, lastErr)
	}
	if len(e.fake.got) != 0 {
		t.Fatal("sent to a deleted contact method")
	}
}

func TestIncidentNotificationsAreUnchangedByReminders(t *testing.T) {
	e := wsetup(t)
	page := e.add(0, 5)
	rem := e.addReminder("sms")
	if n, err := e.reminderWorker().RunOnce(context.Background()); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	for _, id := range []string{page, rem} {
		if st, _, _ := e.row(id); st != "sent" {
			t.Fatalf("%s: %s", id, st)
		}
	}
	// Only the page leaves a trace on the incident.
	if k := e.events(); len(k) != 1 || k[0] != "notification_sent" {
		t.Fatalf("timeline %v", k)
	}
	var pageMsg, remMsg *Message
	for i := range e.fake.got {
		if e.fake.got[i].Notification.ID == page {
			pageMsg = &e.fake.got[i].Message
		} else {
			remMsg = &e.fake.got[i].Message
		}
	}
	if pageMsg == nil || remMsg == nil || pageMsg.AckURL == "" || pageMsg.Title != "Disk full" || remMsg.AckURL != "" {
		t.Fatalf("page %+v reminder %+v", pageMsg, remMsg)
	}
}

func TestNotificationRowsMustBeEitherAPageOrAReminder(t *testing.T) {
	e := wsetup(t)
	try := func(name, cols, vals string) {
		t.Helper()
		e.in(func(tx tenancy.TenantTx) error {
			// A savepoint keeps the failed insert from poisoning the transaction.
			_, err := tx.Exec(context.Background(), `SAVEPOINT s`)
			if err != nil {
				return err
			}
			args := []any{e.org, e.user, e.cm, uniq("shape")}
			if strings.Contains(vals, "$5") {
				args = append(args, e.inc)
			}
			_, err = tx.Exec(context.Background(), `INSERT INTO notification (org_id, user_id, contact_method_id, kind, idempotency_key, send_after, `+cols+`)
				VALUES ($1,$2,$3,'sms',$4, now(), `+vals+`)`, args...)
			if err == nil {
				t.Errorf("%s: the database accepted a malformed row", name)
			} else if !strings.Contains(err.Error(), "notification_purpose_shape") && !strings.Contains(err.Error(), "notification_purpose_check") {
				t.Errorf("%s: refused for the wrong reason: %v", name, err)
			}
			_, err = tx.Exec(context.Background(), `ROLLBACK TO SAVEPOINT s`)
			return err
		})
	}
	try("a page without an incident", "purpose", `'incident'`)
	try("a page that carries a reminder text", "purpose, incident_id, message", `'incident', $5::uuid, 'x'`)
	try("a reminder without text", "purpose", `'shift_reminder'`)
	try("a reminder tied to an incident", "purpose, incident_id, message", `'shift_reminder', $5::uuid, 'x'`)
	try("an overlong reminder", "purpose, message", `'shift_reminder', repeat('x', 501)`)
	try("an unknown purpose", "purpose, message", `'other', 'x'`)
}

func TestLinkTitleNamesWhatTheLinkOpens(t *testing.T) {
	if linkTitle(Message{IncidentID: "abc"}) != "Open incident" || linkTitle(Message{}) != "Open OpenDuty" {
		t.Fatal("link titles")
	}
	got := Config{BaseURL: "https://od/"}.ReminderMessage(Notification{Message: "hi"})
	if got.ViewURL != "https://od/app/oncall/" || got.Body != "hi" || got.Urgency != "low" {
		t.Fatalf("%+v", got)
	}
}

// The privacy rule: an organization reads a contact method only if the person chose it for that
// organization. A reminder setting is such a choice, a method with no setting and no rule is not.
func TestReminderCanUseAContactMethodThatNoNotificationRuleUses(t *testing.T) {
	e := wsetup(t)
	ctx := context.Background()
	var cm string
	if err := e.store.InUser(ctx, e.user, func(tx tenancy.UserTx) error {
		return tx.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address) VALUES ($1,'sms','+15557770000') RETURNING id::text`, e.user).Scan(&cm)
	}); err != nil {
		t.Fatal(err)
	}
	send := func() string {
		var id string
		e.in(func(tx tenancy.TenantTx) error {
			return tx.QueryRow(ctx, `INSERT INTO notification (org_id, user_id, contact_method_id, kind, urgency, idempotency_key, send_after, purpose, message)
				VALUES ($1,$2,$3,'sms','low',$4, now(), 'shift_reminder', 'You are on call.') RETURNING id::text`, e.org, e.user, cm, uniq("rem")).Scan(&id)
		})
		if _, err := e.worker().RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// Not chosen for this organization: refused, nothing sent.
	if st, lastErr, _ := e.row(send()); st != "failed" || !strings.Contains(lastErr, "no longer reachable") || len(e.fake.got) != 0 {
		t.Fatalf("an unchosen contact method was used: %s %q %d", st, lastErr, len(e.fake.got))
	}
	// Chosen in a reminder setting: delivered, to that address.
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO shift_reminder_pref (org_id, user_id, minutes_before, contact_method_id, kind) VALUES ($1,$2,30,$3,'sms')`, e.org, e.user, cm)
		return err
	})
	if st, _, _ := e.row(send()); st != "sent" || len(e.fake.got) != 1 || e.fake.got[0].Address != "+15557770000" {
		t.Fatalf("a contact method chosen for reminders was not used: %s %+v", st, e.fake.got)
	}
	// Choosing one contact method for reminders does not open the person's others to this organization.
	var reserved string
	if err := e.store.InUser(ctx, e.user, func(tx tenancy.UserTx) error {
		return tx.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address) VALUES ($1,'sms','+15558880000') RETURNING id::text`, e.user).Scan(&reserved)
	}); err != nil {
		t.Fatal(err)
	}
	e.in(func(tx tenancy.TenantTx) error {
		if _, _, ok, err := tx.ResolveAddress(ctx, e.user, reserved); err != nil || ok {
			t.Errorf("a contact method nobody chose for this organization was readable: ok=%v err=%v", ok, err)
		}
		return nil
	})
	// The setting belongs to this organization only: another organization the same person is in cannot read it.
	otherOrg, err := e.store.CreateOrg(ctx, "Other", uniq("other"))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.InTenant(ctx, otherOrg, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1,$2,'responder')`, e.user, otherOrg)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.store.InTenant(ctx, otherOrg, "", func(tx tenancy.TenantTx) error {
		if _, _, ok, err := tx.ResolveAddress(ctx, e.user, cm); err != nil || ok {
			t.Errorf("another organization read a contact method chosen for this one: ok=%v err=%v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
