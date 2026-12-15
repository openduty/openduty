package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestExpiredAuthRetention(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	ctx := context.Background()
	e.sql(`INSERT INTO session(user_id,token_hash,expires_at)
			SELECT $1,uuid_send(gen_random_uuid()),now()-interval '1 year' FROM generate_series(1,501)`, e.user)
	e.sql(`INSERT INTO member_invite(org_id,issuer,email,role,token_hash,expires_at)
			SELECT $2,$1,i::text,'viewer',uuid_send(gen_random_uuid()),now()+i*interval '1 day' FROM generate_series(-1,1,2) i`, e.user, e.org)
	e.sql(`UPDATE app_user_credential SET reset_digest=uuid_send(gen_random_uuid()),
			reset_until=now()+CASE WHEN user_id=$1 THEN interval '-1 minute' ELSE interval '1 minute' END
			WHERE user_id IN ($1,$2)`, e.user, other.user)
	for _, want := range []int{1, 0} {
		if err := e.store.PurgeExpiredAuth(ctx); err != nil {
			t.Fatal(err)
		}
		if got := e.count(`SELECT count(*) FROM session WHERE user_id=$1 AND expires_at<=now()`, e.user); got != want {
			t.Fatalf("expired sessions left %d, want %d", got, want)
		}
	}
	if e.count(`SELECT count(*) FROM member_invite WHERE org_id=$1 AND email='1'`, e.org) != 1 ||
		e.count(`SELECT count(*) FROM member_invite WHERE org_id=$1 AND email='-1'`, e.org) != 0 ||
		e.count(`SELECT count(*) FROM app_user_credential WHERE user_id=$1 AND reset_digest IS NULL AND reset_until IS NULL`, e.user) != 1 ||
		e.count(`SELECT count(*) FROM app_user_credential WHERE user_id=$1 AND reset_digest IS NOT NULL AND reset_until>now()`, other.user) != 1 {
		t.Fatal("wrong invite or reset retained")
	}
	e.call("GET", "/api/v1/org/retention", e.token, nil, 200, nil)
}

