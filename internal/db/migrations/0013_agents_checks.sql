-- Distributed checks: agents, enrolment, checks, assignments, results.

CREATE TABLE agent (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id          uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  name            text NOT NULL,
  labels          jsonb NOT NULL DEFAULT '{}'::jsonb,   -- set by the ENROLMENT, never by the agent
  state           text NOT NULL DEFAULT 'active' CHECK (state IN ('active','revoked')),
  session_hash    bytea NOT NULL,
  prev_session_hash bytea,
  prev_valid_until timestamptz,
  version         text NOT NULL DEFAULT '',
  protocol_minor  int NOT NULL DEFAULT 1,
  last_seen_at    timestamptz,
  clock_skew_ms   bigint NOT NULL DEFAULT 0,
  last_batch_seq  bigint NOT NULL DEFAULT 0,
  created_at      timestamptz NOT NULL DEFAULT now(),
  UNIQUE (org_id, id),
  UNIQUE (org_id, name)
);
CREATE UNIQUE INDEX agent_session_idx ON agent (session_hash);

CREATE TABLE agent_enrolment (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  token_hash  bytea NOT NULL UNIQUE,
  labels      jsonb NOT NULL DEFAULT '{}'::jsonb,
  expires_at  timestamptz NOT NULL,
  used_at     timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE check_def (
  id                      uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id                  uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  service_id              uuid NOT NULL,
  name                    text NOT NULL,
  kind                    text NOT NULL CHECK (kind IN ('http','tcp','tls','dns')),
  target                  text NOT NULL,
  interval_seconds        int NOT NULL CHECK (interval_seconds BETWEEN 10 AND 86400),
  timeout_seconds         int NOT NULL CHECK (timeout_seconds BETWEEN 1 AND 60),
  config_json             jsonb NOT NULL DEFAULT '{}'::jsonb,
  agent_selector_json     jsonb NOT NULL DEFAULT '{}'::jsonb,   -- label -> value; empty = every agent
  confirm_quorum          int NOT NULL DEFAULT 1 CHECK (confirm_quorum >= 1),
  confirm_window_seconds  int NOT NULL DEFAULT 180 CHECK (confirm_window_seconds >= 10),
  recovery_quorum         int NOT NULL DEFAULT 1 CHECK (recovery_quorum >= 1),
  recovery_window_seconds int NOT NULL DEFAULT 180 CHECK (recovery_window_seconds >= 10),
  enabled                 boolean NOT NULL DEFAULT true,
  version                 bigint NOT NULL DEFAULT 1,
  state                   text NOT NULL DEFAULT 'unknown' CHECK (state IN ('unknown','up','down','partial')),
  created_at              timestamptz NOT NULL DEFAULT now(),
  CHECK (timeout_seconds < interval_seconds),
  UNIQUE (org_id, name),
  UNIQUE (org_id, id),
  FOREIGN KEY (org_id, service_id) REFERENCES service (org_id, id) ON DELETE CASCADE
);

CREATE TABLE agent_assignment (
  org_id    uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  check_id  uuid NOT NULL,
  agent_id  uuid NOT NULL,
  PRIMARY KEY (check_id, agent_id),
  FOREIGN KEY (org_id, check_id) REFERENCES check_def (org_id, id) ON DELETE CASCADE,
  FOREIGN KEY (org_id, agent_id) REFERENCES agent (org_id, id) ON DELETE CASCADE
);
CREATE INDEX agent_assignment_agent_idx ON agent_assignment (agent_id);

-- Hot, small, constantly updated: low fillfactor leaves room for HOT updates.
CREATE TABLE check_agent_state (
  org_id        uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  check_id      uuid NOT NULL,
  agent_id      uuid NOT NULL,
  ok            boolean NOT NULL,
  changed_at    timestamptz NOT NULL DEFAULT now(),
  last_result_at timestamptz NOT NULL DEFAULT now(),
  last_fail_at  timestamptz,
  last_ok_at    timestamptz,
  PRIMARY KEY (check_id, agent_id),
  FOREIGN KEY (org_id, check_id) REFERENCES check_def (org_id, id) ON DELETE CASCADE
) WITH (fillfactor = 70);

-- Raw results, daily partitions. The primary key includes the partition key.
CREATE TABLE check_result (
  org_id      uuid NOT NULL,
  check_id    uuid NOT NULL,
  agent_id    uuid NOT NULL,
  ts          timestamptz NOT NULL,        -- skew-corrected, clamped
  received_at timestamptz NOT NULL,        -- stamped by the server, always
  replayed    boolean NOT NULL DEFAULT false,
  ok          boolean NOT NULL,
  latency_ms  int NOT NULL DEFAULT 0,
  error       text NOT NULL DEFAULT '',
  detail_json jsonb NOT NULL DEFAULT '{}'::jsonb,
  PRIMARY KEY (check_id, agent_id, ts)
) PARTITION BY RANGE (ts);

CREATE TABLE check_rollup_1m (
  org_id uuid NOT NULL, check_id uuid NOT NULL, agent_id uuid NOT NULL, bucket timestamptz NOT NULL,
  total int NOT NULL, failed int NOT NULL, latency_sum_ms bigint NOT NULL, latency_max_ms int NOT NULL,
  PRIMARY KEY (check_id, agent_id, bucket)
);
CREATE TABLE check_rollup_1h (
  org_id uuid NOT NULL, check_id uuid NOT NULL, agent_id uuid NOT NULL, bucket timestamptz NOT NULL,
  total int NOT NULL, failed int NOT NULL, latency_sum_ms bigint NOT NULL, latency_max_ms int NOT NULL,
  PRIMARY KEY (check_id, agent_id, bucket)
);

-- Gaps the agent reported (dropped buffer), kept so holes are explicit.
CREATE TABLE check_gap (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  org_id uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  agent_id uuid NOT NULL,
  from_ts timestamptz NOT NULL, to_ts timestamptz NOT NULL, dropped int NOT NULL,
  received_at timestamptz NOT NULL DEFAULT now()
);

DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['agent','agent_enrolment','check_def','agent_assignment','check_agent_state',
                           'check_result','check_rollup_1m','check_rollup_1h','check_gap'] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY tenant_isolation ON %I USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id())', t);
  END LOOP;
