ALTER TABLE schedule_layer ADD COLUMN windows jsonb NOT NULL DEFAULT '[]';
ALTER TABLE notification DROP CONSTRAINT notification_purpose_check;
ALTER TABLE notification ADD CONSTRAINT notification_purpose_check
  CHECK (purpose IN ('incident','shift_reminder','status_confirm','status_update','reliability_report','account_verify','password_reset','contact_test'));
ALTER TABLE notification DROP CONSTRAINT notification_purpose_shape;
ALTER TABLE notification ADD CONSTRAINT notification_purpose_shape CHECK (
  (purpose = 'incident' AND incident_id IS NOT NULL AND user_id IS NOT NULL AND contact_method_id IS NOT NULL
     AND message IS NULL AND subscriber_id IS NULL)
  OR (purpose IN ('shift_reminder','contact_test') AND incident_id IS NULL AND user_id IS NOT NULL AND contact_method_id IS NOT NULL
     AND message IS NOT NULL AND length(message) <= 500 AND subscriber_id IS NULL)
  OR (purpose IN ('status_confirm','status_update') AND subscriber_id IS NOT NULL AND incident_id IS NULL
     AND user_id IS NULL AND contact_method_id IS NULL
     AND message IS NOT NULL AND length(message) <= 2000 AND subject IS NOT NULL AND length(subject) <= 300)
  OR (purpose = 'reliability_report' AND incident_id IS NULL AND subscriber_id IS NULL
     AND user_id IS NOT NULL AND contact_method_id IS NOT NULL
     AND message IS NOT NULL AND length(message) <= 30000 AND subject IS NOT NULL AND length(subject) <= 300)
  OR (purpose IN ('account_verify','password_reset') AND kind = 'email' AND incident_id IS NULL AND subscriber_id IS NULL
     AND user_id IS NOT NULL AND contact_method_id IS NULL
     AND message IS NOT NULL AND length(message) <= 2000 AND subject IS NOT NULL AND length(subject) <= 300));


CREATE TABLE member_invite (
  token_hash bytea PRIMARY KEY,
  org_id uuid NOT NULL REFERENCES org ON DELETE CASCADE,
  issuer uuid NOT NULL REFERENCES app_user ON DELETE CASCADE,
  email text NOT NULL,
  role text NOT NULL CHECK (role IN ('admin','responder','viewer')),
  expires_at timestamptz NOT NULL DEFAULT now() + interval '48 hours',
  UNIQUE (org_id,email)
);
ALTER TABLE member_invite ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON member_invite USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- New accounts can only be created at the invited address. Existing accounts
-- must authenticate separately, including their usual second factor.
CREATE FUNCTION accept_invite(p_digest bytea, p_uid uuid, p_name text, p_hash text) RETURNS uuid
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i member_invite; u uuid;
BEGIN
  SELECT * INTO i FROM member_invite WHERE token_hash=p_digest AND expires_at>now() FOR UPDATE;
  IF NOT FOUND OR NOT EXISTS (SELECT 1 FROM membership WHERE org_id=i.org_id AND user_id=i.issuer AND role IN ('admin','owner')) THEN
    RETURN NULL;
  END IF;
  SELECT id INTO u FROM app_user WHERE lower(email)=i.email;
  IF u IS NULL AND p_uid IS NULL AND p_hash IS NOT NULL THEN
    INSERT INTO app_user(email,name) VALUES(i.email,p_name) RETURNING id INTO u;
    PERFORM set_password(u,p_hash);
  ELSIF u IS NULL OR u IS DISTINCT FROM p_uid THEN
    RETURN NULL;
  END IF;
  INSERT INTO membership(org_id,user_id,role) VALUES(i.org_id,u,i.role) ON CONFLICT DO NOTHING;
  DELETE FROM member_invite WHERE token_hash=p_digest;
  RETURN i.org_id;
END $$;

ALTER TABLE app_user_credential ADD COLUMN reset_digest bytea, ADD COLUMN reset_until timestamptz;
CREATE UNIQUE INDEX reset_digest_idx ON app_user_credential(reset_digest) WHERE reset_digest IS NOT NULL;

CREATE FUNCTION reset_recipient(p_email text) RETURNS TABLE(uid uuid,oid uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT u.id,m.org_id FROM app_user u JOIN app_user_credential c ON c.user_id=u.id
    JOIN membership m ON m.user_id=u.id WHERE lower(u.email)=p_email AND NOT u.email_verify_pending
    ORDER BY m.org_id LIMIT 1
$$;

-- Mint the secret at delivery time. An old queued request must never
-- resurrect access after a password change.
CREATE FUNCTION issue_reset(p_notification uuid,p_digest bytea) RETURNS text
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE addr text;
BEGIN
  UPDATE app_user_credential c SET reset_digest=p_digest, reset_until=now()+interval '30 minutes'
    FROM notification n, app_user u
    WHERE n.id=p_notification AND n.org_id=app_org_id() AND n.user_id=c.user_id AND u.id=c.user_id
      AND n.purpose='password_reset' AND n.state='pending' AND NOT u.email_verify_pending
      AND n.created_at>=c.updated_at AND n.created_at>now()-interval '30 minutes'
    RETURNING u.email INTO addr;
  RETURN addr;
END $$;

CREATE FUNCTION password_for_change(p_uid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT password_hash FROM app_user_credential WHERE user_id=p_uid
$$;

CREATE FUNCTION replace_password(p_uid uuid,p_old text,p_digest bytea,p_new text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE u uuid;
BEGIN
  UPDATE app_user_credential SET password_hash=p_new,updated_at=clock_timestamp(),reset_digest=NULL,reset_until=NULL
    WHERE (user_id=p_uid AND password_hash=p_old) OR (reset_digest=p_digest AND reset_until>now())
    RETURNING user_id INTO u;
  IF NOT FOUND THEN RETURN false; END IF;
  DELETE FROM login_challenge WHERE user_id=u;
  UPDATE session SET revoked_at=now() WHERE user_id=u AND revoked_at IS NULL;
  RETURN true;
END $$;

REVOKE ALL ON FUNCTION accept_invite(bytea,uuid,text,text), reset_recipient(text), issue_reset(uuid,bytea),
  password_for_change(uuid), replace_password(uuid,text,bytea,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION accept_invite(bytea,uuid,text,text), reset_recipient(text), issue_reset(uuid,bytea),
  password_for_change(uuid), replace_password(uuid,text,bytea,text) TO openduty_app;
