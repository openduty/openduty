-- Files a check keeps with a failing result: today, the screenshot a browser journey takes at the step that
-- failed. They are kept apart from check_result so the result stays small, can be read by fewer roles than
-- the history, and can expire on its own schedule (the organization's evidence retention).
CREATE TABLE check_artifact (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id       uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  check_id     uuid NOT NULL,
  kind         text NOT NULL DEFAULT 'screenshot' CHECK (kind IN ('screenshot')),
  content_type text NOT NULL CHECK (content_type = 'image/png'),
  size_bytes   int  NOT NULL CHECK (size_bytes BETWEEN 1 AND 524288),
  content      bytea NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  FOREIGN KEY (org_id, check_id) REFERENCES check_def (org_id, id) ON DELETE CASCADE
);
CREATE INDEX check_artifact_check_idx ON check_artifact (check_id, created_at DESC);
ALTER TABLE check_artifact ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON check_artifact USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- Deletes artifacts older than each organization's evidence retention. System-wide, like purge_change_events:
-- called from the maintenance timer, which has no organization context.
CREATE FUNCTION purge_check_artifacts() RETURNS bigint
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n bigint;
BEGIN
  DELETE FROM check_artifact a USING org o
   WHERE a.org_id = o.id AND a.created_at < now() - make_interval(days => o.evidence_retention_days);
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;
REVOKE ALL ON FUNCTION purge_check_artifacts() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION purge_check_artifacts() TO openduty_app;
