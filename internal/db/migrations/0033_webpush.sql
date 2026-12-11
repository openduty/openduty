-- Web Push: a browser subscription is a contact method of kind 'webpush'. Its address is the
-- subscription as JSON (endpoint, keys, a label), which is longer than any other address.
ALTER TABLE contact_method DROP CONSTRAINT contact_method_kind_check;
ALTER TABLE contact_method ADD CONSTRAINT contact_method_kind_check CHECK (kind IN
  ('push','sms','voice','email','telegram','slack_dm','pushover','ntfy','webhook',
   'discord','teams','gchat','matrix','webpush'));

-- A push service says a subscription is gone (404/410) when the browser unsubscribed or it expired.
-- The sender runs in an organization's context and cannot touch another person's contact methods, so
-- it removes a dead subscription through this function. It deletes one web push contact method, only
-- if that contact method is in the person's plan for the current organization (the same test that
-- lets the sender read its address), and the rules that used it go with it.
CREATE FUNCTION drop_gone_contact(p_org uuid, p_user uuid, p_contact_method uuid) RETURNS boolean
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  IF p_org IS DISTINCT FROM app_org_id() THEN
    RAISE EXCEPTION 'org does not match current tenant context' USING ERRCODE = '42501';
  END IF;
  DELETE FROM contact_method c
   WHERE c.id = p_contact_method AND c.user_id = p_user AND c.kind = 'webpush'
     AND p_contact_method IN (SELECT e.contact_method_id FROM effective_notification_plan(p_org, p_user) e);
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n > 0;
END $$;
REVOKE ALL ON FUNCTION drop_gone_contact(uuid, uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION drop_gone_contact(uuid, uuid, uuid) TO openduty_app;
