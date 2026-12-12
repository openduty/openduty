-- A browser can replace its push subscription by itself (the "pushsubscriptionchange" event), at a time when
-- nobody is signed in. The service worker proves it is the same device with a signed renewal token for exactly
-- one contact method and the endpoint it holds now. This function swaps that one subscription and nothing else.
-- It succeeds when the stored endpoint is the old one, or already the new one (a retry after a lost answer).
CREATE FUNCTION webpush_renew(p_id uuid, p_old_endpoint text, p_new_address text) RETURNS boolean
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE cur text;
BEGIN
  SELECT address INTO cur FROM contact_method WHERE id = p_id AND kind = 'webpush' FOR UPDATE;
  IF NOT FOUND THEN RETURN false; END IF;
  IF (cur::jsonb ->> 'endpoint') = p_old_endpoint OR (cur::jsonb ->> 'endpoint') = (p_new_address::jsonb ->> 'endpoint') THEN
    UPDATE contact_method SET address = p_new_address WHERE id = p_id;
    RETURN true;
  END IF;
  RETURN false;
END $$;
REVOKE ALL ON FUNCTION webpush_renew(uuid, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION webpush_renew(uuid, text, text) TO openduty_app;
