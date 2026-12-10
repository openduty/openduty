-- Heartbeats: an optional longest-allowed run time. A job pings /start when it
-- begins and success or fail when it ends; if it is still running after
-- max_duration_seconds, an incident is raised, and resolved when it finishes.
ALTER TABLE heartbeat
  ADD COLUMN max_duration_seconds int CHECK (max_duration_seconds BETWEEN 1 AND 604800),
  ADD COLUMN overrun boolean NOT NULL DEFAULT false;

-- The ping hot path stays ONE statement. It now also reports the run-time limit
-- (so the caller knows whether to arm an overrun timer) and whether an overrun
-- incident is open (so a finishing ping knows to resolve it).
DROP FUNCTION record_ping(bytea, text);
CREATE FUNCTION record_ping(p_hash bytea, p_kind text)
  RETURNS TABLE (org_id uuid, heartbeat_id uuid, service_id uuid, was_down boolean, duration_ms bigint,
                 max_duration_seconds int, was_overrun boolean)
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH prev AS (
    SELECT id, state AS old_state, last_start_at AS old_start, overrun AS old_overrun
      FROM heartbeat WHERE ping_token_hash = p_hash FOR UPDATE
  ), upd AS (
    UPDATE heartbeat h SET
        last_ping_at  = CASE WHEN p_kind = 'start' THEN h.last_ping_at ELSE now() END,
        last_start_at = CASE WHEN p_kind = 'start' THEN now() ELSE h.last_start_at END,
        last_status   = p_kind,
        last_duration_ms = CASE WHEN p_kind = 'success' AND prev.old_start IS NOT NULL
                                THEN (extract(epoch FROM now() - prev.old_start) * 1000)::bigint ELSE h.last_duration_ms END,
        state         = CASE WHEN p_kind = 'success' THEN 'up' WHEN p_kind = 'fail' THEN h.state ELSE h.state END,
        expected_by   = CASE WHEN p_kind = 'start' THEN h.expected_by
                             ELSE now() + make_interval(secs => h.interval_seconds + h.grace_seconds) END,
        overrun       = CASE WHEN p_kind = 'start' THEN h.overrun ELSE false END
      FROM prev WHERE h.id = prev.id
    RETURNING h.org_id, h.id, h.service_id, prev.old_state = 'down' AS was_down, h.last_duration_ms,
              h.max_duration_seconds, prev.old_overrun
  ) SELECT * FROM upd $$;
REVOKE ALL ON FUNCTION record_ping(bytea, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION record_ping(bytea, text) TO openduty_app;
