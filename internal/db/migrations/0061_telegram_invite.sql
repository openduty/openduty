-- Linking Telegram from OpenDuty's side: a signed-in person asks for a one-time link (t.me/<bot>?start=<token>),
-- opens it in a private chat with the bot and presses Start. The bot redeems the token, which links that Telegram
-- person to the account that asked. Controlling both ends is still the proof: the token is a secret only the
-- signed-in person was shown, and redeeming it happens in the person's own private chat.

CREATE TABLE telegram_link_invite (
  code_hash  bytea PRIMARY KEY,
  user_id    uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  expires_at timestamptz NOT NULL
);
CREATE INDEX telegram_link_invite_user_idx ON telegram_link_invite (user_id);
ALTER TABLE telegram_link_invite ENABLE ROW LEVEL SECURITY;
CREATE POLICY deny_all ON telegram_link_invite USING (false) WITH CHECK (false);

-- One open invite per account: asking again replaces the earlier one.
CREATE FUNCTION telegram_invite_begin(p_user uuid, p_hash bytea, p_ttl int) RETURNS void
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM telegram_link_invite WHERE expires_at < now() OR user_id = p_user;
  INSERT INTO telegram_link_invite (code_hash, user_id, expires_at) VALUES (p_hash, p_user, now() + make_interval(secs => p_ttl));
END $$;

-- Redeems an invite for the Telegram person p_tg_user. Returns the account it linked, or NULL when the token is
-- unknown, expired or already used. A Telegram person is linked to one account at a time: the newest wins.
CREATE FUNCTION telegram_invite_redeem(p_tg_user bigint, p_name text, p_hash bytea) RETURNS uuid
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE u uuid;
BEGIN
  DELETE FROM telegram_link_invite WHERE code_hash = p_hash AND expires_at > now() RETURNING user_id INTO u;
  IF NOT FOUND THEN RETURN NULL; END IF;
  INSERT INTO telegram_link (tg_user, tg_name, user_id) VALUES (p_tg_user, p_name, u)
    ON CONFLICT (tg_user) DO UPDATE SET user_id = EXCLUDED.user_id, tg_name = EXCLUDED.tg_name, created_at = now();
  RETURN u;
END $$;

REVOKE ALL ON FUNCTION telegram_invite_begin(uuid,bytea,int), telegram_invite_redeem(bigint,text,bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION telegram_invite_begin(uuid,bytea,int), telegram_invite_redeem(bigint,text,bytea) TO openduty_app;
