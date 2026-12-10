-- Row-level security for the tenancy tables.
-- The runtime role (openduty_app) is not the table owner and has no BYPASSRLS,
-- so these policies always apply to it. Migrations run as the owner.

-- Strict: fails hard if the org context was never set. A custom GUC that was
-- SET LOCAL earlier on a pooled connection reads back as '' afterwards, so
-- both NULL and '' must raise rather than silently match nothing.
CREATE FUNCTION app_org_id() RETURNS uuid
  LANGUAGE plpgsql STABLE AS $$
DECLARE v text := current_setting('app.current_org_id', true);
BEGIN
  IF v IS NULL OR v = '' THEN
    RAISE EXCEPTION 'app.current_org_id is not set' USING ERRCODE = '42501';
  END IF;
  RETURN v::uuid;
END $$;

-- Lenient variants for the few policies that must work with only one of the
-- two contexts set.
CREATE FUNCTION app_org_id_or_null() RETURNS uuid
  LANGUAGE sql STABLE AS $$ SELECT nullif(current_setting('app.current_org_id', true), '')::uuid $$;
CREATE FUNCTION app_user_id_or_null() RETURNS uuid
  LANGUAGE sql STABLE AS $$ SELECT nullif(current_setting('app.current_user_id', true), '')::uuid $$;

ALTER TABLE org        ENABLE ROW LEVEL SECURITY;
ALTER TABLE membership ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_user   ENABLE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON org
  USING (id = app_org_id()) WITH CHECK (id = app_org_id());

CREATE POLICY tenant_isolation ON membership
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- Global identity table: visible to oneself (user-settings flows) or to
-- members of the current org. CASE avoids evaluating the membership subquery
-- (which uses the strict policy) when no org context is set.
CREATE POLICY identity_visibility ON app_user FOR SELECT
  USING (
    id = app_user_id_or_null()
    OR CASE WHEN app_org_id_or_null() IS NULL THEN false
            ELSE EXISTS (SELECT 1 FROM membership m
                         WHERE m.user_id = app_user.id AND m.org_id = app_org_id_or_null())
       END
  );
CREATE POLICY identity_self_update ON app_user FOR UPDATE
  USING (id = app_user_id_or_null()) WITH CHECK (id = app_user_id_or_null());
-- No INSERT/DELETE policy: users are created through create_user() below.

-- Pre-tenant paths. SECURITY DEFINER (owned by the owner role, which is not
-- subject to RLS) functions that return only what the caller needs. The app
-- role never receives BYPASSRLS.
CREATE FUNCTION create_org(p_name text, p_slug text) RETURNS uuid
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS
  $$ INSERT INTO org (name, slug) VALUES (p_name, p_slug) RETURNING id $$;

CREATE FUNCTION create_user(p_email text, p_name text, p_timezone text DEFAULT 'UTC') RETURNS uuid
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS
  $$ INSERT INTO app_user (email, name, timezone) VALUES (p_email, p_name, p_timezone) RETURNING id $$;

-- First membership of an org (creator becomes owner). Refuses if the org
-- already has members, so it cannot be used to join an arbitrary org.
CREATE FUNCTION bootstrap_org_owner(p_org uuid, p_user uuid) RETURNS void
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM membership WHERE org_id = p_org) THEN
    RAISE EXCEPTION 'org already has members' USING ERRCODE = '42501';
  END IF;
  INSERT INTO membership (user_id, org_id, role) VALUES (p_user, p_org, 'owner');
END $$;

-- Org switcher: the orgs one user belongs to. Returns nothing else.
CREATE FUNCTION list_user_orgs(p_user uuid)
  RETURNS TABLE (org_id uuid, slug text, name text, role text)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS
  $$ SELECT o.id, o.slug, o.name, m.role
       FROM membership m JOIN org o ON o.id = m.org_id
      WHERE m.user_id = p_user ORDER BY o.name $$;

REVOKE ALL ON FUNCTION create_org(text,text), create_user(text,text,text),
  bootstrap_org_owner(uuid,uuid), list_user_orgs(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION create_org(text,text), create_user(text,text,text),
  bootstrap_org_owner(uuid,uuid), list_user_orgs(uuid) TO openduty_app;
GRANT EXECUTE ON FUNCTION app_org_id(), app_org_id_or_null(), app_user_id_or_null() TO openduty_app;
