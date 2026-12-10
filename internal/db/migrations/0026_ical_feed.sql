-- A secret calendar address per person and organization. Only a hash is stored: the address
-- is shown once when created, and creating a new one replaces (revokes) the old.
CREATE TABLE ical_token (
  org_id     uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  user_id    uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  token_hash bytea NOT NULL UNIQUE,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, user_id)
);
ALTER TABLE ical_token ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ical_token
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- The only unauthenticated read: one person's shifts, from the last week to the end of the
-- materialized horizon. A person with no shifts still gets one row (shift columns null), so the
-- caller can tell "empty calendar" from "unknown token", which returns no rows. Returns nothing
-- either for a person who has left the organization.
CREATE FUNCTION ical_feed(p_hash bytea)
  RETURNS TABLE (person text, org_name text, schedule text, schedule_id uuid, starts_at timestamptz, ends_at timestamptz, source text)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT u.name, o.name, sc.name, sc.id, sh.starts_at_utc, sh.ends_at_utc, sh.source
    FROM ical_token t
    JOIN membership m ON m.user_id = t.user_id AND m.org_id = t.org_id
    JOIN app_user u ON u.id = t.user_id
    JOIN org o ON o.id = t.org_id
    LEFT JOIN shift sh ON sh.org_id = t.org_id AND sh.user_id = t.user_id AND sh.ends_at_utc > now() - interval '7 days'
    LEFT JOIN schedule sc ON sc.id = sh.schedule_id AND sc.org_id = sh.org_id
   WHERE t.token_hash = p_hash
   ORDER BY sh.starts_at_utc, sc.id LIMIT 5000 $$;
REVOKE ALL ON FUNCTION ical_feed(bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION ical_feed(bytea) TO openduty_app;
