-- Durable timer queue. Rows are claimed with FOR UPDATE SKIP LOCKED by any
-- number of timer replicas; there is no leader election.

-- System jobs (outbound heartbeat, partition maintenance, ...) are ordinary
-- tenant rows owned by a reserved system org, so every timer carries org_id.
INSERT INTO org (id, name, slug)
VALUES ('00000000-0000-0000-0000-000000000000', 'system', '_system');

CREATE TABLE timer (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id        uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  kind          text NOT NULL,
  subject_id    uuid,
  payload       jsonb NOT NULL DEFAULT '{}',
  dedupe_key    text,
  due_at        timestamptz NOT NULL,
  claimed_by    text,
  claimed_until timestamptz,
  lease_token   uuid,
  attempts      int NOT NULL DEFAULT 0,
  max_attempts  int NOT NULL DEFAULT 5 CHECK (max_attempts > 0),
  last_error    text,
  created_at    timestamptz NOT NULL DEFAULT now(),
  UNIQUE (org_id, dedupe_key)
);
CREATE INDEX timer_due_idx ON timer (due_at);

ALTER TABLE timer ENABLE ROW LEVEL SECURITY;

-- Normal runtime access is tenant-scoped like everything else.
CREATE POLICY tenant_isolation ON timer TO openduty_app
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- The claim role sees all rows, but only through column grants that permit the
-- claim query and nothing else. Workers then act under per-org tenant context.
CREATE POLICY claim_all ON timer TO openduty_claim USING (true) WITH CHECK (true);
GRANT USAGE ON SCHEMA public TO openduty_claim;
GRANT SELECT (id, org_id, kind, subject_id, payload, due_at, claimed_until, attempts, max_attempts, lease_token)
  ON timer TO openduty_claim;
GRANT UPDATE (claimed_by, claimed_until, lease_token, attempts) ON timer TO openduty_claim;

-- Queue health numbers (no tenant data) for the self-monitoring gauges.
CREATE FUNCTION timer_stats()
  RETURNS TABLE (depth bigint, due_unclaimed bigint, oldest_due_age_seconds double precision, stuck bigint)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT count(*),
         count(*) FILTER (WHERE due_at <= now() AND (claimed_until IS NULL OR claimed_until < now()) AND attempts < max_attempts),
         coalesce(extract(epoch FROM now() - min(due_at) FILTER (
           WHERE due_at <= now() AND (claimed_until IS NULL OR claimed_until < now()) AND attempts < max_attempts)), 0),
         count(*) FILTER (WHERE attempts >= max_attempts)
    FROM timer $$;
REVOKE ALL ON FUNCTION timer_stats() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION timer_stats() TO openduty_app;