func TestDeliveryRetention(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	const path = "/api/v1/org/retention"
	var settings map[string]int
	e.call("GET", path, e.token, nil, 200, &settings)
	if settings["delivery_retention_days"] != 90 {
		t.Fatal(settings)
	}
	for _, days := range []int{0, 3651} {
		e.call("PATCH", path, e.token, map[string]int{"delivery_retention_days": days}, 400, nil)
	}
	e.call("PATCH", path, e.token, map[string]int{"delivery_retention_days": 7}, 200, &settings)
	if settings["delivery_retention_days"] != 7 || settings["change_retention_days"] != 90 {
		t.Fatal(settings)
	}
	ctx := context.Background()
	incident := e.openIncident(uniq("retention"))
	for _, org := range []string{e.org, other.org} {
		e.sql(`INSERT INTO notification(org_id,purpose,kind,idempotency_key,send_after,created_at,subject,message,state,attempts,claimed_until,delivered_at)
			SELECT $1,'lifecycle','webhook',k,old,old,gen_random_uuid()::text,'{}',s,a,
			CASE WHEN a=5 THEN old END,CASE WHEN k='recent' THEN now() END
			FROM (VALUES ('sent','sent',1),('failed','failed',5),('cancelled','cancelled',0),
			('pending','pending',0),('stranded','pending',5),('recent','sent',1),('locked','sent',1)) v(k,s,a),
			(SELECT now()-interval '10 days' old) d`, org)
	}
	e.sql(`WITH hook AS (INSERT INTO lifecycle_hook(id,org_id,destination) VALUES(gen_random_uuid(),$1,'x') RETURNING id)
			INSERT INTO notification(org_id,purpose,kind,idempotency_key,send_after,created_at,subject,message,state)
			SELECT $1,'lifecycle','webhook','replay',now()-interval '10 days',now()-interval '10 days',id::text,'{}','failed' FROM hook`, e.org)
	e.sql(`WITH page AS (INSERT INTO status_page(org_id,slug,title) VALUES($1,$2,'test') RETURNING id),
			post AS (INSERT INTO status_post(org_id,page_id,title) SELECT $1,id,'test' FROM page RETURNING delivery_batch),
			sub AS (INSERT INTO status_subscriber(org_id,page_id,channel,address) SELECT $1,id,'email','x@test.com' FROM page RETURNING id)
			INSERT INTO notification(org_id,purpose,kind,idempotency_key,send_after,created_at,subject,message,state,status_batch,subscriber_id)
			SELECT $1,'status_update','email','retry',now()-interval '10 days',now()-interval '10 days','test','test','failed',delivery_batch,id FROM post,sub`, e.org, uniq("retention"))
	e.sql(`INSERT INTO notification(org_id,incident_id,user_id,contact_method_id,kind,idempotency_key,send_after,created_at,state)
			VALUES($1,$2,$3,gen_random_uuid(),'sms','open',now()-interval '10 days',now()-interval '10 days','sent')`, e.org, incident, e.user)
	e.ownerExec(func(c *pgx.Conn) {
		tx, err := c.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `SELECT FROM notification WHERE org_id=$1 AND idempotency_key='locked' FOR UPDATE`, e.org); err != nil {
			t.Fatal(err)
		}
		if err := e.store.PurgeDeliveryHistory(ctx); err != nil {
			t.Fatal(err)
		}
	})
	if e.count(`SELECT count(*) FROM notification WHERE org_id=$1 AND idempotency_key IN ('sent','failed','cancelled')`, e.org) != 0 ||
		e.count(`SELECT count(*) FROM notification WHERE org_id=$1 AND idempotency_key IN ('locked','pending','stranded','recent','replay','retry','open')`, e.org) != 7 ||
		e.count(`SELECT count(*) FROM notification WHERE org_id=$1`, other.org) != 7 {
		t.Fatal("wrong delivery retention")
	}
	e.sql(`DELETE FROM lifecycle_hook WHERE org_id=$1`, e.org)
	e.sql(`UPDATE status_post SET delivery_batch=gen_random_uuid() WHERE org_id=$1`, e.org)
	if err := e.store.PurgeDeliveryHistory(ctx); err != nil {
		t.Fatal(err)
	}
	if e.count(`SELECT count(*) FROM notification WHERE org_id=$1 AND idempotency_key IN ('locked','replay','retry')`, e.org) != 0 {
		t.Fatal("unlocked or no longer replayable deliveries remain")
	}
}

func TestDeliveryRetentionBatchLimit(t *testing.T) {
	e := newEnv(t)
	e.sql(`INSERT INTO notification(org_id,purpose,kind,idempotency_key,send_after,created_at,subject,message,state,user_id)
 SELECT $1,'account_verify','email',i::text,old,old,'verify','test','sent',$2
 FROM generate_series(1,501) i, (SELECT now()-interval '100 days' old) d`, e.org, e.user)
	e.enqueue(trigger(e.svcTok, "during-purge"), 202)
	e.ownerExec(func(c *pgx.Conn) {
		ctx := context.Background()
		tx, err := c.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		var removed int
		if err := tx.QueryRow(ctx, "SELECT purge_delivery_history()").Scan(&removed); err != nil || removed != 500 {
			t.Fatalf("removed %d deliveries in one batch: %v", removed, err)
		}
		e.drain(e.timerWorker())
		if got := e.deliver(true, e.s.BaseURL); len(got) != 1 || got[0].Address != "+15550001" {
			t.Fatalf("page during cleanup: %+v", got)
		}
	})
	if err := e.store.PurgeDeliveryHistory(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.count("SELECT count(*) FROM notification WHERE org_id=$1 AND purpose='account_verify'", e.org) != 0 {
		t.Fatal("backlog remains")
	}
}
