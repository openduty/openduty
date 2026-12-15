package notify

import (
	"context"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/subtoken"
	"github.com/openduty/openduty/internal/tenancy"
)

// pendingAccount registers an account that has not confirmed its address and queues its verification message, the way
// sign-up does. It returns the account, its organization and the queued notification.
func pendingAccount(t *testing.T, e *wenv) (email, uid, org, notif string) {
	t.Helper()
	ctx := context.Background()
	email = uniq("pending") + "@example.test"
	uid, org, err := e.store.RegisterAccount(ctx, email, "Pat", "correct-horse-1", "Pat's team", uniq("pat"), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.QueueAccountVerification(ctx, uid, "Confirm your email address", "Someone, hopefully you, made an account."); err != nil {
		t.Fatal(err)
	}
	if err := e.store.InTenant(ctx, org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT id::text FROM notification WHERE purpose = 'account_verify' AND user_id = $1::uuid`, uid).Scan(&notif)
	}); err != nil {
		t.Fatal(err)
	}
	return
}

func stateOf(t *testing.T, e *wenv, org, id string) (st string) {
	t.Helper()
	if err := e.store.InTenant(context.Background(), org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(context.Background(), `SELECT state FROM notification WHERE id = $1::uuid`, id).Scan(&st)
	}); err != nil {
		t.Fatal(err)
	}
	return
}

func verifyWorker(e *wenv, secret []byte) *Worker {
	w := e.worker()
	w.Notifiers = map[string]Notifier{"email": e.fake}
	w.Cfg = Config{BaseURL: "https://od.test/", Signer: ackurl.Signer{Secret: secret}}
	return w
}

func TestVerificationEmailCarriesASignedLinkAndTheQueueNeverHoldsTheAddress(t *testing.T) {
	e := wsetup(t)
	email, uid, org, id := pendingAccount(t, e)
	if _, err := verifyWorker(e, subSecret).RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if stateOf(t, e, org, id) != "sent" || len(e.fake.got) != 1 {
		t.Fatalf("state %s, sent %d", stateOf(t, e, org, id), len(e.fake.got))
	}
	d := e.fake.got[0]
	if d.Address != email {
		t.Fatalf("the address is read from the account at send time: %q", d.Address)
	}
	link := "https://od.test/app/verify/?token=" + subtoken.Sign(subSecret, subtoken.VerifyAccount, uid)
	if !strings.Contains(d.Message.Body, "Confirm your address: "+link) || !strings.HasPrefix(d.Message.Body, "Someone, hopefully you") {
		t.Fatalf("body %q\nwant link %s", d.Message.Body, link)
	}
	// The link works for verification and for nothing else, and nothing else's link works for verification.
	if got, ok := subtoken.Verify(subSecret, subtoken.VerifyAccount, subtoken.Sign(subSecret, subtoken.VerifyAccount, uid)); !ok || got != uid {
		t.Fatal("the link does not verify")
	}
	if _, ok := subtoken.Verify(subSecret, subtoken.Confirm, subtoken.Sign(subSecret, subtoken.VerifyAccount, uid)); ok {
		t.Fatal("a verification link confirmed a subscription")
	}
	if d.Message.Subject != "Confirm your email address" || d.Message.Urgency != "low" || d.Message.IncidentID != "" || d.Message.AckURL != "" {
		t.Fatalf("%+v", d.Message)
	}
	_ = e.store.InTenant(context.Background(), org, "", func(tx tenancy.TenantTx) error {
		var n int
		_ = tx.QueryRow(context.Background(), `SELECT count(*) FROM notification WHERE message LIKE '%@example.test%' OR message LIKE '%token=%' OR subject LIKE '%@example.test%'`).Scan(&n)
		if n != 0 {
			t.Error("the address or the link is stored on the queue row")
		}
		return nil
	})
}

func TestVerificationMessageIsCancelledOnceTheAddressIsConfirmed(t *testing.T) {
	e := wsetup(t)
	_, uid, org, id := pendingAccount(t, e)
	if changed, err := e.store.VerifyEmail(context.Background(), uid); err != nil || !changed {
		t.Fatalf("verify: %v %v", changed, err)
	}
	if _, err := verifyWorker(e, subSecret).RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.fake.got) != 0 || stateOf(t, e, org, id) != "cancelled" {
		t.Fatalf("a confirmed account was mailed again: sent %d, state %s", len(e.fake.got), stateOf(t, e, org, id))
	}
	// Confirming twice is harmless and reports that nothing changed.
	if changed, err := e.store.VerifyEmail(context.Background(), uid); err != nil || changed {
		t.Fatalf("second confirm: %v %v", changed, err)
	}
}

func TestVerificationWithoutASigningSecretFailsInsteadOfSendingAMessageWithNoLink(t *testing.T) {
	e := wsetup(t)
	_, _, org, id := pendingAccount(t, e)
	if _, err := verifyWorker(e, nil).RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.fake.got) != 0 {
		t.Fatal("sent a verification message with nothing to click")
	}
	if st := stateOf(t, e, org, id); st == "sent" {
		t.Fatalf("state %s", st)
	}
}
