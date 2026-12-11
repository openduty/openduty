-- External (passive) checks: a script, cron job or function posts the result instead of an agent probing.
-- The check has its own write-only token; only its hash is stored.
ALTER TABLE check_def DROP CONSTRAINT check_def_kind_check;
ALTER TABLE check_def ADD CONSTRAINT check_def_kind_check
  CHECK (kind IN ('http','tcp','tls','dns','icmp','smtp','grpc','postgres','redis','domain','host','libp2p','external'));
ALTER TABLE check_def ADD COLUMN result_token_hash bytea;
CREATE UNIQUE INDEX check_def_result_token_idx ON check_def (result_token_hash) WHERE result_token_hash IS NOT NULL;

CREATE FUNCTION resolve_result_token(p_hash bytea) RETURNS TABLE (org_id uuid, check_id uuid)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT org_id, id FROM check_def WHERE result_token_hash = p_hash AND kind = 'external' AND enabled $$;
REVOKE ALL ON FUNCTION resolve_result_token(bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION resolve_result_token(bytea) TO openduty_app;
