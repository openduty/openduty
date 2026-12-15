ALTER TABLE service_token
  ADD COLUMN label text NOT NULL DEFAULT '',
  ADD COLUMN last_used_at timestamptz;

CREATE OR REPLACE FUNCTION resolve_ingest_token(p_hash bytea) RETURNS TABLE (org_id uuid, service_id uuid)
  LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE service_token SET last_used_at = now()
   WHERE token_hash = p_hash AND revoked_at IS NULL
     AND (last_used_at IS NULL OR last_used_at < now() - interval '5 minutes');
  SELECT t.org_id, t.service_id FROM service_token t WHERE t.token_hash = p_hash AND t.revoked_at IS NULL
$$;
