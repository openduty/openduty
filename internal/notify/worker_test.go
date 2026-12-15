package notify

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/db"
	"github.com/openduty/openduty/internal/tenancy"
)

// fakeNotifier records sends. The delivery worker is tested through SQL only,
// since notify must not import the incident engine.
type fakeNotifier struct {
	mu    sync.Mutex
	got   []Delivery
	count map[string]int
	err   error
}

func (f *fakeNotifier) Kind() string { return "sms" }
func (f *fakeNotifier) Send(_ context.Context, d Delivery) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.count == nil {
		f.count = map[string]int{}
	}
	f.count[d.Notification.ID]++
	f.got = append(f.got, d)
	return "ref-1", f.err
}

type wenv struct {
	t         *testing.T
	store     *tenancy.Store
	claim     *pgxpool.Pool
	org, user string
	cm        string
	inc       string
	fake      *fakeNotifier
}

func uniq(p string) string { return fmt.Sprintf("%s-%d", p, time.Now().UnixNano()) }

func wsetup(t *testing.T) *wenv {
	t.Helper()
	ownerURL, appURL, claimURL := os.Getenv("OPENDUTY_TEST_OWNER_URL"), os.Getenv("OPENDUTY_TEST_APP_URL"), os.Getenv("OPENDUTY_TEST_CLAIM_URL")
	if ownerURL == "" || appURL == "" || claimURL == "" {
		t.Skip("integration env not set")
	}
	ctx := context.Background()
	oc, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer oc.Close(ctx)
	if _, err := db.Migrate(ctx, oc); err != nil {
		t.Fatal(err)
	}
	// Start from an empty queue: the worker claims across all orgs by design.
	if _, err := oc.Exec(ctx, `DELETE FROM notification`); err != nil {
		t.Fatal(err)
	}
	mk := func(u string) *pgxpool.Pool {
		p, err := pgxpool.New(ctx, u)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	e := &wenv{t: t, store: tenancy.NewStore(mk(appURL)), claim: mk(claimURL), fake: &fakeNotifier{}}
	must := func(s string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	e.org = must(e.store.CreateOrg(ctx, "N", uniq("n")))
	e.user = must(e.store.CreateUser(ctx, uniq("u")+"@x.test", "U", "UTC"))
	if err := e.store.BootstrapOrgOwner(ctx, e.org, e.user); err != nil {
		t.Fatal(err)
	}
	if err := e.store.InUser(ctx, e.user, func(tx tenancy.UserTx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address) VALUES ($1,'sms','+15551230000') RETURNING id::text`, e.user).Scan(&e.cm); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO notification_rule (user_id, org_id, delay_seconds, contact_method_id) VALUES ($1,NULL,0,$2)`, e.user, e.cm)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.in(func(tx tenancy.TenantTx) error {
		var policy, svc string
		if err := tx.QueryRow(ctx, `INSERT INTO escalation_policy (org_id, name) VALUES ($1,'p') RETURNING id::text`, e.org).Scan(&policy); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO service (org_id, name, slug, escalation_policy_id) VALUES ($1,'s','s',$2) RETURNING id::text`, e.org, policy).Scan(&svc); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO incident (org_id, service_id, fingerprint, title, source, state, escalation_policy_id)
			VALUES ($1,$2,'\x01','Disk full','api','triggered',$3) RETURNING id::text`, e.org, svc, policy).Scan(&e.inc)
	})
	return e
}

func (e *wenv) in(fn func(tx tenancy.TenantTx) error) {
	e.t.Helper()
	if err := e.store.InTenant(context.Background(), e.org, "", fn); err != nil {
		e.t.Fatal(err)
	}
}

func (e *wenv) add(sendAfterSecs int, maxAttempts int) (id string) {
	e.t.Helper()
	e.in(func(tx tenancy.TenantTx) error {
		return tx.QueryRow(context.Background(), `INSERT INTO notification (org_id, incident_id, user_id, contact_method_id, kind, idempotency_key, send_after, max_attempts)
			VALUES ($1,$2,$3,$4,'sms',$5, now() + make_interval(secs => $6::float8), $7) RETURNING id::text`,
			e.org, e.inc, e.user, e.cm, uniq("k"), sendAfterSecs, maxAttempts).Scan(&id)
	})
	return
}

func (e *wenv) row(id string) (state, lastErr string, attempts int) {
	e.in(func(tx tenancy.TenantTx) error {
		return tx.QueryRow(context.Background(), `SELECT state, coalesce(last_error,''), attempts FROM notification WHERE id = $1::uuid`, id).Scan(&state, &lastErr, &attempts)
	})
	return
}

func (e *wenv) worker() *Worker {
	return &Worker{ID: "w", Store: e.store, ClaimPool: e.claim, Notifiers: map[string]Notifier{"sms": e.fake},
		Cfg: Config{BaseURL: "https://od", Signer: ackurl.Signer{Secret: []byte("k")}}}
}

func (e *wenv) events() (kinds []string) {
	e.in(func(tx tenancy.TenantTx) error {
		rows, err := tx.Query(context.Background(), `SELECT kind FROM incident_event WHERE incident_id = $1::uuid ORDER BY ts, id`, e.inc)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			rows.Scan(&k)
			kinds = append(kinds, k)
		}
		return nil
	})
	return
}

