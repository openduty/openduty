-- Telegram chat-ops: who a Telegram person is, so a button press acts as an OpenDuty account (with its role) and
-- never as "whoever is in the chat". Same design as Slack: deny-all tables reached only through narrow SECURITY
-- DEFINER functions, and a one-time code that the person gets from the bot in a private chat and enters while
-- signed in to OpenDuty. Controlling both ends is the proof.

-- Telegram user ids are global (not per workspace), so the id alone is the key.
CREATE TABLE telegram_link (
  tg_user    bigint PRIMARY KEY,
  tg_name    text NOT NULL DEFAULT '',
  user_id    uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX telegram_link_user_idx ON telegram_link (user_id);

CREATE TABLE telegram_link_code (
  code_hash  bytea PRIMARY KEY,
  tg_user    bigint NOT NULL,
  tg_name    text NOT NULL DEFAULT '',
  expires_at timestamptz NOT NULL
);

ALTER TABLE telegram_link      ENABLE ROW LEVEL SECURITY;
ALTER TABLE telegram_link_code ENABLE ROW LEVEL SECURITY;
CREATE POLICY deny_all ON telegram_link      USING (false) WITH CHECK (false);
CREATE POLICY deny_all ON telegram_link_code USING (false) WITH CHECK (false);

CREATE FUNCTION telegram_link_begin(p_tg_user bigint, p_name text, p_hash bytea, p_ttl int) RETURNS void
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM telegram_link_code WHERE expires_at < now() OR tg_user = p_tg_user;
  INSERT INTO telegram_link_code (code_hash, tg_user, tg_name, expires_at)
    VALUES (p_hash, p_tg_user, p_name, now() + make_interval(secs => p_ttl));
END $$;

-- Redeems a code for p_user. Returns the Telegram name it linked, or NULL when the code is unknown, expired or
-- already used. A Telegram person is linked to one account at a time: the newest wins.
CREATE FUNCTION telegram_link_complete(p_user uuid, p_hash bytea) RETURNS text
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c telegram_link_code%ROWTYPE;
BEGIN
  DELETE FROM telegram_link_code WHERE code_hash = p_hash AND expires_at > now() RETURNING * INTO c;
  IF NOT FOUND THEN RETURN NULL; END IF;
  INSERT INTO telegram_link (tg_user, tg_name, user_id) VALUES (c.tg_user, c.tg_name, p_user)
    ON CONFLICT (tg_user) DO UPDATE SET user_id = EXCLUDED.user_id, tg_name = EXCLUDED.tg_name, created_at = now();
  RETURN coalesce(nullif(c.tg_name, ''), c.tg_user::text);
END $$;

CREATE FUNCTION telegram_link_user(p_tg_user bigint) RETURNS uuid
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS
  $$ SELECT user_id FROM telegram_link WHERE tg_user = p_tg_user $$;

CREATE FUNCTION telegram_links_of(p_user uuid) RETURNS TABLE (tg_user bigint, tg_name text, created_at timestamptz)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS
  $$ SELECT l.tg_user, l.tg_name, l.created_at FROM telegram_link l WHERE l.user_id = p_user ORDER BY l.created_at $$;

CREATE FUNCTION telegram_unlink(p_user uuid, p_tg_user bigint) RETURNS boolean
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  DELETE FROM telegram_link WHERE user_id = p_user AND tg_user = p_tg_user;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n > 0;
END $$;

-- "/unlink" sent to the bot: by the Telegram person, whichever account they were linked to.
CREATE FUNCTION telegram_unlink_from_telegram(p_tg_user bigint) RETURNS boolean
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  DELETE FROM telegram_link WHERE tg_user = p_tg_user;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n > 0;
END $$;

REVOKE ALL ON FUNCTION telegram_link_begin(bigint,text,bytea,int), telegram_link_complete(uuid,bytea), telegram_link_user(bigint),
  telegram_links_of(uuid), telegram_unlink(uuid,bigint), telegram_unlink_from_telegram(bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION telegram_link_begin(bigint,text,bytea,int), telegram_link_complete(uuid,bytea), telegram_link_user(bigint),
  telegram_links_of(uuid), telegram_unlink(uuid,bigint), telegram_unlink_from_telegram(bigint) TO openduty_app;
