-- Component keys are public and page-local. Removing a component must never
-- broaden a subscriber's selection or turn an old post into a page-wide post.
ALTER TABLE status_page_component ADD COLUMN subscription_key text NOT NULL DEFAULT gen_random_uuid()::text UNIQUE;
-- A manual retry belongs only to the current stage, even when a post is reopened.
ALTER TABLE notification ADD COLUMN status_batch uuid;
CREATE INDEX notification_failed_status ON notification(status_batch) WHERE state='failed' AND status_batch IS NOT NULL;
ALTER TABLE status_post ADD COLUMN delivery_batch uuid NOT NULL DEFAULT gen_random_uuid(),
 ADD COLUMN components text[] NOT NULL DEFAULT '{}';
ALTER TABLE status_subscriber ADD COLUMN components text[] NOT NULL DEFAULT '{}',
  ADD COLUMN endpoint bytea,
  DROP CONSTRAINT status_subscriber_channel_check,
  ADD CHECK (channel IN ('email','sms','webhook','slack')),
  ADD CHECK ((channel IN ('webhook','slack')) = (endpoint IS NOT NULL));
ALTER TABLE status_page ADD COLUMN subscribe_webhook boolean NOT NULL DEFAULT false,
  ADD COLUMN subscribe_slack boolean NOT NULL DEFAULT false,
  ADD CHECK (audience = 'public' OR (NOT subscribe_webhook AND NOT subscribe_slack));

DROP FUNCTION public_status(text,text,uuid), public_status_posts(text,text,uuid),
  public_subscribe_options(text,text), status_subscribe(text,text,text,text,bytea,bytea);

CREATE FUNCTION public_status(p_slug text, p_host text, p_page uuid DEFAULT NULL)
  RETURNS TABLE (title text, component text, status text, sort_order int, subscription_key text)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH pg AS (
    SELECT sp.id, sp.org_id, sp.title FROM status_page sp
     WHERE CASE WHEN p_page IS NOT NULL THEN sp.id = p_page AND sp.org_id = app_org_id()
           ELSE sp.published AND sp.audience = 'public' AND (
             (p_slug <> '' AND sp.slug = p_slug)
             OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id))) END
     LIMIT 1)
  SELECT pg.title, c.display_name,
         CASE WHEN EXISTS (SELECT 1 FROM incident i WHERE i.service_id = c.service_id AND i.org_id = c.org_id
                             AND i.state IN ('triggered','acknowledged') AND i.urgency = 'high') THEN 'major_outage'
              WHEN EXISTS (SELECT 1 FROM incident i WHERE i.service_id = c.service_id AND i.org_id = c.org_id
                             AND i.state IN ('triggered','acknowledged')) THEN 'degraded'
              ELSE 'operational' END,
         c.sort_order, c.subscription_key
    FROM pg LEFT JOIN status_page_component c ON c.page_id = pg.id
   ORDER BY c.sort_order, c.display_name $$;

CREATE FUNCTION public_status_posts(p_slug text, p_host text, p_page uuid DEFAULT NULL)
  RETURNS TABLE (title text, body text, state text, started_at timestamptz, resolved_at timestamptz, components text[], delivery_batch uuid)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.title, p.body, p.state, p.started_at, p.resolved_at, p.components, p.delivery_batch
    FROM status_post p JOIN status_page sp ON sp.id = p.page_id AND sp.org_id = p.org_id
   WHERE p.started_at > now() - interval '14 days' AND
     CASE WHEN p_page IS NOT NULL THEN sp.id = p_page AND sp.org_id = app_org_id()
     ELSE sp.published AND sp.audience = 'public' AND (
       (p_slug <> '' AND sp.slug = p_slug)
       OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id))) END
   ORDER BY p.started_at DESC LIMIT 50 $$;

CREATE FUNCTION public_subscribe_options(p_slug text, p_host text)
  RETURNS TABLE (email boolean, sms boolean, webhook boolean, slack boolean)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT sp.subscribe_email, sp.subscribe_sms, sp.subscribe_webhook, sp.subscribe_slack FROM status_page sp
   WHERE sp.published AND sp.audience = 'public' AND (
       (p_slug <> '' AND sp.slug = p_slug)
       OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id)))
   LIMIT 1 $$;