func TestDeliversResolvesAddressAtSendTimeAndRecords(t *testing.T) {
	e := wsetup(t)
	id := e.add(0, 5)
	if n, err := e.worker().RunOnce(context.Background()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	st, _, _ := e.row(id)
	if st != "sent" {
		t.Fatalf("state %s", st)
	}
	d := e.fake.got[0]
	if d.Address != "+15551230000" || d.Message.Title != "Disk full" || d.Message.AckURL == "" {
		t.Fatalf("delivery %+v", d)
	}
	if k := e.events(); len(k) != 1 || k[0] != "notification_sent" {
		t.Fatalf("timeline %v", k)
	}
	// The address is never stored on the queue row.
	e.in(func(tx tenancy.TenantTx) error {
		var n int
		tx.QueryRow(context.Background(), `SELECT count(*) FROM notification WHERE last_error LIKE '%5551230000%'`).Scan(&n)
		if n != 0 {
			t.Error("address leaked into the queue")
		}
		return nil
	})
}

func TestFutureAndCancelledNotificationsAreNotSent(t *testing.T) {
	e := wsetup(t)
	future := e.add(3600, 5)
	cancelled := e.add(0, 5)
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(context.Background(), `UPDATE notification SET state = 'cancelled' WHERE id = $1::uuid`, cancelled)
		return err
	})
	if n, err := e.worker().RunOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("claimed %d (%v)", n, err)
	}
	if len(e.fake.got) != 0 {
		t.Fatal("sent something it should not have")
	}
	if st, _, _ := e.row(future); st != "pending" {
		t.Fatalf("future notification state %s", st)
	}
}

func TestNeverPagesForAnAcknowledgedIncidentEvenIfRowStillPending(t *testing.T) {
	e := wsetup(t)
	id := e.add(0, 5)
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(context.Background(), `UPDATE incident SET state = 'acknowledged' WHERE id = $1::uuid`, e.inc)
		return err
	})
	e.worker().RunOnce(context.Background())
	if len(e.fake.got) != 0 {
		t.Fatal("paged for an acknowledged incident")
	}
	if st, _, _ := e.row(id); st != "cancelled" {
		t.Fatalf("state %s", st)
	}
}

