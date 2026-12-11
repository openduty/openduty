-- Slack chat-ops: who a Slack person is, so a button press or a slash command acts as an OpenDuty
-- account and never as whatever the request claims. Like credentials, these tables are deny-all for the
-- runtime role and are reached only through narrow SECURITY DEFINER functions.

-- A Slack person (workspace + member id) linked to an account. The workspace is part of the key because
-- member ids are only unique within one.
CREATE TABLE slack_link (
  team_id    text NOT NULL,
  slack_user text NOT NULL,
  slack_name text NOT NULL DEFAULT '',
  user_id    uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (team_id, slack_user)
);
CREATE INDEX slack_link_user_idx ON slack_link (user_id);

-- Linking: typing "/openduty link" in Slack mints a short code (stored only as a hash) that the person
-- then enters while signed in to OpenDuty. Controlling both ends is the proof.
CREATE TABLE slack_link_code (
  code_hash  bytea PRIMARY KEY,
  team_id    text NOT NULL,
  slack_user text NOT NULL,
  slack_name text NOT NULL DEFAULT '',
  expires_at timestamptz NOT NULL
);

-- Signatures of requests already accepted, so a captured request cannot be sent again inside the five
-- minutes in which its timestamp is still fresh.
CREATE TABLE slack_request (
  sig_hash bytea PRIMARY KEY,
  seen_at  timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE slack_link      ENABLE ROW LEVEL SECURITY;
ALTER TABLE slack_link_code ENABLE ROW LEVEL SECURITY;
ALTER TABLE slack_request   ENABLE ROW LEVEL SECURITY;
CREATE POLICY deny_all ON slack_link      USING (false) WITH CHECK (false);
CREATE POLICY deny_all ON slack_link_code USING (false) WITH CHECK (false);
CREATE POLICY deny_all ON slack_request   USING (false) WITH CHECK (false);

-- True the first time a signature is seen. Called only after the signature has been verified, so
-- strangers cannot fill the table.
CREATE FUNCTION slack_first_seen(p_sig bytea) RETURNS boolean
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  DELETE FROM slack_request WHERE seen_at < now() - interval '15 minutes';
  INSERT INTO slack_request (sig_hash) VALUES (p_sig) ON CONFLICT DO NOTHING;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n = 1;
END $$;

CREATE FUNCTION slack_link_begin(p_team text, p_slack_user text, p_name text, p_hash bytea, p_ttl int) RETURNS void
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM slack_link_code WHERE expires_at < now() OR (team_id = p_team AND slack_user = p_slack_user);
  INSERT INTO slack_link_code (code_hash, team_id, slack_user, slack_name, expires_at)
    VALUES (p_hash, p_team, p_slack_user, p_name, now() + make_interval(secs => p_ttl));
END $$;

-- Redeems a code for p_user. Returns the Slack name it linked, or NULL when the code is unknown,
-- expired or already used. A Slack person is linked to one account at a time: the newest wins.
CREATE FUNCTION slack_link_complete(p_user uuid, p_hash bytea) RETURNS text
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c slack_link_code%ROWTYPE;
BEGIN
  DELETE FROM slack_link_code WHERE code_hash = p_hash AND expires_at > now() RETURNING * INTO c;
  IF NOT FOUND THEN RETURN NULL; END IF;
  INSERT INTO slack_link (team_id, slack_user, slack_name, user_id) VALUES (c.team_id, c.slack_user, c.slack_name, p_user)
    ON CONFLICT (team_id, slack_user) DO UPDATE SET user_id = EXCLUDED.user_id, slack_name = EXCLUDED.slack_name, created_at = now();
  RETURN coalesce(nullif(c.slack_name, ''), c.slack_user);
END $$;

CREATE FUNCTION slack_link_user(p_team text, p_slack_user text) RETURNS uuid
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS
  $$ SELECT user_id FROM slack_link WHERE team_id = p_team AND slack_user = p_slack_user $$;

CREATE FUNCTION slack_links_of(p_user uuid) RETURNS TABLE (team_id text, slack_user text, slack_name text, created_at timestamptz)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS
  $$ SELECT l.team_id, l.slack_user, l.slack_name, l.created_at FROM slack_link l WHERE l.user_id = p_user ORDER BY l.created_at $$;

CREATE FUNCTION slack_unlink(p_user uuid, p_team text, p_slack_user text) RETURNS boolean
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  DELETE FROM slack_link WHERE user_id = p_user AND team_id = p_team AND slack_user = p_slack_user;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n > 0;
END $$;

-- Slack's own "unlink" from inside Slack: by the Slack person, whichever account they were linked to.
CREATE FUNCTION slack_unlink_from_slack(p_team text, p_slack_user text) RETURNS boolean
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  DELETE FROM slack_link WHERE team_id = p_team AND slack_user = p_slack_user;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n > 0;
END $$;

REVOKE ALL ON FUNCTION slack_first_seen(bytea), slack_link_begin(text,text,text,bytea,int), slack_link_complete(uuid,bytea),
  slack_link_user(text,text), slack_links_of(uuid), slack_unlink(uuid,text,text), slack_unlink_from_slack(text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION slack_first_seen(bytea), slack_link_begin(text,text,text,bytea,int), slack_link_complete(uuid,bytea),
  slack_link_user(text,text), slack_links_of(uuid), slack_unlink(uuid,text,text), slack_unlink_from_slack(text,text) TO openduty_app;