END $$;

-- ---- pre-tenant agent paths (SECURITY DEFINER; the app role has no BYPASSRLS) ----

-- Single-use enrolment. The org comes from the enrolment row, never from the caller.
CREATE FUNCTION agent_enrol(p_token bytea, p_name text, p_session bytea, p_version text, p_minor int)
  RETURNS TABLE (agent_id uuid, org_id uuid)
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE e agent_enrolment%ROWTYPE; v uuid;
BEGIN
  SELECT * INTO e FROM agent_enrolment WHERE token_hash = p_token FOR UPDATE;
  IF NOT FOUND OR e.used_at IS NOT NULL OR e.expires_at <= now() THEN
    RAISE EXCEPTION 'invalid enrolment token' USING ERRCODE = '28000';
  END IF;
  UPDATE agent_enrolment SET used_at = now() WHERE id = e.id;
  INSERT INTO agent (org_id, name, labels, session_hash, version, protocol_minor, last_seen_at)
    VALUES (e.org_id, left(coalesce(nullif(p_name,''), 'agent'), 80) || '-' || substr(md5(random()::text), 1, 6), e.labels, p_session, p_version, p_minor, now())
    RETURNING id INTO v;
  RETURN QUERY SELECT v, e.org_id;
END $$;

-- Session -> identity. Revoked agents resolve to nothing, immediately.
-- The previous token stays valid for two minutes so a rotation lost in transit
-- does not lock an agent out.
CREATE FUNCTION agent_resolve_session(p_hash bytea)
  RETURNS TABLE (agent_id uuid, org_id uuid)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT a.id, a.org_id FROM agent a
   WHERE a.state = 'active'
     AND (a.session_hash = p_hash OR (a.prev_session_hash = p_hash AND a.prev_valid_until > now()))
   LIMIT 1 $$;

CREATE FUNCTION agent_rotate_session(p_agent uuid, p_new bytea) RETURNS void
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE agent SET prev_session_hash = session_hash, prev_valid_until = now() + interval '2 minutes', session_hash = p_new
   WHERE id = p_agent AND state = 'active' $$;

-- Coarse liveness write: at most once per 30s per agent (keeps the hot table quiet).
CREATE FUNCTION agent_touch(p_agent uuid, p_version text, p_minor int, p_skew_ms bigint) RETURNS void
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE agent SET last_seen_at = now(), version = p_version, protocol_minor = p_minor, clock_skew_ms = p_skew_ms
   WHERE id = p_agent AND (last_seen_at IS NULL OR last_seen_at < now() - interval '30 seconds'
                           OR version <> p_version OR protocol_minor <> p_minor) $$;

CREATE FUNCTION agent_is_active(p_agent uuid) RETURNS boolean
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM agent WHERE id = p_agent AND state = 'active') $$;

