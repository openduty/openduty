package tenancy

import (
	"context"
	"strings"
	"testing"
)

func TestContactPrivacyAcrossOrgs(t *testing.T) {
	s := setup(t)
	f := newFixture(t, s) // f.both is a member of org A and org B
	ctx := context.Background()

	var sms, voice string
	err := s.InUser(ctx, f.both, func(tx UserTx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address)
			VALUES ($1,'sms','+15550000001') RETURNING id::text`, f.both).Scan(&sms); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address)
			VALUES ($1,'voice','+15550000002') RETURNING id::text`, f.both).Scan(&voice); err != nil {
			return err
		}
		// default: SMS after 0s. Org B override: voice after 0s.
		if _, err := tx.Exec(ctx, `INSERT INTO notification_rule (user_id, org_id, delay_seconds, contact_method_id)
			VALUES ($1, NULL, 0, $2)`, f.both, sms); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO notification_rule (user_id, org_id, delay_seconds, contact_method_id)
			VALUES ($1, $2, 0, $3)`, f.both, f.orgB, voice)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	plan := func(org string) (steps []PlanStep) {
		t.Helper()
		if err := s.InTenant(ctx, org, "", func(tx TenantTx) (e error) { steps, e = tx.EffectivePlan(ctx, f.both); return }); err != nil {
			t.Fatal(err)
		}
		return
	}
	if p := plan(f.orgA); len(p) != 1 || p[0].Kind != "sms" {
		t.Fatalf("org A should see the default sms rule only, got %+v", p)
	}
	if p := plan(f.orgB); len(p) != 1 || p[0].Kind != "voice" {
		t.Fatalf("org B should see its voice override only, got %+v", p)
	}

	// Direct table reads in tenant context return nothing at all.
	err = s.InTenant(ctx, f.orgA, f.userA, func(tx TenantTx) error {
		for _, q := range []string{`SELECT count(*) FROM contact_method`, `SELECT count(*) FROM notification_rule`} {
			var n int
			if err := tx.QueryRow(ctx, q).Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				t.Errorf("%s: tenant context read %d rows directly", q, n)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Delivery-time resolution: org A can resolve the sms number it uses, but
	// cannot dereference the voice number reserved for org B.
	err = s.InTenant(ctx, f.orgA, "", func(tx TenantTx) error {
		kind, addr, ok, err := tx.ResolveAddress(ctx, f.both, sms)
		if err != nil || !ok || kind != "sms" || addr != "+15550000001" {
			t.Errorf("org A resolve sms: %v %v %v %v", kind, addr, ok, err)
		}
		_, addr, ok, err = tx.ResolveAddress(ctx, f.both, voice)
		if err != nil || ok || addr != "" {
			t.Errorf("org A resolved org B's voice number: ok=%v addr=%q err=%v", ok, addr, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// A non-member's plan is empty and discloses nothing.
	err = s.InTenant(ctx, f.orgA, "", func(tx TenantTx) error {
		p, err := tx.EffectivePlan(ctx, f.userB) // userB belongs only to org B
		if err != nil || len(p) != 0 {
			t.Errorf("non-member plan: %v %v", p, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPlanRejectsMismatchedOrgContext(t *testing.T) {
	s := setup(t)
	f := newFixture(t, s)
	ctx := context.Background()
	err := s.InTenant(ctx, f.orgA, "", func(tx TenantTx) error {
		_, err := tx.Exec(ctx, `SELECT count(*) FROM effective_notification_plan($1::uuid, $2::uuid)`, f.orgB, f.both)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("want mismatch error, got %v", err)
	}
}

func TestOverrideForForeignOrgRejected(t *testing.T) {
	s := setup(t)
	f := newFixture(t, s)
	ctx := context.Background()
	// userA is a member of org A only; an override for org B must be refused.
	err := s.InUser(ctx, f.userA, func(tx UserTx) error {
		var cm string
		if err := tx.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address)
			VALUES ($1,'sms','+15550000009') RETURNING id::text`, f.userA).Scan(&cm); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO notification_rule (user_id, org_id, delay_seconds, contact_method_id)
			VALUES ($1, $2, 0, $3)`, f.userA, f.orgB, cm)
		return err
	})
	if err == nil {
		t.Fatal("user created an org-override for an org they do not belong to")
	}
}
