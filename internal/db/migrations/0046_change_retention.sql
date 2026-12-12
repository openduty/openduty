-- Change events can be added by hand, deleted, and expire. Retention is per organization.
ALTER TABLE org ADD COLUMN change_retention_days int NOT NULL DEFAULT 90 CHECK (change_retention_days BETWEEN 1 AND 3650);
ALTER TABLE change_event ADD COLUMN created_by uuid;  -- the member who added it by hand; NULL for one posted by a tool

-- Deletes change events older than each organization's retention. System-wide, like check_maintenance: called from
-- the maintenance timer, which has no organization context. Returns how many were deleted.
CREATE FUNCTION purge_change_events() RETURNS bigint
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n bigint;
BEGIN
  DELETE FROM change_event c USING org o
   WHERE c.org_id = o.id AND c.ts < now() - make_interval(days => o.change_retention_days);
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;
REVOKE ALL ON FUNCTION purge_change_events() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION purge_change_events() TO openduty_app;
