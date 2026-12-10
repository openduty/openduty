-- Evidence retention policy and heartbeats (dead-man switches).

ALTER TABLE org ADD COLUMN evidence_retention_days int NOT NULL DEFAULT 60
  CHECK (evidence_retention_days BETWEEN 1 AND 3650);

CREATE TABLE heartbeat (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id          uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  service_id      uuid NOT NULL,
  name            text NOT NULL,
  ping_token_hash bytea NOT NULL UNIQUE,
  interval_seconds int NOT NULL CHECK (interval_seconds >= 10),
  grace_seconds   int NOT NULL DEFAULT 60 CHECK (grace_seconds >= 0),
  state           text NOT NULL DEFAULT 'new' CHECK (state IN ('new','up','down')),
  last_ping_at    timestamptz,
  last_start_at   timestamptz,
  last_status     text,
  last_duration_ms bigint,
  expected_by     timestamptz NOT NULL,
  created_at      timestamptz NOT NULL DEFAULT now(),
  UNIQUE (org_id, name),
  UNIQUE (org_id, id),
  FOREIGN KEY (org_id, service_id) REFERENCES service (org_id, id) ON DELETE CASCADE
);
ALTER TABLE heartbeat ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON heartbeat USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- The ping hot path: ONE statement, no tenant context, minimal row update.
-- Returns what the caller needs to decide on follow-up (recovery, failure).
-- kind: success | start | fail
CREATE FUNCTION record_ping(p_hash bytea, p_kind text)
  RETURNS TABLE (org_id uuid, heartbeat_id uuid, service_id uuid, was_down boolean, duration_ms bigint)
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH prev AS (
    SELECT id, state AS old_state, last_start_at AS old_start FROM heartbeat WHERE ping_token_hash = p_hash FOR UPDATE
  ), upd AS (
    UPDATE heartbeat h SET
        last_ping_at  = CASE WHEN p_kind = 'start' THEN h.last_ping_at ELSE now() END,
        last_start_at = CASE WHEN p_kind = 'start' THEN now() ELSE h.last_start_at END,
        last_status   = p_kind,
        last_duration_ms = CASE WHEN p_kind = 'success' AND prev.old_start IS NOT NULL
                                THEN (extract(epoch FROM now() - prev.old_start) * 1000)::bigint ELSE h.last_duration_ms END,
        state         = CASE WHEN p_kind = 'success' THEN 'up' WHEN p_kind = 'fail' THEN h.state ELSE h.state END,
        expected_by   = CASE WHEN p_kind = 'start' THEN h.expected_by
                             ELSE now() + make_interval(secs => h.interval_seconds + h.grace_seconds) END
      FROM prev WHERE h.id = prev.id
    RETURNING h.org_id, h.id, h.service_id, prev.old_state = 'down' AS was_down, h.last_duration_ms
  ) SELECT * FROM upd $$;
REVOKE ALL ON FUNCTION record_ping(bytea, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION record_ping(bytea, text) TO openduty_app;
