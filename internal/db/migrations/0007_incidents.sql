-- Incident engine: alerts, incidents, timeline, notification queue, evidence.

ALTER TABLE service ADD COLUMN auto_resolve boolean NOT NULL DEFAULT true;

CREATE TABLE incident (
  id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id               uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  service_id           uuid NOT NULL,
  fingerprint          bytea NOT NULL,
  title                text NOT NULL,
  source               text NOT NULL,
  severity             text NOT NULL DEFAULT 'critical',
  state                text NOT NULL CHECK (state IN ('triggered','acknowledged','resolved','suppressed')),
  urgency              text NOT NULL DEFAULT 'high' CHECK (urgency IN ('high','low')),
  triggered_at         timestamptz NOT NULL DEFAULT now(),
  acked_at             timestamptz,
  acked_by             uuid REFERENCES app_user(id),
  ack_expires_at       timestamptz,
  resolved_at          timestamptz,
  resolved_by          uuid REFERENCES app_user(id),
  resolution_note      text,
  escalation_policy_id uuid NOT NULL,
  current_step         int  NOT NULL DEFAULT -1,
  repeat_remaining     int  NOT NULL DEFAULT 0,
  UNIQUE (org_id, id),
  FOREIGN KEY (org_id, service_id) REFERENCES service (org_id, id),
  FOREIGN KEY (org_id, escalation_policy_id) REFERENCES escalation_policy (org_id, id)
);
-- At most one open incident per fingerprint: makes dedup race-safe.
CREATE UNIQUE INDEX incident_open_fp_idx ON incident (org_id, fingerprint)
  WHERE state IN ('triggered','acknowledged');
CREATE INDEX incident_fp_time_idx ON incident (org_id, fingerprint, triggered_at);
CREATE INDEX incident_state_idx ON incident (org_id, state, triggered_at DESC);

CREATE TABLE alert (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  service_id  uuid NOT NULL,
  fingerprint bytea NOT NULL,
  dedup_key   text NOT NULL,
  source      text NOT NULL,
  action      text NOT NULL CHECK (action IN ('trigger','acknowledge','resolve')),
  severity    text,
  summary     text,
  payload_json jsonb NOT NULL DEFAULT '{}',
  received_at timestamptz NOT NULL DEFAULT now(),
  incident_id uuid,
  FOREIGN KEY (org_id, service_id) REFERENCES service (org_id, id),
  FOREIGN KEY (org_id, incident_id) REFERENCES incident (org_id, id)
);
CREATE INDEX alert_incident_idx ON alert (incident_id);

CREATE TABLE incident_event (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  incident_id uuid NOT NULL,
  ts          timestamptz NOT NULL DEFAULT now(),
  kind        text NOT NULL,
  actor       text NOT NULL DEFAULT 'system',
  detail_json jsonb NOT NULL DEFAULT '{}',
  FOREIGN KEY (org_id, incident_id) REFERENCES incident (org_id, id) ON DELETE CASCADE
);
CREATE INDEX incident_event_idx ON incident_event (incident_id, ts);

-- The notify artifact's work queue: delayed, claimable, cancellable.
CREATE TABLE notification (
  id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id               uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  incident_id          uuid NOT NULL,
  user_id              uuid NOT NULL REFERENCES app_user(id),
  notification_rule_id uuid,
  contact_method_id    uuid NOT NULL,
  kind                 text NOT NULL,
  urgency              text NOT NULL DEFAULT 'high',
  step_index           int  NOT NULL DEFAULT 0,
  idempotency_key      text NOT NULL,
  send_after           timestamptz NOT NULL,
  state                text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','sent','failed','cancelled')),
  attempts             int  NOT NULL DEFAULT 0,
  max_attempts         int  NOT NULL DEFAULT 5,
  last_error           text,
  provider_ref         text,
  claimed_by           text,
  claimed_until        timestamptz,
  lease_token          uuid,
  created_at           timestamptz NOT NULL DEFAULT now(),
  delivered_at         timestamptz,
  UNIQUE (org_id, idempotency_key),
  FOREIGN KEY (org_id, incident_id) REFERENCES incident (org_id, id) ON DELETE CASCADE
);
CREATE INDEX notification_due_idx ON notification (send_after) WHERE state = 'pending';

CREATE TABLE evidence (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id       uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  incident_id  uuid NOT NULL,
  investigator text NOT NULL,
  collected_at timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz NOT NULL,
  body_json    jsonb NOT NULL,
  redacted     boolean NOT NULL DEFAULT true,
  FOREIGN KEY (org_id, incident_id) REFERENCES incident (org_id, id) ON DELETE CASCADE
);
CREATE INDEX evidence_incident_idx ON evidence (incident_id);
CREATE INDEX evidence_expiry_idx ON evidence (expires_at);

DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['incident','alert','incident_event','notification','evidence'] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY tenant_isolation ON %I TO openduty_app USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id())', t);
  END LOOP;
END $$;

-- Notification claim: cross-org, via the claim role and column grants only.
CREATE POLICY claim_all ON notification TO openduty_claim USING (true) WITH CHECK (true);
GRANT SELECT (id, org_id, incident_id, user_id, contact_method_id, kind, urgency, step_index, send_after, state,
              attempts, max_attempts, claimed_until, lease_token, idempotency_key)
  ON notification TO openduty_claim;
GRANT UPDATE (claimed_by, claimed_until, lease_token, attempts) ON notification TO openduty_claim;

-- Queue health for the self-monitoring gauges.
CREATE FUNCTION notification_stats()
  RETURNS TABLE (depth bigint, due_unclaimed bigint, oldest_due_age_seconds double precision, failed bigint,
                 last_delivered_at timestamptz)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT count(*) FILTER (WHERE state = 'pending'),
         count(*) FILTER (WHERE state = 'pending' AND send_after <= now() AND (claimed_until IS NULL OR claimed_until < now()) AND attempts < max_attempts),
         coalesce(extract(epoch FROM now() - min(send_after) FILTER (
           WHERE state = 'pending' AND send_after <= now() AND (claimed_until IS NULL OR claimed_until < now()) AND attempts < max_attempts)), 0),
         count(*) FILTER (WHERE state = 'failed'),
         max(delivered_at)
    FROM notification $$;
REVOKE ALL ON FUNCTION notification_stats() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION notification_stats() TO openduty_app;

-- The plan projection now also exposes the rule id (needed for idempotency keys).
DROP FUNCTION effective_notification_plan(uuid, uuid);
CREATE FUNCTION effective_notification_plan(p_org uuid, p_user uuid)
  RETURNS TABLE (rule_id uuid, contact_method_id uuid, kind text, delay_seconds int, urgency text)
  LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF p_org IS DISTINCT FROM app_org_id() THEN
    RAISE EXCEPTION 'org does not match current tenant context' USING ERRCODE = '42501';
  END IF;
  IF NOT user_in_org(p_user, p_org) THEN
    RETURN;
  END IF;
  RETURN QUERY
    SELECT r.id, r.contact_method_id, c.kind, r.delay_seconds, r.urgency
      FROM notification_rule r
      JOIN contact_method c ON c.id = r.contact_method_id AND c.user_id = r.user_id
     WHERE r.user_id = p_user
       AND r.org_id IS NOT DISTINCT FROM
           CASE WHEN EXISTS (SELECT 1 FROM notification_rule o
                              WHERE o.user_id = p_user AND o.org_id = p_org)
                THEN p_org ELSE NULL END
     ORDER BY r.delay_seconds, r.id;
END $$;
REVOKE ALL ON FUNCTION effective_notification_plan(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION effective_notification_plan(uuid, uuid) TO openduty_app;
