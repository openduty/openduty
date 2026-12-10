-- Inbound SMS carries only a sender number and text, and arrives before any
-- tenant is known. This SECURITY DEFINER function answers one narrow question:
-- which open incidents recently notified this exact number, and which user and
-- org does each belong to? It returns no addresses and nothing else.
CREATE FUNCTION sms_candidates(p_phone text)
  RETURNS TABLE (org_id uuid, user_id uuid, incident_id uuid)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT DISTINCT n.org_id, n.user_id, n.incident_id
    FROM contact_method c
    JOIN notification n ON n.user_id = c.user_id AND n.contact_method_id = c.id
    JOIN incident i ON i.id = n.incident_id AND i.org_id = n.org_id
   WHERE c.address = p_phone AND c.kind IN ('sms','voice')
     AND n.state = 'sent' AND n.created_at > now() - interval '24 hours'
     AND i.state IN ('triggered','acknowledged')
     AND user_in_org(n.user_id, n.org_id)
$$;
REVOKE ALL ON FUNCTION sms_candidates(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION sms_candidates(text) TO openduty_app;