-- A visitor asks to subscribe. Outcomes: unavailable (no such page, or this channel is off),
-- invalid (the address is malformed), limited (a limit below was hit), exists (already confirmed:
-- nothing to send) and sent (a confirmation message should go out; the row is pending until the
-- visitor confirms, and is dropped after 48 hours).
--   per client address: 10 requests an hour        per address: 3 confirmations a day
--   per page: 300 confirmations a day (30 by SMS)  per page: 5000 subscribers
CREATE FUNCTION status_subscribe(p_slug text, p_host text, p_channel text, p_address text, p_ip bytea, p_addr bytea,
  p_components text[] DEFAULT '{}', p_endpoint bytea DEFAULT NULL)
  RETURNS TABLE (outcome text, subscriber_id uuid, org_id uuid, page_title text)
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  pg record; n int; sid uuid; was_confirmed timestamptz; found_row boolean;
BEGIN
  SELECT sp.id, sp.org_id, sp.title, sp.subscribe_email, sp.subscribe_sms, sp.subscribe_webhook, sp.subscribe_slack INTO pg FROM status_page sp
   WHERE sp.published AND sp.audience = 'public' AND (
       (p_slug <> '' AND sp.slug = p_slug)
       OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id)))
   LIMIT 1 FOR UPDATE;
  IF NOT FOUND OR NOT (CASE p_channel WHEN 'email' THEN pg.subscribe_email WHEN 'sms' THEN pg.subscribe_sms
    WHEN 'webhook' THEN pg.subscribe_webhook WHEN 'slack' THEN pg.subscribe_slack ELSE false END) THEN
    RETURN QUERY SELECT 'unavailable'::text, NULL::uuid, NULL::uuid, NULL::text; RETURN;
  END IF;

  DELETE FROM status_subscribe_attempt a WHERE a.ts < now() - interval '2 days';
  DELETE FROM status_subscriber s WHERE s.page_id = pg.id AND s.confirmed_at IS NULL AND s.created_at < now() - interval '48 hours';

  -- The request counts against the client's limit whatever its outcome.
  SELECT count(*) INTO n FROM status_subscribe_attempt a WHERE a.ip_hash = p_ip AND a.ts > now() - interval '1 hour';
  IF n >= 10 THEN
    INSERT INTO status_subscribe_attempt (org_id, page_id, ip_hash, addr_hash, channel, sent) VALUES (pg.org_id, pg.id, p_ip, p_addr, p_channel, false);
    RETURN QUERY SELECT 'limited'::text, NULL::uuid, NULL::uuid, NULL::text; RETURN;
  END IF;

  IF EXISTS (SELECT 1 FROM unnest(p_components) AS k WHERE NOT EXISTS (
       SELECT 1 FROM status_page_component c WHERE c.page_id = pg.id AND c.subscription_key = k))
     OR (p_channel IN ('webhook','slack') AND (p_endpoint IS NULL OR length(p_endpoint) > 4096))
     OR (p_channel = 'email' AND (length(p_address) > 254 OR p_address !~ '^[^@[:space:],;<>]+@[^@[:space:],;<>]+\.[^@[:space:],;<>]+$'))
     OR (p_channel = 'sms' AND p_address !~ '^\+[1-9][0-9]{6,14}$') THEN
    INSERT INTO status_subscribe_attempt (org_id, page_id, ip_hash, addr_hash, channel, sent) VALUES (pg.org_id, pg.id, p_ip, p_addr, p_channel, false);
    RETURN QUERY SELECT 'invalid'::text, NULL::uuid, NULL::uuid, NULL::text; RETURN;
  END IF;

  SELECT s.id, s.confirmed_at, true INTO sid, was_confirmed, found_row FROM status_subscriber s
   WHERE s.page_id = pg.id AND s.channel = p_channel AND s.address = p_address;
  IF found_row AND was_confirmed IS NOT NULL THEN
    INSERT INTO status_subscribe_attempt (org_id, page_id, ip_hash, addr_hash, channel, sent) VALUES (pg.org_id, pg.id, p_ip, p_addr, p_channel, false);
    RETURN QUERY SELECT 'exists'::text, NULL::uuid, NULL::uuid, NULL::text; RETURN;
  END IF;

  SELECT count(*) INTO n FROM status_subscribe_attempt a WHERE a.page_id = pg.id AND a.addr_hash = p_addr AND a.channel = p_channel AND a.sent AND a.ts > now() - interval '1 day';
  IF n >= 3 THEN
    INSERT INTO status_subscribe_attempt (org_id, page_id, ip_hash, addr_hash, channel, sent) VALUES (pg.org_id, pg.id, p_ip, p_addr, p_channel, false);
    RETURN QUERY SELECT 'limited'::text, NULL::uuid, NULL::uuid, NULL::text; RETURN;
  END IF;
  SELECT count(*) INTO n FROM status_subscribe_attempt a WHERE a.page_id = pg.id AND a.channel = p_channel AND a.sent AND a.ts > now() - interval '1 day';
  IF n >= (CASE p_channel WHEN 'sms' THEN 30 ELSE 300 END) THEN
    INSERT INTO status_subscribe_attempt (org_id, page_id, ip_hash, addr_hash, channel, sent) VALUES (pg.org_id, pg.id, p_ip, p_addr, p_channel, false);
    RETURN QUERY SELECT 'limited'::text, NULL::uuid, NULL::uuid, NULL::text; RETURN;
  END IF;

  IF NOT COALESCE(found_row, false) THEN
    SELECT count(*) INTO n FROM status_subscriber s WHERE s.page_id = pg.id;
    IF n >= 5000 THEN
      INSERT INTO status_subscribe_attempt (org_id, page_id, ip_hash, addr_hash, channel, sent) VALUES (pg.org_id, pg.id, p_ip, p_addr, p_channel, false);
      RETURN QUERY SELECT 'limited'::text, NULL::uuid, NULL::uuid, NULL::text; RETURN;
    END IF;
    INSERT INTO status_subscriber (org_id, page_id, channel, address, components, endpoint)
      VALUES (pg.org_id, pg.id, p_channel, p_address, p_components, p_endpoint) RETURNING id INTO sid;
  END IF;
  INSERT INTO status_subscribe_attempt (org_id, page_id, ip_hash, addr_hash, channel, sent) VALUES (pg.org_id, pg.id, p_ip, p_addr, p_channel, true);
  RETURN QUERY SELECT 'sent'::text, sid, pg.org_id, pg.title;
END $$;

REVOKE ALL ON FUNCTION public_status(text,text,uuid), public_status_posts(text,text,uuid),
  public_subscribe_options(text,text), status_subscribe(text,text,text,text,bytea,bytea,text[],bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public_status(text,text,uuid), public_status_posts(text,text,uuid),
  public_subscribe_options(text,text), status_subscribe(text,text,text,text,bytea,bytea,text[],bytea) TO openduty_app;
