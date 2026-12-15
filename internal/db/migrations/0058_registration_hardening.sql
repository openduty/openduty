-- Registration hardening (issue #122): email verification, a sign-up limit kept in the database, default quotas that
-- are enforced, and an explicit list of the people who run the installation.
--
-- SQLSTATEs used here are in the application-defined class OD:
--   OD401  the account's email address is not verified yet
--   OD402  an organization quota would be exceeded
--   OD403  the change would leave the installation with no administrator
--   OD404  no such account

-- ---------------------------------------------------------------------------------------------------------------
-- Email verification. email_verify_pending is true only for an account that registered itself while verification
-- was required; every other account (invited, single sign-on, the first owner, everyone that exists today) is false
-- and so unaffected. email_verified_at records when the address was confirmed.
ALTER TABLE app_user ADD COLUMN email_verified_at timestamptz;
ALTER TABLE app_user ADD COLUMN email_verify_pending boolean NOT NULL DEFAULT false;

-- A session can never be created for an account that has not confirmed its address. Every way of signing in (password,
-- second factor, single sign-on, registration) ends here, so none can be forgotten.
CREATE OR REPLACE FUNCTION create_session(p_user uuid, p_token_hash bytea, p_ttl_seconds int) RETURNS void
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM app_user WHERE id = p_user AND email_verify_pending) THEN
    RAISE EXCEPTION 'email address not verified' USING ERRCODE = 'OD401';
  END IF;
  INSERT INTO session (user_id, token_hash, expires_at)
  VALUES (p_user, p_token_hash, now() + make_interval(secs => p_ttl_seconds));
END $$;

-- Whether the account is waiting for its address to be confirmed.
CREATE FUNCTION account_pending_verify(p_user uuid) RETURNS boolean
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT email_verify_pending FROM app_user WHERE id = p_user), false) $$;

-- Confirms the address. True when this call changed anything, so a link opened twice is harmless.
CREATE FUNCTION verify_email(p_user uuid) RETURNS boolean
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  UPDATE app_user SET email_verify_pending = false, email_verified_at = now()
   WHERE id = p_user AND email_verify_pending;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n > 0;
END $$;

-- The address a verification message goes to, only while the account is still waiting. The delivery worker reads it
-- when it sends, so the address never sits on the queue row.
CREATE FUNCTION account_verify_address(p_user uuid) RETURNS text
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT email FROM app_user WHERE id = p_user AND email_verify_pending $$;

-- The account (and its id) for a sign-in address that is waiting for confirmation, for the "send it again" request.
CREATE FUNCTION pending_account_by_email(p_email text) RETURNS uuid
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id FROM app_user WHERE lower(email) = lower(p_email) AND email_verify_pending $$;

-- The organization an account registered into (the one it owns), where its verification message is queued.
CREATE FUNCTION account_home_org(p_user uuid) RETURNS uuid
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT org_id FROM membership WHERE user_id = p_user AND role = 'owner' ORDER BY org_id LIMIT 1 $$;

-- A new kind of message on the queue: to the person who just registered, over email, with a link added when it is sent.
ALTER TABLE notification DROP CONSTRAINT notification_purpose_check;
ALTER TABLE notification ADD CONSTRAINT notification_purpose_check
  CHECK (purpose IN ('incident','shift_reminder','status_confirm','status_update','reliability_report','account_verify'));
ALTER TABLE notification DROP CONSTRAINT notification_purpose_shape;
ALTER TABLE notification ADD CONSTRAINT notification_purpose_shape CHECK (
  (purpose = 'incident' AND incident_id IS NOT NULL AND user_id IS NOT NULL AND contact_method_id IS NOT NULL
     AND message IS NULL AND subscriber_id IS NULL)
  OR (purpose = 'shift_reminder' AND incident_id IS NULL AND user_id IS NOT NULL AND contact_method_id IS NOT NULL
     AND message IS NOT NULL AND length(message) <= 500 AND subscriber_id IS NULL)
  OR (purpose IN ('status_confirm','status_update') AND subscriber_id IS NOT NULL AND incident_id IS NULL
     AND user_id IS NULL AND contact_method_id IS NULL
     AND message IS NOT NULL AND length(message) <= 2000 AND subject IS NOT NULL AND length(subject) <= 300)
  OR (purpose = 'reliability_report' AND incident_id IS NULL AND subscriber_id IS NULL
     AND user_id IS NOT NULL AND contact_method_id IS NOT NULL
     AND message IS NOT NULL AND length(message) <= 30000 AND subject IS NOT NULL AND length(subject) <= 300)
  OR (purpose = 'account_verify' AND kind = 'email' AND incident_id IS NULL AND subscriber_id IS NULL
     AND user_id IS NOT NULL AND contact_method_id IS NULL
     AND message IS NOT NULL AND length(message) <= 2000 AND subject IS NOT NULL AND length(subject) <= 300));

