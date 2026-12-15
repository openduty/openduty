CREATE OR REPLACE FUNCTION accept_invite(p_digest bytea, p_uid uuid, p_name text, p_hash text) RETURNS uuid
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
  INSERT INTO audit_log(org_id,actor,action,subject,detail_json)
    VALUES(i.org_id,'user:'||u,'member_invite.accept',i.id::text,
      jsonb_build_object('issuer',i.issuer,'invited_role',i.role,'joined',FOUND));
  DELETE FROM member_invite WHERE token_hash=p_digest;
  RETURN i.org_id;
END $$;
