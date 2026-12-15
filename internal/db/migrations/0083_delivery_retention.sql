ALTER TABLE org ADD COLUMN delivery_retention_days int NOT NULL DEFAULT 90
  CHECK (delivery_retention_days BETWEEN 1 AND 3650);

CREATE INDEX session_expiry ON session(expires_at);
CREATE INDEX member_invite_expiry ON member_invite(expires_at);
CREATE INDEX credential_reset_expiry ON app_user_credential(reset_until) WHERE reset_until IS NOT NULL;

CREATE FUNCTION purge_expired_auth() RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM session WHERE id IN (
    SELECT id FROM session WHERE expires_at <= now()
    ORDER BY expires_at LIMIT 500 FOR UPDATE SKIP LOCKED
  );
  DELETE FROM member_invite WHERE id IN (
    SELECT id FROM member_invite WHERE expires_at <= now()
    ORDER BY expires_at LIMIT 500 FOR UPDATE SKIP LOCKED
  );
  UPDATE app_user_credential SET reset_digest = NULL, reset_until = NULL WHERE user_id IN (
    SELECT user_id FROM app_user_credential WHERE reset_until <= now()
    ORDER BY reset_until LIMIT 500 FOR UPDATE SKIP LOCKED
  );
END $$;

CREATE INDEX notification_retention ON notification
  (org_id, (greatest(created_at, send_after, delivered_at, claimed_until)))
  WHERE state IN ('sent','failed','cancelled');
CREATE INDEX status_post_batch ON status_post(org_id, delivery_batch);
CREATE INDEX lifecycle_hook_subject ON lifecycle_hook(org_id, (id::text));
CREATE INDEX member_invite_subject ON member_invite(org_id, (id::text));

CREATE FUNCTION purge_delivery_history() RETURNS int
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE removed int;
BEGIN
  DELETE FROM notification WHERE id IN (
    SELECT batch.id FROM org o CROSS JOIN LATERAL (
      SELECT n.id FROM notification n
      WHERE n.org_id = o.id AND n.state IN ('sent','failed','cancelled')
        AND greatest(n.created_at, n.send_after, n.delivered_at, n.claimed_until)
            < now() - make_interval(days => o.delivery_retention_days)
        AND (n.incident_id IS NULL OR EXISTS (
          SELECT FROM incident i WHERE i.id = n.incident_id AND i.org_id = o.id AND i.state = 'resolved'))
        AND (n.purpose <> 'lifecycle' OR n.state = 'cancelled' OR NOT EXISTS (
          SELECT FROM lifecycle_hook h WHERE h.org_id = o.id AND h.id::text = n.subject))
        AND (n.purpose <> 'member_invite' OR NOT EXISTS (
          SELECT FROM member_invite m WHERE m.org_id = o.id AND m.id::text = n.subject))
        AND (n.state <> 'failed' OR n.status_batch IS NULL OR NOT EXISTS (
          SELECT FROM status_post p WHERE p.org_id = o.id AND p.delivery_batch = n.status_batch))
      ORDER BY greatest(n.created_at, n.send_after, n.delivered_at, n.claimed_until)
      LIMIT 500 FOR UPDATE OF n SKIP LOCKED
    ) batch LIMIT 500
  );
  GET DIAGNOSTICS removed = ROW_COUNT;
  RETURN removed;
END $$;

REVOKE ALL ON FUNCTION purge_expired_auth(), purge_delivery_history() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION purge_expired_auth(), purge_delivery_history() TO openduty_app;