REVOKE ALL ON FUNCTION agent_enrol(bytea,text,bytea,text,int), agent_resolve_session(bytea), agent_rotate_session(uuid,bytea),
  agent_touch(uuid,text,int,bigint), agent_is_active(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION agent_enrol(bytea,text,bytea,text,int), agent_resolve_session(bytea), agent_rotate_session(uuid,bytea),
  agent_touch(uuid,text,int,bigint), agent_is_active(uuid) TO openduty_app;

-- ---- partition management and rollups (run from a system timer) ----

CREATE FUNCTION ensure_check_result_partitions(p_from date, p_days int) RETURNS int
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE d date; n int := 0; part text;
BEGIN
  FOR i IN 0 .. p_days LOOP
    d := p_from + i;
    part := 'check_result_' || to_char(d, 'YYYYMMDD');
    IF to_regclass('public.' || part) IS NULL THEN
      EXECUTE format('CREATE TABLE %I PARTITION OF check_result FOR VALUES FROM (%L) TO (%L)', part, d::timestamptz, (d + 1)::timestamptz);
      EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', part);
      EXECUTE format('CREATE POLICY tenant_isolation ON %I USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id())', part);
      EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO openduty_app', part);
      n := n + 1;
    END IF;
  END LOOP;
  RETURN n;
END $$;

-- Rolls up and drops raw partitions older than 24h, rolls 1m up to 1h after 7d,
-- prunes 1h after 400d. Idempotent: a rollup row is recomputed from its source.
CREATE FUNCTION check_maintenance(p_now timestamptz DEFAULT now()) RETURNS TABLE (partitions_created int, partitions_dropped int)
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r record; created int; dropped int := 0; lo timestamptz; hi timestamptz;
BEGIN
  created := ensure_check_result_partitions((p_now AT TIME ZONE 'UTC')::date - 1, 4);
  FOR r IN
    SELECT c.relname, pg_get_expr(c.relpartbound, c.oid) AS bound
      FROM pg_class c JOIN pg_inherits i ON i.inhrelid = c.oid JOIN pg_class p ON p.oid = i.inhparent
     WHERE p.relname = 'check_result' AND c.relnamespace = 'public'::regnamespace
  LOOP
    lo := (regexp_match(r.bound, 'FROM \(''([^'']+)''\)'))[1]::timestamptz;
    hi := (regexp_match(r.bound, 'TO \(''([^'']+)''\)'))[1]::timestamptz;
    IF hi <= p_now - interval '24 hours' THEN
      INSERT INTO check_rollup_1m (org_id, check_id, agent_id, bucket, total, failed, latency_sum_ms, latency_max_ms)
        SELECT org_id, check_id, agent_id, date_trunc('minute', ts), count(*), count(*) FILTER (WHERE NOT ok), sum(latency_ms), max(latency_ms)
          FROM check_result WHERE ts >= lo AND ts < hi GROUP BY 1,2,3,4
        ON CONFLICT (check_id, agent_id, bucket) DO UPDATE
          SET total = EXCLUDED.total, failed = EXCLUDED.failed, latency_sum_ms = EXCLUDED.latency_sum_ms, latency_max_ms = EXCLUDED.latency_max_ms;
      EXECUTE format('DROP TABLE %I', r.relname);
      dropped := dropped + 1;
    END IF;
  END LOOP;
  INSERT INTO check_rollup_1h (org_id, check_id, agent_id, bucket, total, failed, latency_sum_ms, latency_max_ms)
    SELECT org_id, check_id, agent_id, date_trunc('hour', bucket), sum(total), sum(failed), sum(latency_sum_ms), max(latency_max_ms)
      FROM check_rollup_1m WHERE bucket < date_trunc('hour', p_now - interval '7 days') GROUP BY 1,2,3,4
    ON CONFLICT (check_id, agent_id, bucket) DO UPDATE
      SET total = EXCLUDED.total, failed = EXCLUDED.failed, latency_sum_ms = EXCLUDED.latency_sum_ms, latency_max_ms = EXCLUDED.latency_max_ms;
  DELETE FROM check_rollup_1m WHERE bucket < date_trunc('hour', p_now - interval '7 days');
  DELETE FROM check_rollup_1h WHERE bucket < p_now - interval '400 days';
  RETURN QUERY SELECT created, dropped;
END $$;
REVOKE ALL ON FUNCTION ensure_check_result_partitions(date,int), check_maintenance(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION ensure_check_result_partitions(date,int), check_maintenance(timestamptz) TO openduty_app;

SELECT ensure_check_result_partitions((now() AT TIME ZONE 'UTC')::date - 1, 4);