-- ---------------------------------------------------------------------------------------------------------------
-- A sign-up limit that every server process shares. The bucket is a keyed hash of the client (or address), never the
-- value itself; rows older than a day are removed as new ones arrive. Not tenant data: the app role reaches it only
-- through signup_allow.
CREATE TABLE signup_attempt (
  bucket bytea       NOT NULL,
  at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX signup_attempt_bucket_idx ON signup_attempt (bucket, at);
CREATE INDEX signup_attempt_at_idx ON signup_attempt (at);
REVOKE ALL ON signup_attempt FROM openduty_app;

-- Counts this attempt against the bucket. Returns 0 when it is allowed, or the number of seconds until the oldest
-- attempt in the window ages out when it is not (a refused attempt is not recorded, so it cannot extend the wait).
CREATE FUNCTION signup_allow(p_bucket bytea, p_limit int, p_window_seconds int) RETURNS int
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int; oldest timestamptz;
BEGIN
  PERFORM pg_advisory_xact_lock(hashtextextended(encode(p_bucket, 'hex'), 0));
  DELETE FROM signup_attempt WHERE at < now() - interval '1 day';
  SELECT count(*), min(at) INTO n, oldest FROM signup_attempt
   WHERE bucket = p_bucket AND at > now() - make_interval(secs => p_window_seconds);
  IF n >= p_limit THEN
    RETURN greatest(1, ceil(extract(epoch FROM (oldest + make_interval(secs => p_window_seconds) - now())))::int);
  END IF;
  INSERT INTO signup_attempt (bucket) VALUES (p_bucket);
  RETURN 0;
END $$;

-- ---------------------------------------------------------------------------------------------------------------
-- The people who run the installation, named explicitly. Until now that was "an owner of the organization whose slug
-- is 'default'", which breaks if that organization is renamed, deleted or never created.
ALTER TABLE app_user ADD COLUMN instance_admin boolean NOT NULL DEFAULT false;

-- Everyone who was an administrator under the old rule stays one.
UPDATE app_user SET instance_admin = true
 WHERE id IN (SELECT m.user_id FROM membership m JOIN org o ON o.id = m.org_id
               WHERE o.slug = 'default' AND m.role = 'owner');

CREATE OR REPLACE FUNCTION is_instance_admin(p_user uuid) RETURNS boolean
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT instance_admin FROM app_user WHERE id = p_user), false) $$;

CREATE FUNCTION list_instance_admins() RETURNS TABLE (user_id uuid, email text, name text)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id, email, name FROM app_user WHERE instance_admin ORDER BY email $$;

-- Makes someone an administrator, or takes it away. The last administrator cannot be removed.
CREATE FUNCTION set_instance_admin(p_user uuid, p_admin boolean) RETURNS void
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM pg_advisory_xact_lock(hashtextextended('instance_admin', 0));
  IF NOT EXISTS (SELECT 1 FROM app_user WHERE id = p_user) THEN
    RAISE EXCEPTION 'no such account' USING ERRCODE = 'OD404';
  END IF;
  IF NOT p_admin AND NOT EXISTS (SELECT 1 FROM app_user WHERE instance_admin AND id <> p_user) THEN
    RAISE EXCEPTION 'an installation needs at least one administrator' USING ERRCODE = 'OD403';
  END IF;
  UPDATE app_user SET instance_admin = p_admin WHERE id = p_user;
END $$;

CREATE FUNCTION find_account_by_email(p_email text) RETURNS uuid
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id FROM app_user WHERE lower(email) = lower(p_email) $$;

-- ---------------------------------------------------------------------------------------------------------------
-- Quotas. org_quota (0005) already says "absent means unlimited"; nothing enforced it. Now three limits are enforced
-- where the rows are written, so no way of creating them (the API, an import, a provider) can skip a limit:
--   services  the number of services
--   checks    the number of checks
--   members   the number of people in the organization
CREATE FUNCTION enforce_org_quota() RETURNS trigger
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE k text := TG_ARGV[0]; lim bigint; n bigint;
BEGIN
  SELECT limit_value INTO lim FROM org_quota WHERE org_id = NEW.org_id AND key = k;
  IF lim IS NULL THEN
    RETURN NEW;
  END IF;
  -- Two inserts at once must not both squeeze under the limit.
  PERFORM pg_advisory_xact_lock(hashtextextended(NEW.org_id::text || ':' || k, 0));
  IF k = 'services' THEN
    SELECT count(*) INTO n FROM service WHERE org_id = NEW.org_id;
  ELSIF k = 'checks' THEN
    SELECT count(*) INTO n FROM check_def WHERE org_id = NEW.org_id;
  ELSE
    SELECT count(*) INTO n FROM membership WHERE org_id = NEW.org_id;
  END IF;
  IF n >= lim THEN
    RAISE EXCEPTION 'this organization has reached its limit of % %', lim, k
      USING ERRCODE = 'OD402', HINT = k;
  END IF;
  RETURN NEW;
