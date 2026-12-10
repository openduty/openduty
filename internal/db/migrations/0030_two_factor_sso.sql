-- Two-factor login (TOTP with recovery codes) and OIDC single sign-on.
-- Like credentials and sessions, these tables are deny-all for the runtime role;
-- everything goes through narrow SECURITY DEFINER functions.

-- One authenticator per user. secret_enc is sealed by the application, so a copy
-- of the database alone does not reveal the seeds. confirmed_at is NULL while a
-- user is still enrolling, and an unconfirmed row never gates a login.
CREATE TABLE user_totp (
  user_id      uuid PRIMARY KEY REFERENCES app_user(id) ON DELETE CASCADE,
  secret_enc   bytea NOT NULL,
  confirmed_at timestamptz,
  last_step    bigint NOT NULL DEFAULT 0,       -- newest accepted time step: a code is single use
  failures     int NOT NULL DEFAULT 0,
  locked_until timestamptz,
  created_at   timestamptz NOT NULL DEFAULT now()
);

-- Only hashes of recovery codes are stored. Each works once.
CREATE TABLE recovery_code (
  user_id   uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  code_hash bytea NOT NULL,
  used_at   timestamptz,
  PRIMARY KEY (user_id, code_hash)
);

-- Between a correct password and the second factor. Single use, short lived, and
-- it allows only a few guesses before the password has to be entered again.
CREATE TABLE login_challenge (
  token_hash bytea PRIMARY KEY,
  user_id    uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  expires_at timestamptz NOT NULL,
  attempts   int NOT NULL DEFAULT 0
);

-- A person at an identity provider. Matching by (issuer, subject) rather than by
-- email means a changed or recycled address cannot take over an account later.
CREATE TABLE oidc_identity (
  issuer        text NOT NULL,
  subject       text NOT NULL,
  user_id       uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  created_at    timestamptz NOT NULL DEFAULT now(),
  last_login_at timestamptz,
  PRIMARY KEY (issuer, subject)
);
CREATE INDEX oidc_identity_user_idx ON oidc_identity (user_id);

-- Hands a finished single sign-on to the browser without putting the session
-- token in a URL: the callback redirects with this one-time code, the page swaps
-- it for a session.
CREATE TABLE sso_ticket (
  token_hash bytea PRIMARY KEY,
  user_id    uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  expires_at timestamptz NOT NULL
);

ALTER TABLE user_totp       ENABLE ROW LEVEL SECURITY;
ALTER TABLE recovery_code   ENABLE ROW LEVEL SECURITY;
ALTER TABLE login_challenge ENABLE ROW LEVEL SECURITY;
ALTER TABLE oidc_identity   ENABLE ROW LEVEL SECURITY;
ALTER TABLE sso_ticket      ENABLE ROW LEVEL SECURITY;
CREATE POLICY deny_all ON user_totp       USING (false) WITH CHECK (false);
CREATE POLICY deny_all ON recovery_code   USING (false) WITH CHECK (false);
CREATE POLICY deny_all ON login_challenge USING (false) WITH CHECK (false);
CREATE POLICY deny_all ON oidc_identity   USING (false) WITH CHECK (false);
CREATE POLICY deny_all ON sso_ticket      USING (false) WITH CHECK (false);

-- ---- two-factor ----

CREATE FUNCTION tf_status(p_user uuid)
  RETURNS TABLE (enabled boolean, pending boolean, recovery_left int)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((SELECT t.confirmed_at IS NOT NULL FROM user_totp t WHERE t.user_id = p_user), false),
         coalesce((SELECT t.confirmed_at IS NULL FROM user_totp t WHERE t.user_id = p_user), false),
         (SELECT count(*)::int FROM recovery_code r WHERE r.user_id = p_user AND r.used_at IS NULL) $$;

-- Starts (or restarts) enrolment. Refuses when two-factor is already on, so a
-- stolen session cannot swap the authenticator out from under its owner.
CREATE FUNCTION tf_begin(p_user uuid, p_secret bytea) RETURNS boolean
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM user_totp WHERE user_id = p_user AND confirmed_at IS NOT NULL) THEN
    RETURN false;
  END IF;
  INSERT INTO user_totp (user_id, secret_enc) VALUES (p_user, p_secret)
  ON CONFLICT (user_id) DO UPDATE SET secret_enc = EXCLUDED.secret_enc, last_step = 0, failures = 0, locked_until = NULL, created_at = now();
  RETURN true;
