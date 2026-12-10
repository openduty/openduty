-- Credentials, sessions, first-boot default org, per-org quotas.

-- Secrets tables: the runtime role has RLS-denied direct access; everything
-- goes through narrow SECURITY DEFINER functions.
CREATE TABLE app_user_credential (
  user_id       uuid PRIMARY KEY REFERENCES app_user(id) ON DELETE CASCADE,
  password_hash text NOT NULL,
  updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE session (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id    uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  token_hash bytea NOT NULL UNIQUE,
  created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL,
  revoked_at timestamptz
);
CREATE INDEX session_user_idx ON session (user_id);
ALTER TABLE app_user_credential ENABLE ROW LEVEL SECURITY;
ALTER TABLE session             ENABLE ROW LEVEL SECURITY;
CREATE POLICY deny_all ON app_user_credential USING (false) WITH CHECK (false);
CREATE POLICY deny_all ON session             USING (false) WITH CHECK (false);

CREATE FUNCTION set_password(p_user uuid, p_hash text) RETURNS void
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  INSERT INTO app_user_credential (user_id, password_hash) VALUES (p_user, p_hash)
  ON CONFLICT (user_id) DO UPDATE SET password_hash = EXCLUDED.password_hash, updated_at = now() $$;

CREATE FUNCTION get_login(p_email text) RETURNS TABLE (user_id uuid, password_hash text)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT u.id, c.password_hash FROM app_user u JOIN app_user_credential c ON c.user_id = u.id
   WHERE lower(u.email) = lower(p_email) $$;

CREATE FUNCTION create_session(p_user uuid, p_token_hash bytea, p_ttl_seconds int) RETURNS void
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  INSERT INTO session (user_id, token_hash, expires_at)
  VALUES (p_user, p_token_hash, now() + make_interval(secs => p_ttl_seconds)) $$;

-- Pre-tenant lookup: session token -> user. Returns nothing if expired/revoked.
CREATE FUNCTION resolve_session(p_token_hash bytea) RETURNS uuid
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT user_id FROM session
   WHERE token_hash = p_token_hash AND revoked_at IS NULL AND expires_at > now() $$;

CREATE FUNCTION revoke_session(p_token_hash bytea) RETURNS void
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE session SET revoked_at = now() WHERE token_hash = p_token_hash AND revoked_at IS NULL $$;

-- First boot: create the default org iff no real org exists. Idempotent and
-- safe if several processes start at once. Returns the default org's id, or
-- NULL when other orgs exist but none is the default (a multi-tenant deployment).
CREATE FUNCTION ensure_default_org() RETURNS uuid
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE v uuid;
BEGIN
  PERFORM pg_advisory_xact_lock(7283002);
  SELECT id INTO v FROM org WHERE slug = 'default';
  IF v IS NOT NULL THEN RETURN v; END IF;
  IF EXISTS (SELECT 1 FROM org WHERE id <> '00000000-0000-0000-0000-000000000000') THEN
    RETURN NULL;
  END IF;
  INSERT INTO org (name, slug) VALUES ('Default', 'default') RETURNING id INTO v;
  RETURN v;
END $$;

-- Quotas are per-org and absent means unlimited.
CREATE TABLE org_quota (
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  key         text NOT NULL,
  limit_value bigint NOT NULL CHECK (limit_value >= 0),
  PRIMARY KEY (org_id, key)
);
ALTER TABLE org_quota ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON org_quota
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

REVOKE ALL ON FUNCTION set_password(uuid,text), get_login(text), create_session(uuid,bytea,int),
  resolve_session(bytea), revoke_session(bytea), ensure_default_org() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION set_password(uuid,text), get_login(text), create_session(uuid,bytea,int),
  resolve_session(bytea), revoke_session(bytea), ensure_default_org() TO openduty_app;