END $$;

CREATE TRIGGER service_quota BEFORE INSERT ON service
  FOR EACH ROW EXECUTE FUNCTION enforce_org_quota('services');
CREATE TRIGGER check_quota BEFORE INSERT ON check_def
  FOR EACH ROW EXECUTE FUNCTION enforce_org_quota('checks');
CREATE TRIGGER member_quota BEFORE INSERT ON membership
  FOR EACH ROW EXECUTE FUNCTION enforce_org_quota('members');

-- Only the operator sets a limit: no organization-level route writes this table, and the direct write grant is gone so
-- a tenant-scoped statement cannot change one by accident. The only way in is set_org_quota, which the API calls for
-- installation administrators alone.
REVOKE INSERT, UPDATE, DELETE ON org_quota FROM openduty_app;

-- Sets (or, with a null limit, removes) one organization's limit.
CREATE FUNCTION set_org_quota(p_org uuid, p_key text, p_limit bigint) RETURNS void
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF p_key NOT IN ('services','checks','members') THEN
    RAISE EXCEPTION 'unknown quota %', p_key USING ERRCODE = '22023';
  END IF;
  IF NOT EXISTS (SELECT 1 FROM org WHERE id = p_org) THEN
    RAISE EXCEPTION 'no such organization' USING ERRCODE = 'OD404';
  END IF;
  IF p_limit IS NULL THEN
    DELETE FROM org_quota WHERE org_id = p_org AND key = p_key;
  ELSE
    INSERT INTO org_quota (org_id, key, limit_value) VALUES (p_org, p_key, p_limit)
    ON CONFLICT (org_id, key) DO UPDATE SET limit_value = EXCLUDED.limit_value;
  END IF;
END $$;

-- One organization's limits, for the operator.
CREATE FUNCTION get_org_quotas(p_org uuid) RETURNS TABLE (key text, limit_value bigint)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT key, limit_value FROM org_quota WHERE org_id = p_org ORDER BY key $$;

-- ---------------------------------------------------------------------------------------------------------------
-- Registration itself. The new version also records whether the address still has to be confirmed, and gives the new
-- organization the operator's default limits (the instance_setting rows default_quota_services, _checks and _members;
-- absent or not a number means unlimited), all in the same transaction as the account.
DROP FUNCTION register_account(text, text, text, text, text);
CREATE FUNCTION register_account(p_email text, p_name text, p_hash text, p_org_name text, p_slug text, p_pending boolean)
  RETURNS TABLE (user_id uuid, org_id uuid)
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE u uuid; o uuid; k text; v text;
BEGIN
  IF EXISTS (SELECT 1 FROM app_user WHERE lower(email) = lower(p_email)) THEN
    RAISE EXCEPTION 'email already registered' USING ERRCODE = '23505';
  END IF;
  INSERT INTO app_user (email, name, email_verify_pending) VALUES (p_email, p_name, p_pending) RETURNING id INTO u;
  INSERT INTO app_user_credential (user_id, password_hash) VALUES (u, p_hash);
  INSERT INTO org (name, slug) VALUES (p_org_name, p_slug) RETURNING id INTO o;
  INSERT INTO membership (user_id, org_id, role) VALUES (u, o, 'owner');
  -- After the owner is in, so a default of one member still lets the organization exist.
  FOREACH k IN ARRAY ARRAY['services','checks','members'] LOOP
    SELECT value INTO v FROM instance_setting WHERE key = 'default_quota_' || k;
    IF v IS NOT NULL AND v ~ '^[0-9]{1,9}$' THEN
      INSERT INTO org_quota (org_id, key, limit_value) VALUES (o, k, v::bigint);
    END IF;
  END LOOP;
  RETURN QUERY SELECT u, o;
END $$;

REVOKE ALL ON FUNCTION account_pending_verify(uuid), verify_email(uuid), account_verify_address(uuid),
  pending_account_by_email(text), account_home_org(uuid), signup_allow(bytea,int,int), list_instance_admins(),
  set_instance_admin(uuid,boolean), find_account_by_email(text), set_org_quota(uuid,text,bigint),
  get_org_quotas(uuid), register_account(text,text,text,text,text,boolean), enforce_org_quota() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION account_pending_verify(uuid), verify_email(uuid), account_verify_address(uuid),
  pending_account_by_email(text), account_home_org(uuid), signup_allow(bytea,int,int), list_instance_admins(),
  set_instance_admin(uuid,boolean), find_account_by_email(text), set_org_quota(uuid,text,bigint),
  get_org_quotas(uuid), register_account(text,text,text,text,text,boolean) TO openduty_app;