END $$;

CREATE FUNCTION tf_get(p_user uuid)
  RETURNS TABLE (secret_enc bytea, confirmed boolean, last_step bigint, locked boolean, locked_until timestamptz)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT t.secret_enc, t.confirmed_at IS NOT NULL, t.last_step, coalesce(t.locked_until > now(), false), t.locked_until
    FROM user_totp t WHERE t.user_id = p_user $$;

-- Finishes enrolment: the first valid code turns it on and issues the recovery codes.
CREATE FUNCTION tf_confirm(p_user uuid, p_step bigint, p_hashes bytea[]) RETURNS boolean
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE user_totp SET confirmed_at = now(), last_step = p_step, failures = 0, locked_until = NULL
   WHERE user_id = p_user AND confirmed_at IS NULL;
  IF NOT FOUND THEN RETURN false; END IF;
  DELETE FROM recovery_code WHERE user_id = p_user;
  INSERT INTO recovery_code (user_id, code_hash) SELECT p_user, h FROM unnest(p_hashes) h;
  RETURN true;
END $$;

-- Accepts a time step once. False when that step (or a later one) was already used.
CREATE FUNCTION tf_accept(p_user uuid, p_step bigint) RETURNS boolean
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE user_totp SET last_step = p_step, failures = 0, locked_until = NULL
   WHERE user_id = p_user AND confirmed_at IS NOT NULL AND last_step < p_step;
  RETURN FOUND;
END $$;

-- Uses a recovery code once.
CREATE FUNCTION tf_use_recovery(p_user uuid, p_hash bytea) RETURNS boolean
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE recovery_code SET used_at = now() WHERE user_id = p_user AND code_hash = p_hash AND used_at IS NULL;
  IF NOT FOUND THEN RETURN false; END IF;
  UPDATE user_totp SET failures = 0, locked_until = NULL WHERE user_id = p_user;
  RETURN true;
END $$;

-- Counts a wrong code. Five in a row lock second-factor attempts for fifteen
-- minutes, which keeps a six-digit code from being guessed. True when this
-- failure is the one that locked.
CREATE FUNCTION tf_fail(p_user uuid) RETURNS boolean
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE f int;
BEGIN
  UPDATE user_totp SET failures = failures + 1 WHERE user_id = p_user AND confirmed_at IS NOT NULL RETURNING failures INTO f;
  IF f IS NULL THEN RETURN false; END IF;
  IF f >= 5 THEN
    UPDATE user_totp SET failures = 0, locked_until = now() + interval '15 minutes' WHERE user_id = p_user;
    RETURN true;
  END IF;
  RETURN false;
END $$;

CREATE FUNCTION tf_replace_recovery(p_user uuid, p_hashes bytea[]) RETURNS void
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM recovery_code WHERE user_id = p_user;
  INSERT INTO recovery_code (user_id, code_hash) SELECT p_user, h FROM unnest(p_hashes) h;
END $$;

CREATE FUNCTION tf_disable(p_user uuid) RETURNS boolean
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE had boolean;
BEGIN
  DELETE FROM recovery_code WHERE user_id = p_user;
  DELETE FROM user_totp WHERE user_id = p_user;
  had := FOUND;
  RETURN had;
END $$;

-- ---- login challenge ----

CREATE FUNCTION challenge_create(p_user uuid, p_hash bytea, p_ttl_seconds int) RETURNS void
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM login_challenge WHERE expires_at < now();
  INSERT INTO login_challenge (token_hash, user_id, expires_at) VALUES (p_hash, p_user, now() + make_interval(secs => p_ttl_seconds));
END $$;

-- Spends one of the challenge's five attempts. Returns nothing when the
-- challenge is unknown, expired, or out of attempts.
CREATE FUNCTION challenge_attempt(p_hash bytea) RETURNS uuid
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE login_challenge SET attempts = attempts + 1
   WHERE token_hash = p_hash AND expires_at > now() AND attempts < 5
   RETURNING user_id $$;

CREATE FUNCTION challenge_done(p_hash bytea) RETURNS void
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  DELETE FROM login_challenge WHERE token_hash = p_hash $$;

-- ---- single sign-on ----

