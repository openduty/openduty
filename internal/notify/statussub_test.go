package notify

import (
	"context"
	"net/smtp"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/subtoken"
	"github.com/openduty/openduty/internal/tenancy"
)

var subSecret = []byte("subscriber-test-secret")

type subEnv struct {
	*wenv
	page, sub string
}

// subSetup makes a published page and one subscriber on it.
func subSetup(t *testing.T, channel string, confirmed bool) subEnv {
	t.Helper()
	e := subEnv{wenv: wsetup(t)}
	ctx := context.Background()
	e.in(func(tx tenancy.TenantTx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO status_page (org_id, slug, title, published, subscribe_email, subscribe_sms) VALUES ($1, $2, 'Acme Status', true, true, true) RETURNING id::text`,
			e.org, strings.ReplaceAll(uniq("pg"), "_", "-")).Scan(&e.page); err != nil {
			return err
		}
		addr := "ann@example.test"
		if channel == "sms" {
			addr = "+15551234567"
		}
		return tx.QueryRow(ctx, `INSERT INTO status_subscriber (org_id, page_id, channel, address, confirmed_at) VALUES ($1,$2,$3,$4, CASE WHEN $5 THEN now() END) RETURNING id::text`,
			e.org, e.page, channel, addr, confirmed).Scan(&e.sub)
	})
	return e
}

func (e subEnv) slug() (s string) {
	e.in(func(tx tenancy.TenantTx) error {
		return tx.QueryRow(context.Background(), `SELECT slug FROM status_page WHERE id = $1::uuid`, e.page).Scan(&s)
	})
	return
}

func (e subEnv) queue(purpose, channel, subject, message string) (id string) {
	e.t.Helper()
	e.in(func(tx tenancy.TenantTx) error {
		return tx.QueryRow(context.Background(), `INSERT INTO notification (org_id, subscriber_id, kind, urgency, idempotency_key, send_after, purpose, subject, message)
			VALUES ($1,$2,$3,'low',$4, now(), $5, $6, $7) RETURNING id::text`, e.org, e.sub, channel, uniq("s"), purpose, subject, message).Scan(&id)
	})
	return
}

func (e subEnv) subWorker(single bool) *Worker {
	w := e.worker()
	w.Notifiers = map[string]Notifier{"email": e.fake, "sms": e.fake}
	w.Cfg = Config{BaseURL: "https://od.test", Signer: ackurl.Signer{Secret: subSecret}, StatusSingleOrg: single}
	return w
}

func (e subEnv) run(w *Worker) {
	e.t.Helper()
	if _, err := w.RunOnce(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

func TestConfirmationEmailCarriesASignedConfirmLink(t *testing.T) {
	e := subSetup(t, "email", false)
	id := e.queue(PurposeStatusConfirm, "email", "Confirm your subscription to Acme Status", "Someone asked.")
	e.run(e.subWorker(true))
	if st, _, _ := e.row(id); st != "sent" || len(e.fake.got) != 1 {
		t.Fatalf("%s %d", st, len(e.fake.got))
	}
	d := e.fake.got[0]
	if d.Address != "ann@example.test" {
		t.Fatalf("address resolved from the subscriber at send time: %q", d.Address)
	}
	m := d.Message
	want := "https://od.test/status/" + e.slug() + "/confirm/" + subtoken.Sign(subSecret, subtoken.Confirm, e.sub)
	if !strings.Contains(m.Body, "Confirm: "+want) || !strings.HasPrefix(m.Body, "Someone asked.") {
		t.Fatalf("body %q\nwant link %s", m.Body, want)
	}
	if m.Subject != "Confirm your subscription to Acme Status" || m.UnsubscribeURL != "" || m.Urgency != "low" {
		t.Fatalf("%+v", m)
	}
	if m.IncidentID != "" || m.AckURL != "" {
		t.Fatal("no incident links on a subscriber message")
	}
	if k := e.events(); len(k) != 0 {
		t.Fatalf("a subscriber message must not touch an incident timeline: %v", k)
	}
	// The queue row never holds the address or the link.
	e.in(func(tx tenancy.TenantTx) error {
		var n int
		_ = tx.QueryRow(context.Background(), `SELECT count(*) FROM notification WHERE message LIKE '%ann@example%' OR message LIKE '%/confirm/%' OR subject LIKE '%ann@example%'`).Scan(&n)
		if n != 0 {
			t.Error("address or link stored on the queue")
		}
		return nil
	})
}

func TestStatusUpdateCarriesAnUnsubscribeLinkAndSMSIsShort(t *testing.T) {
	for _, ch := range []string{"email", "sms"} {
		e := subSetup(t, ch, true)
		e.queue(PurposeStatusUpdate, ch, "Acme Status: Database slow (Investigating)", "Acme Status: Database slow (Investigating)")
		e.run(e.subWorker(true))
		if len(e.fake.got) != 1 {
			t.Fatalf("%s: sent %d", ch, len(e.fake.got))
		}
		m := e.fake.got[0].Message
		un := "https://od.test/status/" + e.slug() + "/unsubscribe/" + subtoken.Sign(subSecret, subtoken.Unsubscribe, e.sub)
		if m.UnsubscribeURL != un || !strings.Contains(m.Body, un) {
			t.Fatalf("%s: unsubscribe link: %q / %q", ch, m.UnsubscribeURL, m.Body)
		}
		if strings.Contains(m.Body, "/confirm/") {
			t.Fatalf("%s: a confirm link in an update", ch)
		}
		if ch == "sms" && !strings.Contains(m.Body, " Stop: "+un) {
			t.Fatalf("sms body %q", m.Body)
		}
		if ch == "sms" {
			if got := smsBody(Config{}, m); got != m.Body {
				t.Fatalf("the SMS must keep its link, not be cut at 110: %d vs %d", len(got), len(m.Body))
			}
		}
	}
}

func TestSubscriberMessagesAreCancelledWhenTheyNoLongerApply(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name, purpose string
		confirmed     bool
		prep          string // SQL run before the worker, on the page
	}{
		{"a confirmation for someone who already confirmed", PurposeStatusConfirm, true, ``},
		{"an update to someone who never confirmed", PurposeStatusUpdate, false, ``},
		{"an update from a page that was unpublished", PurposeStatusUpdate, true, `UPDATE status_page SET published = false WHERE id = $1::uuid`},
	}
	for _, c := range cases {
		e := subSetup(t, "email", c.confirmed)
		id := e.queue(c.purpose, "email", "s", "m")
		if c.prep != "" {
			e.in(func(tx tenancy.TenantTx) error { _, err := tx.Exec(ctx, c.prep, e.page); return err })
		}
		e.run(e.subWorker(true))
		if st, _, _ := e.row(id); st != "cancelled" || len(e.fake.got) != 0 {
			t.Errorf("%s: state %s, sent %d", c.name, st, len(e.fake.got))
		}
	}
}

func TestSubscriberMessagesFailCleanlyWhenTheyCannotBeSigned(t *testing.T) {
	// No signing secret: links cannot be made, so nothing is sent.
	e := subSetup(t, "email", true)
	id := e.queue(PurposeStatusUpdate, "email", "s", "m")
	w := e.subWorker(true)
	w.Cfg.Signer = ackurl.Signer{}
	e.run(w)
	if st, lastErr, _ := e.row(id); st != "failed" || !strings.Contains(lastErr, "SIGNING_SECRET") || len(e.fake.got) != 0 {
		t.Fatalf("%s %q %d", st, lastErr, len(e.fake.got))
	}
	// Multi-tenant mode and no custom domain: the page has no public address to link to.
	m := subSetup(t, "email", true)
	id = m.queue(PurposeStatusUpdate, "email", "s", "m")
	m.run(m.subWorker(false))
	if st, lastErr, _ := m.row(id); st != "failed" || !strings.Contains(lastErr, "no public address") || len(m.fake.got) != 0 {
		t.Fatalf("%s %q", st, lastErr)
	}
	// A subscriber's channel must match the queued kind.
	c := subSetup(t, "email", true)
	id = c.queue(PurposeStatusUpdate, "sms", "s", "m")
	c.run(c.subWorker(true))
	if st, lastErr, _ := c.row(id); st != "failed" || !strings.Contains(lastErr, "channel") || len(c.fake.got) != 0 {
		t.Fatalf("%s %q", st, lastErr)
	}
}

func TestSubscriberLinksUseTheCustomDomainWhenItHasACertificate(t *testing.T) {
	ctx := context.Background()
	e := subSetup(t, "email", true)
	host := strings.ReplaceAll(uniq("status"), "_", "-") + ".example.test"
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO custom_domain (org_id, hostname, page_id, cert_state) VALUES ($1,$2,$3,'pending')`, e.org, host, e.page)
		return err
	})
	e.queue(PurposeStatusUpdate, "email", "s", "m")
	e.run(e.subWorker(true))
	if u := e.fake.got[0].Message.UnsubscribeURL; !strings.HasPrefix(u, "https://od.test/status/") {
		t.Fatalf("a domain without a certificate yet must not be linked: %s", u)
	}
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE custom_domain SET cert_state = 'issued' WHERE hostname = $1`, host)
		return err
	})
	e.queue(PurposeStatusUpdate, "email", "s", "m")
	e.run(e.subWorker(true))
	want := "https://" + host + "/unsubscribe/" + subtoken.Sign(subSecret, subtoken.Unsubscribe, e.sub)
	if u := e.fake.got[1].Message.UnsubscribeURL; u != want {
		t.Fatalf("%s want %s", u, want)
	}
	// With a domain, multi-tenant mode can link too.
	e.queue(PurposeStatusUpdate, "email", "s", "m")
	e.run(e.subWorker(false))
	if len(e.fake.got) != 3 || e.fake.got[2].Message.UnsubscribeURL != want {
		t.Fatalf("%d sent", len(e.fake.got))
	}
}

func TestSubscriberMessagesNeedASubscriberAndTheRightShape(t *testing.T) {
	e := subSetup(t, "email", true)
	ctx := context.Background()
	try := func(name, cols, vals string, withSub bool) {
		t.Helper()
		e.in(func(tx tenancy.TenantTx) error {
			if _, err := tx.Exec(ctx, `SAVEPOINT s`); err != nil {
				return err
			}
			args := []any{e.org, uniq("k")}
			if withSub {
				args = append(args, e.sub)
			}
			_, err := tx.Exec(ctx, `INSERT INTO notification (org_id, kind, idempotency_key, send_after, `+cols+`) VALUES ($1,'email',$2, now(), `+vals+`)`, args...)
			if err == nil {
				t.Errorf("%s: accepted", name)
			} else if !strings.Contains(err.Error(), "notification_purpose_shape") {
				t.Errorf("%s: refused for the wrong reason: %v", name, err)
			}
			_, err = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT s`)
			return err
		})
	}
	try("an update with no subscriber", "purpose, subject, message", `'status_update', 's', 'm'`, false)
	try("an update with no subject", "purpose, subscriber_id, message", `'status_update', $3::uuid, 'm'`, true)
	try("an update with no text", "purpose, subscriber_id, subject", `'status_update', $3::uuid, 's'`, true)
	try("an update that also names a person", "purpose, subscriber_id, subject, message, user_id", `'status_update', $3::uuid, 's', 'm', '`+e.user+`'::uuid`, true)
	try("an update that also names an incident", "purpose, subscriber_id, subject, message, incident_id", `'status_update', $3::uuid, 's', 'm', '`+e.inc+`'::uuid`, true)
	try("an overlong text", "purpose, subscriber_id, subject, message", `'status_confirm', $3::uuid, 's', repeat('x', 2001)`, true)
	try("an overlong subject", "purpose, subscriber_id, subject, message", `'status_confirm', $3::uuid, repeat('x', 301), 'm'`, true)
	try("a page that names a subscriber", "purpose, incident_id, user_id, contact_method_id, subscriber_id", `'incident', '`+e.inc+`'::uuid, '`+e.user+`'::uuid, '`+e.cm+`'::uuid, $3::uuid`, true)
}

