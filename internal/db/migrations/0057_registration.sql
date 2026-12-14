-- Instance-wide settings, and open registration: a visitor makes an account and a new organization of their own, and
-- becomes its owner. Nothing here gives access to anyone else's organization.
--
-- instance_setting is not tenant data: it is one row per setting for the whole installation. The app role has no
-- grant on the table; it reaches it only through the functions below.
CREATE TABLE instance_setting (
  key        text PRIMARY KEY,
  value      text NOT NULL,
  updated_by uuid REFERENCES app_user(id) ON DELETE SET NULL,
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE FUNCTION get_instance_setting(p_key text) RETURNS text
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS
  $$ SELECT value FROM instance_setting WHERE key = p_key $$;

CREATE FUNCTION set_instance_setting(p_key text, p_value text, p_user uuid) RETURNS void
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  INSERT INTO instance_setting (key, value, updated_by) VALUES (p_key, p_value, p_user)
  ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_by = EXCLUDED.updated_by, updated_at = now() $$;

-- The people who run the installation: the owners of the default organization (the one created on first start).
CREATE FUNCTION is_instance_admin(p_user uuid) RETURNS boolean
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM membership m JOIN org o ON o.id = m.org_id
                  WHERE o.slug = 'default' AND m.user_id = p_user AND m.role = 'owner') $$;

-- One transaction: the user, their password, a new organization, and the ownership. An email that is already taken
-- (in any letter case) raises unique_violation and leaves nothing behind.
CREATE FUNCTION register_account(p_email text, p_name text, p_hash text, p_org_name text, p_slug text)
  RETURNS TABLE (user_id uuid, org_id uuid)
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE u uuid; o uuid;
BEGIN
  IF EXISTS (SELECT 1 FROM app_user WHERE lower(email) = lower(p_email)) THEN
    RAISE EXCEPTION 'email already registered' USING ERRCODE = '23505';
  END IF;
  INSERT INTO app_user (email, name) VALUES (p_email, p_name) RETURNING id INTO u;
  INSERT INTO app_user_credential (user_id, password_hash) VALUES (u, p_hash);
  INSERT INTO org (name, slug) VALUES (p_org_name, p_slug) RETURNING id INTO o;
  INSERT INTO membership (user_id, org_id, role) VALUES (u, o, 'owner');
  RETURN QUERY SELECT u, o;
END $$;

REVOKE ALL ON FUNCTION get_instance_setting(text), set_instance_setting(text,text,uuid), is_instance_admin(uuid),
  register_account(text,text,text,text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION get_instance_setting(text), set_instance_setting(text,text,uuid), is_instance_admin(uuid),
  register_account(text,text,text,text,text) TO openduty_app;
