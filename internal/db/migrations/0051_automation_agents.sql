-- Automation agents: a named machine principal with its own token, for software that reads OpenDuty or acts on
-- incidents (a coding agent, a chat bot, a script). It is not a person: it has no password, no membership, no
-- contact methods and no place in any schedule or escalation, so nothing can page it and it cannot be promoted.
-- Its role is read-only or responder, never admin or owner, and it may call only the routes its scopes name.
CREATE TABLE automation_agent (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id          uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  name            text NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9-]{0,39}$'),
  role            text NOT NULL CHECK (role IN ('viewer','responder')),
  scopes          text[] NOT NULL CHECK (scopes <@ ARRAY['read','ack','snooze','note','resolve']::text[] AND cardinality(scopes) >= 1),
  token_hash      bytea NOT NULL UNIQUE,
  token_hint      text NOT NULL,
  expires_at      timestamptz,
  revoked_at      timestamptz,
  rate_per_minute int NOT NULL DEFAULT 60 CHECK (rate_per_minute BETWEEN 1 AND 600),
  created_by      uuid,
  created_at      timestamptz NOT NULL DEFAULT now(),
  last_used_at    timestamptz,
  UNIQUE (org_id, name),
  -- A read-only agent holds no write scope.
  CHECK (role = 'responder' OR scopes = ARRAY['read']::text[])
);
ALTER TABLE automation_agent ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON automation_agent
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- Pre-tenant lookup: token -> the agent, or nothing if it is unknown, revoked or expired. Records when it was last
-- used, at most once a minute.
CREATE FUNCTION resolve_automation_token(p_hash bytea)
  RETURNS TABLE (id uuid, org_id uuid, name text, role text, scopes text[], rate_per_minute int)
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE automation_agent a SET last_used_at = now()
   WHERE a.token_hash = p_hash AND a.revoked_at IS NULL AND (a.expires_at IS NULL OR a.expires_at > now())
     AND (a.last_used_at IS NULL OR a.last_used_at < now() - interval '1 minute');
  RETURN QUERY SELECT a.id, a.org_id, a.name, a.role, a.scopes, a.rate_per_minute FROM automation_agent a
   WHERE a.token_hash = p_hash AND a.revoked_at IS NULL AND (a.expires_at IS NULL OR a.expires_at > now());
END $$;
REVOKE ALL ON FUNCTION resolve_automation_token(bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION resolve_automation_token(bytea) TO openduty_app;
