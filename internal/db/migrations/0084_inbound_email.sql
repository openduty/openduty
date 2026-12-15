ALTER TABLE service ADD COLUMN email_address_hash bytea;
CREATE UNIQUE INDEX service_email_address ON service(email_address_hash) WHERE email_address_hash IS NOT NULL;

CREATE FUNCTION resolve_email_address(p_hash bytea) RETURNS TABLE (org_id uuid, service_id uuid)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.org_id, s.id FROM service s WHERE s.email_address_hash = p_hash
$$;
REVOKE ALL ON FUNCTION resolve_email_address(bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION resolve_email_address(bytea) TO openduty_app;

-- Rules can route the alert to another service. The key includes the original service.
CREATE INDEX alert_email_receipt ON alert(org_id, dedup_key) WHERE source = 'email';