-- Finds who an identity-provider login is. A known (issuer, subject) wins. Failing
-- that, a verified email that matches an existing user links to them once, and the
-- link is by subject from then on. NULL when nobody matches.
CREATE FUNCTION sso_resolve(p_issuer text, p_subject text, p_email text, p_verified boolean) RETURNS uuid
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE uid uuid;
BEGIN
  SELECT user_id INTO uid FROM oidc_identity WHERE issuer = p_issuer AND subject = p_subject;
  IF uid IS NOT NULL THEN
    UPDATE oidc_identity SET last_login_at = now() WHERE issuer = p_issuer AND subject = p_subject;
    RETURN uid;
  END IF;
  IF NOT p_verified OR p_email = '' THEN RETURN NULL; END IF;
  SELECT id INTO uid FROM app_user WHERE lower(email) = lower(p_email);
  IF uid IS NULL THEN RETURN NULL; END IF;
  INSERT INTO oidc_identity (issuer, subject, user_id, last_login_at) VALUES (p_issuer, p_subject, uid, now())
  ON CONFLICT DO NOTHING;
  RETURN uid;
END $$;

-- First sign-in of someone new, when the operator allows accounts to be created.
-- Joins one organization with the given role. Refuses the owner role and an
-- address that already belongs to a user.
CREATE FUNCTION sso_create_user(p_issuer text, p_subject text, p_email text, p_name text, p_org uuid, p_role text) RETURNS uuid
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE uid uuid;
BEGIN
  IF p_role NOT IN ('admin','responder','viewer') THEN
    RAISE EXCEPTION 'role not allowed for created accounts' USING ERRCODE = '42501';
  END IF;
  INSERT INTO app_user (email, name) VALUES (lower(p_email), p_name) RETURNING id INTO uid;
  INSERT INTO oidc_identity (issuer, subject, user_id, last_login_at) VALUES (p_issuer, p_subject, uid, now());
  INSERT INTO membership (user_id, org_id, role) VALUES (uid, p_org, p_role);
  RETURN uid;
END $$;

CREATE FUNCTION sso_ticket_create(p_user uuid, p_hash bytea, p_ttl_seconds int) RETURNS void
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM sso_ticket WHERE expires_at < now();
  INSERT INTO sso_ticket (token_hash, user_id, expires_at) VALUES (p_hash, p_user, now() + make_interval(secs => p_ttl_seconds));
END $$;

CREATE FUNCTION sso_ticket_redeem(p_hash bytea) RETURNS uuid
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  DELETE FROM sso_ticket WHERE token_hash = p_hash AND expires_at > now() RETURNING user_id $$;

-- Which of these users have two-factor on; for the team list an administrator sees.
CREATE FUNCTION tf_enabled_among(p_users uuid[]) RETURNS SETOF uuid
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT user_id FROM user_totp WHERE user_id = ANY(p_users) AND confirmed_at IS NOT NULL $$;

-- Break-glass for an operator: switch two-factor off for the account with this email.
CREATE FUNCTION tf_disable_by_email(p_email text) RETURNS boolean
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT tf_disable(id) FROM app_user WHERE lower(email) = lower(p_email) $$;

REVOKE ALL ON FUNCTION tf_status(uuid), tf_begin(uuid,bytea), tf_get(uuid), tf_confirm(uuid,bigint,bytea[]), tf_accept(uuid,bigint),
  tf_use_recovery(uuid,bytea), tf_fail(uuid), tf_replace_recovery(uuid,bytea[]), tf_disable(uuid),
  challenge_create(uuid,bytea,int), challenge_attempt(bytea), challenge_done(bytea),
  sso_resolve(text,text,text,boolean), sso_create_user(text,text,text,text,uuid,text),
  sso_ticket_create(uuid,bytea,int), sso_ticket_redeem(bytea), tf_disable_by_email(text), tf_enabled_among(uuid[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION tf_status(uuid), tf_begin(uuid,bytea), tf_get(uuid), tf_confirm(uuid,bigint,bytea[]), tf_accept(uuid,bigint),
  tf_use_recovery(uuid,bytea), tf_fail(uuid), tf_replace_recovery(uuid,bytea[]), tf_disable(uuid),
  challenge_create(uuid,bytea,int), challenge_attempt(bytea), challenge_done(bytea),
  sso_resolve(text,text,text,boolean), sso_create_user(text,text,text,text,uuid,text),
  sso_ticket_create(uuid,bytea,int), sso_ticket_redeem(bytea), tf_disable_by_email(text), tf_enabled_among(uuid[]) TO openduty_app;
