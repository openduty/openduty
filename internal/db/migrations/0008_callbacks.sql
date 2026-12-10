-- Pre-tenant lookup for channels whose callbacks carry only an incident id
-- (Telegram callback_data is limited to 64 bytes). The id is HMAC-verified
-- before this is called; the function returns the owning org and nothing else.
CREATE FUNCTION incident_org(p_incident uuid) RETURNS uuid
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS
  $$ SELECT org_id FROM incident WHERE id = p_incident $$;
REVOKE ALL ON FUNCTION incident_org(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION incident_org(uuid) TO openduty_app;
