package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/subtoken"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/workqueue"
)

// Worker claims due notifications and delivers them. Any number of workers can
// run concurrently; each row is leased with FOR UPDATE SKIP LOCKED.
type Worker struct {
	ID          string
	Store       *tenancy.Store
	ClaimPool   *pgxpool.Pool
	Notifiers   map[string]Notifier
	Cfg         Config
	Concurrency int           // maximum jobs in flight, default 8
	Batch       int           // optional lower cap on concurrency
	Lease       time.Duration // default 60s
	Poll        time.Duration // default 1s
	ListenURL   string        // optional direct URL for LISTEN wake-ups
	Log         *slog.Logger
}

func (w *Worker) defaults() {
	if w.Concurrency <= 0 {
		w.Concurrency = 8
	}
	if w.Batch <= 0 {
		w.Batch = w.Concurrency
	}
	if w.Lease == 0 {
		w.Lease = 60 * time.Second
	}
	if w.Poll == 0 {
		w.Poll = time.Second
	}
	if w.Log == nil {
		w.Log = slog.Default()
	}
}

// Claim leases up to limit due notifications. It runs as the claim role.
func Claim(ctx context.Context, pool *pgxpool.Pool, workerID string, limit int, lease time.Duration) ([]Notification, error) {
	return claim(ctx, pool, workerID, limit, lease, workqueue.Any)
}

