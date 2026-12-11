-- Hosted locations: agents an operator runs for every customer. An organization turns a location on;
-- the operator's agent then serves that organization through an ordinary agent of its own (labelled
-- hosted=true and hosted_location=<slug>), so assignments, results, quorum and tenancy work exactly as for
-- an agent the customer installed. Nothing about a customer is shared with another.
CREATE TABLE hosted_enable (
  org_id     uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  location   text NOT NULL CHECK (location ~ '^[a-z0-9][a-z0-9-]{1,23}$'),
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, location)
);
ALTER TABLE hosted_enable ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON hosted_enable
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- The operator's view: which organizations want this location. Reached only after the API has checked the
-- location's token.
CREATE FUNCTION hosted_tenants(p_location text) RETURNS SETOF uuid
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS
  $$ SELECT org_id FROM hosted_enable WHERE location = p_location ORDER BY org_id $$;

-- Lets the location's agent enrol for an organization that enabled it. Any earlier agent of this
-- organization at this location is revoked, so a lost state directory leaves nothing behind that could
-- still connect. Returns false when the organization has not enabled the location.
CREATE FUNCTION hosted_issue_enrolment(p_location text, p_org uuid, p_token_hash bytea) RETURNS boolean
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM hosted_enable WHERE org_id = p_org AND location = p_location) THEN
    RETURN false;
  END IF;
  UPDATE agent SET state = 'revoked'
   WHERE org_id = p_org AND state = 'active' AND labels->>'hosted_location' = p_location;
  DELETE FROM agent_enrolment
   WHERE org_id = p_org AND used_at IS NULL AND labels->>'hosted_location' = p_location;
  INSERT INTO agent_enrolment (org_id, token_hash, labels, expires_at)
    VALUES (p_org, p_token_hash, jsonb_build_object('hosted', 'true', 'hosted_location', p_location), now() + interval '15 minutes');
  RETURN true;
END $$;

REVOKE ALL ON FUNCTION hosted_tenants(text), hosted_issue_enrolment(text, uuid, bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hosted_tenants(text), hosted_issue_enrolment(text, uuid, bytea) TO openduty_app;