func TestRetriesWithBackoffThenFailsAndWritesTimeline(t *testing.T) {
	e := wsetup(t)
	e.fake.err = errors.New("provider 503")
	id := e.add(0, 3)
	w := e.worker()
	for i := 1; i <= 3; i++ {
		if n, err := w.RunOnce(context.Background()); err != nil || n != 1 {
			t.Fatalf("attempt %d: claimed %d %v", i, n, err)
		}
		st, _, att := e.row(id)
		if att != i {
			t.Fatalf("attempts %d want %d", att, i)
		}
		if i < 3 {
			if st != "pending" {
				t.Fatalf("attempt %d state %s", i, st)
			}
			// Backoff holds the row: an immediate second pass claims nothing.
			if n, _ := w.RunOnce(context.Background()); n != 0 {
				t.Fatal("retried without waiting for backoff")
			}
			e.in(func(tx tenancy.TenantTx) error { // fast-forward the backoff
				_, err := tx.Exec(context.Background(), `UPDATE notification SET claimed_until = NULL WHERE id = $1::uuid`, id)
				return err
			})
		}
	}
	st, le, _ := e.row(id)
	if st != "failed" || le != "provider 503" {
		t.Fatalf("final %s %q", st, le)
	}
	if k := e.events(); k[len(k)-1] != "notification_failed" {
		t.Fatalf("timeline %v", k)
	}
	if n, _ := w.RunOnce(context.Background()); n != 0 {
		t.Fatal("failed notification claimed again")
	}
}

func TestPermanentFailureDoesNotRetry(t *testing.T) {
	e := wsetup(t)
	e.fake.err = Permanent{errors.New("bad number")}
	id := e.add(0, 5)
	e.worker().RunOnce(context.Background())
	if st, le, att := e.row(id); st != "failed" || att != 1 || le != "bad number" {
		t.Fatalf("%s %q %d", st, le, att)
	}
}

func TestNoAdapterForKindFailsLoudly(t *testing.T) {
	e := wsetup(t)
	id := e.add(0, 5)
	w := e.worker()
	w.Notifiers = map[string]Notifier{}
	w.RunOnce(context.Background())
	st, le, _ := e.row(id)
	if st != "failed" || le == "" {
		t.Fatalf("%s %q", st, le)
	}
}