func TestSubscriberQueueRowsGoWithTheSubscriber(t *testing.T) {
	e := subSetup(t, "email", true)
	e.queue(PurposeStatusUpdate, "email", "s", "m")
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(context.Background(), `DELETE FROM status_subscriber WHERE id = $1::uuid`, e.sub)
		return err
	})
	e.run(e.subWorker(true))
	if len(e.fake.got) != 0 {
		t.Fatal("a message went to someone who unsubscribed")
	}
	e.in(func(tx tenancy.TenantTx) error {
		var n int
		_ = tx.QueryRow(context.Background(), `SELECT count(*) FROM notification WHERE subscriber_id = $1::uuid`, e.sub).Scan(&n)
		if n != 0 {
			t.Errorf("%d queued messages outlived the subscriber", n)
		}
		return nil
	})
}

func TestEmailToSubscribersHasOneClickUnsubscribeAndItsOwnSubject(t *testing.T) {
	var got string
	s := SMTP{Addr: "smtp.test:25", From: "status@example.test", Send_: func(_ string, _ smtp.Auth, _ string, _ []string, msg []byte) error { got = string(msg); return nil }}
	send := func(m Message) string {
		got = ""
		if _, err := s.Send(context.Background(), Delivery{Address: "ann@example.test", Message: m}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	un := "https://od.test/status/acme/unsubscribe/abc.def"
	out := send(Message{Subject: "Acme: DB slow (Investigating)", Title: "ignored", Body: "hi", Urgency: "low", ViewURL: "https://od.test/status/acme", UnsubscribeURL: un})
	for _, want := range []string{"Subject: Acme: DB slow (Investigating)\r\n", "List-Unsubscribe: <" + un + ">\r\n", "List-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "[OpenDuty") {
		t.Error("a subscriber subject must not carry the incident prefix")
	}
	// A page keeps the existing subject and has no unsubscribe headers.
	out = send(Message{Title: "Disk full", Body: "b", Urgency: "high", ViewURL: "https://od.test/incidents/1"})
	if !strings.Contains(out, "Subject: [OpenDuty HIGH] Disk full\r\n") || strings.Contains(out, "List-Unsubscribe") {
		t.Errorf("page email changed:\n%s", out)
	}
	// Nothing in the subject or the unsubscribe address may add headers.
	out = send(Message{Subject: "a\r\nBcc: evil@example.test", Body: "b", Urgency: "low", UnsubscribeURL: un})
	if strings.Contains(out, "\r\nBcc:") {
		t.Errorf("header injection through the subject:\n%s", out)
	}
	out = send(Message{Subject: "s", Body: "b", Urgency: "low", UnsubscribeURL: "https://x.test/\r\nBcc: evil@example.test"})
	if strings.Contains(out, "\r\nBcc:") || strings.Contains(out, "List-Unsubscribe") {
		t.Errorf("header injection through the unsubscribe address:\n%s", out)
	}
}

func TestSMSKeepsIncidentPagesShortButLetOtherMessagesRunToTwoSegments(t *testing.T) {
	long := strings.Repeat("x", 400)
	if got := smsBody(Config{}, Message{Body: long, IncidentID: "i"}); len([]rune(got)) > 110 {
		t.Fatalf("a page is %d characters", len([]rune(got)))
	}
	if got := smsBody(Config{}, Message{Body: long}); len([]rune(got)) != 320 {
		t.Fatalf("a message without an incident is %d characters", len([]rune(got)))
	}
	if got := smsBody(Config{}, Message{Body: "short"}); got != "short" {
		t.Fatal(got)
	}
}
