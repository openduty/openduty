-- An organization may read a contact method only if the person's notification plan for that
-- organization uses it (so a number reserved for another organization stays private). A shift
-- reminder setting is the person choosing a contact method for this organization too, so it counts.
CREATE OR REPLACE FUNCTION resolve_contact_address(p_org uuid, p_user uuid, p_contact_method uuid)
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
       AND (p_contact_method IN (SELECT e.contact_method_id FROM effective_notification_plan(p_org, p_user) e)
            OR EXISTS (SELECT 1 FROM shift_reminder_pref r
                        WHERE r.org_id = p_org AND r.user_id = p_user AND r.contact_method_id = p_contact_method));
END $$;
