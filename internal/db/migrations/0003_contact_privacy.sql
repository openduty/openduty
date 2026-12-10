-- Contact methods and notification rules follow the human, not the org, so a
-- user in several orgs must not leak phone numbers or other orgs' routing.
-- Org members never read these tables directly: they only see a per-org
-- projection (effective_notification_plan) that omits addresses, and the raw
-- address is dereferenced at delivery time via resolve_contact_address.

CREATE TABLE contact_method (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id     uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  kind        text NOT NULL CHECK (kind IN
                ('push','sms','voice','email','telegram','slack_dm','pushover','ntfy')),
  address     text NOT NULL,
  verified_at timestamptz,
  UNIQUE (user_id, id)
);

CREATE TABLE notification_rule (
  id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id           uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  org_id            uuid REFERENCES org(id) ON DELETE CASCADE, -- NULL = user default
  delay_seconds     int  NOT NULL CHECK (delay_seconds >= 0),
  contact_method_id uuid NOT NULL,
  urgency           text NOT NULL DEFAULT 'high' CHECK (urgency IN ('high','low')),
  -- a rule can only point at one of the same user's own contact methods
  FOREIGN KEY (user_id, contact_method_id) REFERENCES contact_method (user_id, id) ON DELETE CASCADE
);
CREATE INDEX notification_rule_user_org_idx ON notification_rule (user_id, org_id);

-- Membership test usable before/outside an org context (RLS on membership is
-- strict, so policies cannot query it directly from user context).
CREATE FUNCTION user_in_org(p_user uuid, p_org uuid) RETURNS boolean
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS
  $$ SELECT EXISTS (SELECT 1 FROM membership WHERE user_id = p_user AND org_id = p_org) $$;
REVOKE ALL ON FUNCTION user_in_org(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION user_in_org(uuid, uuid) TO openduty_app;

ALTER TABLE contact_method    ENABLE ROW LEVEL SECURITY;
ALTER TABLE notification_rule ENABLE ROW LEVEL SECURITY;

-- Self only. With no user context set these match nothing, so tenant-context
-- code gets zero rows from direct reads.
CREATE POLICY self_only ON contact_method
  USING (user_id = app_user_id_or_null()) WITH CHECK (user_id = app_user_id_or_null());

CREATE POLICY self_only ON notification_rule
  USING (user_id = app_user_id_or_null())
  WITH CHECK (user_id = app_user_id_or_null()
              AND (org_id IS NULL OR user_in_org(user_id, org_id)));

-- Per-org projection. If the user has any rules overriding for this org, those
-- replace the defaults entirely; otherwise the defaults apply. Returns no
-- address, and only for the current tenant context.
CREATE FUNCTION effective_notification_plan(p_org uuid, p_user uuid)
  RETURNS TABLE (contact_method_id uuid, kind text, delay_seconds int, urgency text)
  LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF p_org IS DISTINCT FROM app_org_id() THEN
    RAISE EXCEPTION 'org does not match current tenant context' USING ERRCODE = '42501';
  END IF;
  IF NOT user_in_org(p_user, p_org) THEN
    RETURN; -- not a member: no plan, nothing disclosed
  END IF;
  RETURN QUERY
    SELECT r.contact_method_id, c.kind, r.delay_seconds, r.urgency
      FROM notification_rule r
      JOIN contact_method c ON c.id = r.contact_method_id AND c.user_id = r.user_id
     WHERE r.user_id = p_user
       AND r.org_id IS NOT DISTINCT FROM
           CASE WHEN EXISTS (SELECT 1 FROM notification_rule o
                              WHERE o.user_id = p_user AND o.org_id = p_org)
                THEN p_org ELSE NULL END
     ORDER BY r.delay_seconds, r.id;
END $$;

-- Delivery-time dereference. Only works for a contact method that the user's
-- effective plan for the current org actually uses, so an org cannot read
-- contact methods the user reserved for another org.
CREATE FUNCTION resolve_contact_address(p_org uuid, p_user uuid, p_contact_method uuid)
  RETURNS TABLE (kind text, address text)
  LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF p_org IS DISTINCT FROM app_org_id() THEN
    RAISE EXCEPTION 'org does not match current tenant context' USING ERRCODE = '42501';
  END IF;
  RETURN QUERY
    SELECT c.kind, c.address
      FROM contact_method c
     WHERE c.id = p_contact_method AND c.user_id = p_user
       AND p_contact_method IN
           (SELECT e.contact_method_id FROM effective_notification_plan(p_org, p_user) e);
END $$;

REVOKE ALL ON FUNCTION effective_notification_plan(uuid, uuid),
  resolve_contact_address(uuid, uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION effective_notification_plan(uuid, uuid),
  resolve_contact_address(uuid, uuid, uuid) TO openduty_app;
