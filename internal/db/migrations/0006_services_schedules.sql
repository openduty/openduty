-- Services, escalation policies, schedules and materialized shifts.

ALTER TABLE contact_method DROP CONSTRAINT contact_method_kind_check;
ALTER TABLE contact_method ADD CONSTRAINT contact_method_kind_check CHECK (kind IN
  ('push','sms','voice','email','telegram','slack_dm','pushover','ntfy','webhook'));

CREATE TABLE escalation_policy (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id       uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  name         text NOT NULL,
  repeat_count int  NOT NULL DEFAULT 0 CHECK (repeat_count >= 0),
  UNIQUE (org_id, name),
  UNIQUE (org_id, id)
);

CREATE TABLE service (
  id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id               uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  name                 text NOT NULL,
  slug                 text NOT NULL,
  escalation_policy_id uuid NOT NULL,
  auto_resolve_seconds int,
  created_at           timestamptz NOT NULL DEFAULT now(),
  UNIQUE (org_id, slug),
  UNIQUE (org_id, id),
  FOREIGN KEY (org_id, escalation_policy_id) REFERENCES escalation_policy (org_id, id)
);

-- Per-service ingest tokens: hashed at rest, rotatable (several may be live).
CREATE TABLE service_token (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id     uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  service_id uuid NOT NULL,
  token_hash bytea NOT NULL UNIQUE,
  created_at timestamptz NOT NULL DEFAULT now(),
  revoked_at timestamptz,
  FOREIGN KEY (org_id, service_id) REFERENCES service (org_id, id) ON DELETE CASCADE
);

-- The org's fallback service receives "escalation exhausted" incidents.
ALTER TABLE org ADD COLUMN fallback_service_id uuid;

CREATE TABLE schedule (
  id       uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id   uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  name     text NOT NULL,
  timezone text NOT NULL DEFAULT 'UTC',
  UNIQUE (org_id, name),
  UNIQUE (org_id, id)
);

CREATE TABLE schedule_layer (
  id                   uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id               uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  schedule_id          uuid NOT NULL,
  layer_index          int  NOT NULL,           -- higher index wins where layers overlap
  rotation_kind        text NOT NULL CHECK (rotation_kind IN ('daily','weekly','custom')),
  shift_length_seconds int,                     -- required for 'custom'
  handoff_at_utc       timestamptz NOT NULL,    -- anchor of the first shift
  users_json           jsonb NOT NULL,          -- ordered array of user ids
  UNIQUE (schedule_id, layer_index),
  FOREIGN KEY (org_id, schedule_id) REFERENCES schedule (org_id, id) ON DELETE CASCADE
);

CREATE TABLE override (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id        uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  schedule_id   uuid NOT NULL,
  user_id       uuid NOT NULL REFERENCES app_user(id),
  starts_at_utc timestamptz NOT NULL,
  ends_at_utc   timestamptz NOT NULL,
  CHECK (ends_at_utc > starts_at_utc),
  FOREIGN KEY (org_id, schedule_id) REFERENCES schedule (org_id, id) ON DELETE CASCADE
);

-- Materialized shifts: "who is on call at T" is one indexed range lookup.
CREATE TABLE shift (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id        uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  schedule_id   uuid NOT NULL,
  user_id       uuid NOT NULL REFERENCES app_user(id),
  starts_at_utc timestamptz NOT NULL,
  ends_at_utc   timestamptz NOT NULL,
  source        text NOT NULL CHECK (source IN ('layer','override')),
  CHECK (ends_at_utc > starts_at_utc),
  FOREIGN KEY (org_id, schedule_id) REFERENCES schedule (org_id, id) ON DELETE CASCADE
);
CREATE INDEX shift_lookup_idx ON shift (schedule_id, starts_at_utc, ends_at_utc);

CREATE TABLE escalation_step (
  org_id        uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  policy_id     uuid NOT NULL,
  step_index    int  NOT NULL,
  delay_seconds int  NOT NULL DEFAULT 0 CHECK (delay_seconds >= 0), -- delay before this step runs
  target_kind   text NOT NULL CHECK (target_kind IN ('schedule','user')),
  target_id     uuid NOT NULL,
  PRIMARY KEY (policy_id, step_index),
  FOREIGN KEY (org_id, policy_id) REFERENCES escalation_policy (org_id, id) ON DELETE CASCADE
);

DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['escalation_policy','service','service_token','schedule','schedule_layer',
                           'override','shift','escalation_step'] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY tenant_isolation ON %I USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id())', t);
  END LOOP;
END $$;

-- Pre-tenant lookup for ingest: token hash -> (org, service). Nothing else.
CREATE FUNCTION resolve_ingest_token(p_hash bytea) RETURNS TABLE (org_id uuid, service_id uuid)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT org_id, service_id FROM service_token WHERE token_hash = p_hash AND revoked_at IS NULL $$;
REVOKE ALL ON FUNCTION resolve_ingest_token(bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION resolve_ingest_token(bytea) TO openduty_app;

-- Shift-horizon gauge: per schedule, how far ahead shifts are materialized.
CREATE FUNCTION schedule_horizons() RETURNS TABLE (schedule_id uuid, horizon_seconds double precision)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, coalesce(extract(epoch FROM max(sh.ends_at_utc) - now()), 0)
    FROM schedule s LEFT JOIN shift sh ON sh.schedule_id = s.id
   GROUP BY s.id $$;
REVOKE ALL ON FUNCTION schedule_horizons() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION schedule_horizons() TO openduty_app;