func TestContactMethodNotReachableFromThisOrgFails(t *testing.T) {
	e := wsetup(t)
	// The user's only rule becomes an override for ANOTHER org, so this org has
	// no plan that uses the contact method and must not deliver to it.
	other, _ := e.store.CreateOrg(context.Background(), "Other", uniq("other"))
	err := e.store.InTenant(context.Background(), other, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(context.Background(), `INSERT INTO membership (user_id, org_id, role) VALUES ($1,$2,'viewer')`, e.user, other)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// Second contact method, used only by an override for this org.
	var cm2 string
	if err := e.store.InUser(context.Background(), e.user, func(tx tenancy.UserTx) error {
		if err := tx.QueryRow(context.Background(), `INSERT INTO contact_method (user_id, kind, address) VALUES ($1,'sms','+15559998888') RETURNING id::text`, e.user).Scan(&cm2); err != nil {
			return err
		}
		_, err := tx.Exec(context.Background(), `INSERT INTO notification_rule (user_id, org_id, delay_seconds, contact_method_id) VALUES ($1,$2,0,$3)`, e.user, e.org, cm2)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// e.cm is now only in the user's defaults, which this org's override replaces.
	id := e.add(0, 5)
	e.worker().RunOnce(context.Background())
	if len(e.fake.got) != 0 {
		t.Fatalf("delivered to a contact method this org's plan does not use: %+v", e.fake.got)
	}
	if st, le, _ := e.row(id); st != "failed" || le == "" {
		t.Fatalf("%s %q", st, le)
	}
}

func TestEachNotificationClaimedOnceAcrossWorkers(t *testing.T) {
	e := wsetup(t)
	const n = 60
	for i := 0; i < n; i++ {
		e.add(0, 5)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := e.worker()
			w.ID = fmt.Sprintf("w%d", i)
			w.Batch = 5
			for j := 0; j < 30; j++ {
				if _, err := w.RunOnce(context.Background()); err != nil {
					t.Error(err)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	e.fake.mu.Lock()
	defer e.fake.mu.Unlock()
	if len(e.fake.count) != n {
		t.Fatalf("delivered %d distinct notifications, want %d", len(e.fake.count), n)
	}
	for id, c := range e.fake.count {
		if c != 1 {
			t.Fatalf("notification %s sent %d times", id, c)
		}
	}
}

func TestClaimRoleCannotReadAddressesOrMarkSent(t *testing.T) {
	e := wsetup(t)
	e.add(0, 5)
	for _, q := range []string{
		`SELECT address FROM contact_method`,
		`SELECT count(*) FROM contact_method`,
		`UPDATE notification SET state = 'sent'`,
		`DELETE FROM notification`,
		`SELECT last_error FROM notification`,
	} {
		if _, err := e.claim.Exec(context.Background(), q); err == nil {
			t.Errorf("claim role allowed: %s", q)
		}
	}
}

func TestStatsGauges(t *testing.T) {
	e := wsetup(t)
	e.add(0, 5)
	st, err := GetStats(context.Background(), e.pool())
	if err != nil || st.DueUnclaimed < 1 {
		t.Fatalf("%+v %v", st, err)
	}
}

func (e *wenv) pool() *pgxpool.Pool {
	p, err := pgxpool.New(context.Background(), os.Getenv("OPENDUTY_TEST_APP_URL"))
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(p.Close)
	return p
}

func TestPageClaimedBeforeEarlierReminder(t *testing.T) {
	e := wsetup(t)
	for range 12 {
		e.addReminder("sms")
	}
	page := e.add(0, 5)
	rows, err := Claim(t.Context(), e.claim, "priority", 1, time.Minute)
	if err != nil || len(rows) != 1 || rows[0].ID != page {
		t.Fatalf("expected page %s, got %v, %v", page, rows, err)
	}
}

type blockingSender struct{ started, page chan struct{} }

func (b blockingSender) Kind() string { return "sms" }
func (b blockingSender) Send(ctx context.Context, d Delivery) (string, error) {
	if d.Notification.Purpose == "incident" {
		b.page <- struct{}{}
		return "sent", nil
	}
	b.started <- struct{}{}
	<-ctx.Done()
	return "", ctx.Err()
}

func TestPageArrivingDuringBulkSend(t *testing.T) {
	e := subSetup(t, "sms", true)
	w := e.subWorker(true)
	b := blockingSender{make(chan struct{}, 20), make(chan struct{}, 1)}
	w.Notifiers["sms"] = b
	w.Poll = 10 * time.Millisecond
	for range 16 {
		e.queue(PurposeStatusUpdate, "sms", "Incident update", "Investigating")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-b.started:
	case <-time.After(2 * time.Second):
		t.Fatal("no subscriber delivery")
	}
	e.add(0, 5)
	select {
	case <-b.page:
	case <-time.After(time.Second):
		t.Fatal("page waited for bulk sends")
	}
}

func TestStrandedFinalNotificationVisible(t *testing.T) {
	e := wsetup(t)
	id := e.add(0, 1)
	if _, err := Claim(t.Context(), e.claim, "lost", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	pool := e.pool()
	st, err := GetStats(t.Context(), pool)
	if err != nil || st.Stranded != 0 {
		t.Fatal(st, err)
	}
	e.in(func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(t.Context(), "UPDATE notification SET claimed_until=now()-interval '1 second' WHERE id=$1", id)
		return err
	})
	st, err = GetStats(t.Context(), pool)
	if err != nil || st.Stranded != 1 {
		t.Fatal(st, err)
	}
}

type pausedSender struct{ started, release chan struct{} }

func (s pausedSender) Kind() string { return "sms" }
func (s pausedSender) Send(ctx context.Context, d Delivery) (string, error) {
	close(s.started)
	select {
	case <-s.release:
		return "", Permanent{errors.New("late failure")}
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func TestAcknowledgementDuringSendWinsOverLateFailure(t *testing.T) {
	e := wsetup(t)
	id := e.add(0, 1)
	w := e.worker()
	sender := pausedSender{make(chan struct{}), make(chan struct{})}
	w.Notifiers["sms"] = sender
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := w.RunOnce(ctx); done <- err }()
	select {
	case <-sender.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	e.in(func(tx tenancy.TenantTx) error {
		if _, err := tx.Exec(ctx, "UPDATE incident SET state='acknowledged' WHERE id=$1", e.inc); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE notification SET state='cancelled' WHERE id=$1", id)
		return err
	})
	close(sender.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if state, _, _ := e.row(id); state != "cancelled" || len(e.events()) > 0 {
		t.Fatal(state, e.events())
	}
}