func claim(ctx context.Context, pool *pgxpool.Pool, workerID string, limit int, lease time.Duration, lane workqueue.Lane) ([]Notification, error) {
	const paging = "purpose = 'incident'"
	filter, priority := "", "("+paging+") DESC, "
	switch lane {
	case workqueue.Paging:
		filter, priority = " AND "+paging, ""
	case workqueue.Background:
		filter, priority = " AND NOT ("+paging+")", ""
	}

	rows, err := pool.Query(ctx, `
		UPDATE notification
		   SET claimed_by = $1, claimed_until = now() + make_interval(secs => $2::float8),
		       lease_token = gen_random_uuid(), attempts = attempts + 1
		 WHERE id IN (
		   SELECT id FROM notification
		    WHERE state = 'pending' AND send_after <= now()
		      AND (claimed_until IS NULL OR claimed_until < now()) AND attempts < max_attempts
		    `+filter+` ORDER BY `+priority+`send_after, id LIMIT $3
		    FOR UPDATE SKIP LOCKED)
		RETURNING id::text, org_id::text, coalesce(incident_id::text, ''), coalesce(user_id::text, ''), coalesce(contact_method_id::text, ''),
		          kind, urgency, step_index, attempts, lease_token::text, purpose, coalesce(message, ''), coalesce(subscriber_id::text, ''), coalesce(subject, '')`, workerID, lease.Seconds(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		var n Notification
		if err := rows.Scan(&n.ID, &n.OrgID, &n.IncidentID, &n.UserID, &n.ContactMethodID, &n.Kind, &n.Urgency, &n.StepIndex, &n.Attempts, &n.LeaseToken, &n.Purpose, &n.Message, &n.SubscriberID, &n.Subject); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Run blocks until ctx is done.
func (w *Worker) Run(ctx context.Context) error {
	w.defaults()
	wake := make(chan struct{}, 1)
	if w.ListenURL != "" {
		go w.listen(ctx, wake)
	}
	return w.pool().Run(ctx, wake)
}

func (w *Worker) pool() workqueue.Pool[Notification] {
	return workqueue.Pool[Notification]{Slots: min(w.Batch, w.Concurrency), Poll: w.Poll, Log: w.Log,
		Claim: func(ctx context.Context, limit int, lane workqueue.Lane) ([]Notification, error) {
			return claim(ctx, w.ClaimPool, w.ID, limit, w.Lease, lane)
		}, Process: w.deliver}
}

// RunOnce processes at most one wave of immediately runnable work.
func (w *Worker) RunOnce(ctx context.Context) (int, error) {
	w.defaults()
	return w.pool().Once(ctx)
}

type prepared struct {
	hook   destination
	d      Delivery
	skip   bool   // nothing to do (cancelled / lease lost)
	failed string // permanent failure discovered while preparing
}

func (w *Worker) deliver(ctx context.Context, n Notification) {
	var p prepared
	// A user can test a new contact before attaching it to a paging rule.
	// Use the requesting user's contact RLS only for their own test.
	var requester string
	if n.Purpose == "contact_test" {
		requester = n.UserID
	}
	err := w.Store.InTenant(ctx, n.OrgID, requester, func(tx tenancy.TenantTx) (err error) {
		var title, incState string
		var owned bool
		err = tx.QueryRow(ctx, `SELECT true FROM notification
			WHERE id=$1::uuid AND lease_token=$2::uuid AND state='pending' FOR UPDATE`,
			n.ID, n.LeaseToken).Scan(&owned)
		if errors.Is(err, pgx.ErrNoRows) {
			p.skip = true // cancelled or reclaimed
			return nil
		}
		if err != nil {
			return err
		}
		// Hold the row lock through preparation. Start the send lease just
		// before commit, so slow lookups do not consume the adapter's time.
		defer func() {
			if err == nil && !p.skip {
				_, err = tx.Exec(ctx, `UPDATE notification
					SET claimed_until=clock_timestamp()+make_interval(secs=>$2::float8)
					WHERE id=$1::uuid`, n.ID, w.Lease.Seconds())
			}
		}()
		switch n.Purpose {
		case "lifecycle", "member_invite":
			return w.prepareOutbound(ctx, tx, n, &p)
		case "password_reset":
			addr, token, err := tx.IssueReset(ctx, n.ID)
			if err != nil {
				return err
			}
			if addr == "" {
				p.skip = true
				_, err = tx.Exec(ctx, `UPDATE notification SET state='cancelled' WHERE id=$1`, n.ID)
				return err
			}
			link := strings.TrimRight(w.Cfg.BaseURL, "/") + "/app/account/#reset=" + token
			p.d = Delivery{Notification: n, Address: addr, Message: Message{Title: n.Subject, Subject: n.Subject, Body: n.Message + "\n\n" + link, ViewURL: link, Urgency: "low"}}
			return nil
		case "contact_test":
			var addr string
			err = tx.QueryRow(ctx, `SELECT address FROM contact_method WHERE id=$1 AND user_id=$2 AND kind=$3 AND user_in_org($2,$4)`, n.ContactMethodID, n.UserID, n.Kind, n.OrgID).Scan(&addr)
			if errors.Is(err, pgx.ErrNoRows) {
				p.failed = "contact method is no longer reachable"
				return nil
			}
			if err != nil {
				return err
			}
			p.d = Delivery{Notification: n, Address: addr, Message: Message{Title: n.Message, Subject: n.Message, Body: n.Message, ViewURL: strings.TrimRight(w.Cfg.BaseURL, "/") + "/app/settings/", Urgency: "high"}}
			return nil
		case PurposeShiftReminder:
			return w.prepareReminder(ctx, tx, n, &p)
		case PurposeStatusConfirm, PurposeStatusUpdate:
			return w.prepareStatus(ctx, tx, n, &p)
		case PurposeReliabilityReport:
			return w.prepareReport(ctx, tx, n, &p)
		case PurposeAccountVerify:
			return w.prepareAccountVerify(ctx, tx, n, &p)
		}
		if err := tx.QueryRow(ctx, `SELECT title, state FROM incident WHERE id = $1::uuid`, n.IncidentID).Scan(&title, &incState); err != nil {
			return err
		}
		if incState != "triggered" && !(incState == "acknowledged" && n.StepIndex == tenancy.AdditionalResponderStep) {
			_, err := tx.Exec(ctx, `UPDATE notification SET state = 'cancelled' WHERE id = $1::uuid`, n.ID)
			p.skip = true
			return err
		}
		if n.Kind == "slack" {
			var blob []byte
			err := tx.QueryRow(ctx, `SELECT destination FROM escalation_channel WHERE id=$1`, n.Subject).Scan(&blob)
			if errors.Is(err, pgx.ErrNoRows) {
				p.skip = true
				_, err = tx.Exec(ctx, "UPDATE notification SET state='cancelled' WHERE id=$1", n.ID)
				return err
			}
			if err != nil {
				return err
			}
			raw, err := w.Store.OpenOutbound("channel/"+n.OrgID+"/"+n.Subject, blob)
			if err != nil {
				p.failed = "channel credentials unavailable"
				return nil
			}
			body := strings.ToUpper(n.Urgency) + " — " + title + "\n" + strings.TrimRight(w.Cfg.BaseURL, "/") + "/incidents/" + n.IncidentID
			p.d = Delivery{Notification: n, Address: string(raw), Message: Message{Body: body}}
			return nil
		}
		kind, addr, ok, err := tx.ResolveAddress(ctx, n.UserID, n.ContactMethodID)
		if err != nil {
			return err
		}
		if !ok {
			p.failed = "contact method is no longer reachable for this organisation"
			return nil
		}
		_ = kind
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
			return err
		}
		msg := w.Cfg.BuildMessage(n, title, now)
		// The first page goes out on facts alone; enrichment that has landed by
		// the time a follow-up is sent joins it.
		var summary string
		if err := tx.QueryRow(ctx, `SELECT coalesce(detail_json->>'summary','') FROM incident_event
		                             WHERE incident_id = $1::uuid AND kind = 'enrichment' ORDER BY ts DESC LIMIT 1`, n.IncidentID).Scan(&summary); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if summary != "" && n.StepIndex > 0 {
			msg.Body += "\nContext: " + summary
		}
		p.d = Delivery{Notification: n, Address: addr, Message: msg}
		return nil
	})
	if err != nil {
		w.Log.Error("prepare notification", "id", n.ID, "err", err)
		return // lease expires and the row is retried
	}
	if p.skip {
		return
	}
	if p.failed != "" {
		w.finish(ctx, n, "", Permanent{errors.New(p.failed)})
		return
	}
	sctx, cancel := context.WithTimeout(ctx, min(30*time.Second, w.Lease*3/4))
	defer cancel()
	if n.Purpose == "lifecycle" {
		w.finish(ctx, n, "", sendLifecycle(sctx, subscriberClient, p.hook, n, time.Now()))
		return
	}
	if n.Kind == "slack" || (n.Purpose == PurposeStatusConfirm || n.Purpose == PurposeStatusUpdate) && n.Kind == "webhook" {
		ref, err := sendStatusHook(sctx, p.d, subscriberClient)
		w.finish(ctx, n, ref, err)
		return
	}
	nf, ok := w.Notifiers[n.Kind]
	if !ok {
		w.finish(ctx, n, "", Permanent{fmt.Errorf("no adapter for contact kind %q", n.Kind)})
		return
	}

	ref, sendErr := nf.Send(sctx, p.d)
	w.finish(ctx, n, ref, sendErr)
}

func (w *Worker) finish(ctx context.Context, n Notification, ref string, sendErr error) {
	err := w.Store.InTenant(ctx, n.OrgID, "", func(tx tenancy.TenantTx) error {
		if sendErr == nil {
			tag, err := tx.Exec(ctx, `UPDATE notification SET state = 'sent', delivered_at = now(), provider_ref = nullif($3,''), last_error = NULL
			                           WHERE id = $1::uuid AND lease_token = $2::uuid AND state = 'pending'`, n.ID, n.LeaseToken, ref)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return nil // cancelled while sending; the page already went out, nothing to record
			}
			if n.IncidentID == "" {
				return nil
			}
			return event(ctx, tx, n, "notification_sent", map[string]any{"kind": n.Kind, "step": n.StepIndex, "user": n.UserID})
		}
		var perm Permanent
		permanent := errors.As(sendErr, &perm)
		var maxed bool
		if err := tx.QueryRow(ctx, `SELECT attempts >= max_attempts FROM notification WHERE id = $1::uuid AND lease_token = $2::uuid AND state = 'pending' FOR UPDATE`,
			n.ID, n.LeaseToken).Scan(&maxed); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		msg := sendErr.Error()
		if permanent || maxed {
			if _, err := tx.Exec(ctx, `UPDATE notification SET state = 'failed', last_error = $3
			                            WHERE id = $1::uuid AND lease_token = $2::uuid AND state = 'pending'`, n.ID, n.LeaseToken, msg); err != nil {
				return err
			}
			// A subscription the push service has forgotten will never work: remove it, so the person's
			// settings stop listing a device that cannot ring.
			var gone AddressGone
			removed := false
			if errors.As(sendErr, &gone) {
				ok, err := tx.DropGoneContact(ctx, n.UserID, n.ContactMethodID)
				if err != nil {
					return err
				}
				removed = ok
			}
			if n.IncidentID == "" {
				return nil
			}
			detail := map[string]any{"kind": n.Kind, "step": n.StepIndex, "user": n.UserID, "error": msg, "attempts": n.Attempts}
			if removed {
				detail["contact_removed"] = true
			}
			return event(ctx, tx, n, "notification_failed", detail)
		}
		// Retry with exponential backoff (5s, 10s, 20s, ... capped at 5 minutes).
		_, err := tx.Exec(ctx, `UPDATE notification SET last_error = $3,
		                          claimed_until = now() + make_interval(secs => least(300, 5 * power(2, $4::int - 1)))
		                        WHERE id = $1::uuid AND lease_token = $2::uuid AND state = 'pending'`, n.ID, n.LeaseToken, msg, n.Attempts)
		return err
	})
	if err != nil {
		w.Log.Error("record notification result", "id", n.ID, "err", err)
	}
	if sendErr != nil {
		w.Log.Warn("notification send failed", "id", n.ID, "kind", n.Kind, "attempt", n.Attempts, "err", sendErr)
	}
}

// PurposeReliabilityReport marks the weekly reliability report, sent by email to a member who asked for it.
const PurposeReliabilityReport = "reliability_report"

// prepareReport builds the email. Whether the person still belongs to the organization and still has this
// address is checked now, at send time: someone removed since the report was prepared gets nothing.
func (w *Worker) prepareReport(ctx context.Context, tx tenancy.TenantTx, n Notification, p *prepared) error {
	var member bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM membership WHERE user_id = $1::uuid)`, n.UserID).Scan(&member); err != nil {
		return err
	}
	if !member {
		p.skip = true // left the organization since it was prepared: nothing goes out
		_, err := tx.Exec(ctx, `UPDATE notification SET state = 'cancelled' WHERE id = $1::uuid`, n.ID)
		return err
	}
	kind, addr, ok, err := tx.ResolveAddress(ctx, n.UserID, n.ContactMethodID)
	if err != nil {
		return err
	}
	if !ok || kind != "email" {
		p.failed = "the report can only go to an email address that is still yours in this organisation"
		return nil
	}
	p.d = Delivery{Notification: n, Address: addr, Message: Message{Title: n.Subject, Subject: n.Subject, Body: n.Message, Urgency: "low",
		ViewURL: strings.TrimRight(w.Cfg.BaseURL, "/") + "/app/reports/"}}
	return nil
}

// PurposeAccountVerify marks the message that asks someone who just registered to confirm their email address.
const PurposeAccountVerify = "account_verify"

// prepareAccountVerify builds the verification message. The address is read now, from the account, and only while the
// account is still waiting, so a message for someone who has since confirmed (or whose account is gone) is cancelled
// instead of sent. The link is signed now and opens a page with a button: opening it does not confirm by itself, so a
// mail scanner that fetches links cannot confirm anyone.
func (w *Worker) prepareAccountVerify(ctx context.Context, tx tenancy.TenantTx, n Notification, p *prepared) error {
	var addr *string
	if err := tx.QueryRow(ctx, `SELECT account_verify_address($1::uuid)`, n.UserID).Scan(&addr); err != nil {
		return err
	}
	if addr == nil {
		p.skip = true
		_, err := tx.Exec(ctx, `UPDATE notification SET state = 'cancelled' WHERE id = $1::uuid`, n.ID)
		return err
	}
	secret := w.Cfg.Signer.Secret
	if len(secret) == 0 {
		p.failed = "OPENDUTY_SIGNING_SECRET is not set, so the verification link cannot be signed"
		return nil
	}
	link := strings.TrimRight(w.Cfg.BaseURL, "/") + "/app/verify/?token=" + subtoken.Sign(secret, subtoken.VerifyAccount, n.UserID)
	p.d = Delivery{Notification: n, Address: *addr, Message: Message{Title: n.Subject, Subject: n.Subject, Urgency: "low",
		Body: n.Message + "\n\nConfirm your address: " + link, ViewURL: link}}
	return nil
}

// Purposes of notifications that are not pages: messages to status page subscribers.
const (
	PurposeStatusConfirm = "status_confirm"
	PurposeStatusUpdate  = "status_update"
)

// PurposeShiftReminder marks a notification that tells someone their on-call shift is about to start.
const PurposeShiftReminder = "shift_reminder"

// reminderKinds are the channels a reminder may use: plain text that makes sense without an incident,
// an acknowledge link or a ringing phone. Pages that want a keypress or a push token are left out.
var reminderKinds = map[string]bool{"email": true, "sms": true, "ntfy": true, "pushover": true, "telegram": true, "slack_dm": true}

func (w *Worker) prepareReminder(ctx context.Context, tx tenancy.TenantTx, n Notification, p *prepared) error {
	if !reminderKinds[n.Kind] {
		p.failed = "shift reminders cannot be sent over " + n.Kind
		return nil
	}
	_, addr, ok, err := tx.ResolveAddress(ctx, n.UserID, n.ContactMethodID)
	if err != nil {
		return err
	}
	if !ok {
		p.failed = "contact method is no longer reachable for this organisation"
		return nil
	}
	p.d = Delivery{Notification: n, Address: addr, Message: w.Cfg.ReminderMessage(n)}
	return nil
}

// prepareStatus builds a message to a status page subscriber. The address is read now, from the
// subscriber, and links are signed now, so neither sits on the queue row. A message to someone who has
// since unsubscribed (or whose page was unpublished) is cancelled instead of sent.
func (w *Worker) prepareStatus(ctx context.Context, tx tenancy.TenantTx, n Notification, p *prepared) error {
	cancel := func() error {
		p.skip = true
		_, err := tx.Exec(ctx, `UPDATE notification SET state = 'cancelled' WHERE id = $1::uuid`, n.ID)
		return err
	}
	var channel, addr, slug string
	var endpoint []byte
	var confirmed, published bool
	var audience string
	var domain *string
	err := tx.QueryRow(ctx, `SELECT s.channel, s.address, s.endpoint, s.confirmed_at IS NOT NULL, sp.published, sp.audience, sp.slug,
	        (SELECT d.hostname FROM custom_domain d WHERE d.page_id = sp.id AND d.org_id = sp.org_id AND d.cert_state = 'issued' ORDER BY d.hostname LIMIT 1)
	   FROM status_subscriber s JOIN status_page sp ON sp.id = s.page_id AND sp.org_id = s.org_id
	  WHERE s.id = $1::uuid`, n.SubscriberID).Scan(&channel, &addr, &endpoint, &confirmed, &published, &audience, &slug, &domain)
	if errors.Is(err, pgx.ErrNoRows) {
		return cancel() // unsubscribed
	}
	if err != nil {
		return err
	}
	if audience != "public" {
		return cancel() // the page became members-only: nothing goes to people outside the organization
	}
	if n.Purpose == PurposeStatusConfirm && confirmed {
		return cancel() // already confirmed through an earlier message
	}
	if n.Purpose == PurposeStatusUpdate && (!confirmed || !published) {
		return cancel()
	}
	if channel != n.Kind || !statusKinds[channel] {
		p.failed = "subscriber channel does not match"
		return nil
	}
	secret := w.Cfg.Signer.Secret
	if len(secret) == 0 {
		p.failed = "OPENDUTY_SIGNING_SECRET is not set, so subscriber links cannot be signed"
		return nil
	}
	if channel == "slack" || channel == "webhook" {
		addr, err = subtoken.OpenEndpoint(secret, channel, addr, endpoint)
		if err != nil {
			p.failed = "could not open subscription endpoint"
			return nil
		}
	}
	var base string
	switch {
	case domain != nil:
		base = "https://" + *domain
	case w.Cfg.StatusSingleOrg:
		base = strings.TrimRight(w.Cfg.BaseURL, "/") + "/status/" + slug
	default:
		p.failed = "this page has no public address"
		return nil
	}
	m := Message{Title: n.Subject, Subject: n.Subject, Urgency: "low", ViewURL: base}
	link := func(purpose, path string) string { return base + path + subtoken.Sign(secret, purpose, n.SubscriberID) }
	if n.Purpose == PurposeStatusConfirm {
		c := link(subtoken.Confirm, "/confirm/")
		m.ConfirmURL = c
		if channel == "sms" {
			m.Body = n.Message + " " + c
		} else {
			m.Body = n.Message + "\n\nConfirm: " + c
		}
	} else {
		u := link(subtoken.Unsubscribe, "/unsubscribe/")
		m.UnsubscribeURL = u
		if channel == "sms" {
			m.Body = n.Message + " Stop: " + u
		} else {
			m.Body = n.Message + "\n\nUnsubscribe: " + u
		}
	}
	p.d = Delivery{Notification: n, Address: addr, Message: m}
	return nil
}

var statusKinds = map[string]bool{"email": true, "sms": true, "slack": true, "webhook": true}

func event(ctx context.Context, tx tenancy.TenantTx, n Notification, kind string, detail any) error {
	b, _ := json.Marshal(detail)
	_, err := tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, detail_json)
	                         VALUES ($1::uuid, $2::uuid, $3, 'notify', $4::jsonb)`, n.OrgID, n.IncidentID, kind, b)
	return err
}

func (w *Worker) listen(ctx context.Context, wake chan<- struct{}) {
	for ctx.Err() == nil {
		conn, err := pgx.Connect(ctx, w.ListenURL)
		if err == nil {
			_, err = conn.Exec(ctx, `LISTEN notification_due`)
		}
		for err == nil {
			_, err = conn.WaitForNotification(ctx)
			if err == nil {
				select {
				case wake <- struct{}{}:
				default:
				}
			}
		}
		if conn != nil {
			conn.Close(context.Background())
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// Stats are the delivery-queue gauges for /metrics and the dashboard.
type Stats struct {
	Pending, DueUnclaimed, Failed, Stranded int64
	OldestDueAgeSeconds                     float64
	LastDeliveredAt                         *time.Time
}

func GetStats(ctx context.Context, appPool *pgxpool.Pool) (s Stats, err error) {
	err = appPool.QueryRow(ctx, `SELECT depth, due_unclaimed, oldest_due_age_seconds, failed, last_delivered_at, stranded_notifications() FROM notification_stats()`).
		Scan(&s.Pending, &s.DueUnclaimed, &s.OldestDueAgeSeconds, &s.Failed, &s.LastDeliveredAt, &s.Stranded)
	return
}
