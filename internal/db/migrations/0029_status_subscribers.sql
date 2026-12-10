-- Status page subscribers: customers who get an email or SMS when the page posts an update.
-- Subscribing needs no account, so everything public goes through SECURITY DEFINER functions with
-- limits that live in the database (several instances share them).
ALTER TABLE status_page ADD COLUMN subscribe_email boolean NOT NULL DEFAULT false;
ALTER TABLE status_page ADD COLUMN subscribe_sms   boolean NOT NULL DEFAULT false;

CREATE TABLE status_subscriber (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id       uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  page_id      uuid NOT NULL,
  channel      text NOT NULL CHECK (channel IN ('email','sms')),
  address      text NOT NULL CHECK (length(address) <= 254),
  confirmed_at timestamptz,
  created_at   timestamptz NOT NULL DEFAULT now(),
  UNIQUE (page_id, channel, address),
  UNIQUE (org_id, id),
  FOREIGN KEY (org_id, page_id) REFERENCES status_page (org_id, id) ON DELETE CASCADE
);
CREATE INDEX status_subscriber_page_idx ON status_subscriber (page_id, confirmed_at);
ALTER TABLE status_subscriber ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON status_subscriber
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- Every subscribe request, kept two days, as hashes (a keyed hash of the client address and of the
-- subscriber's address), so limits can be applied without keeping either in the clear. Nobody reads
-- this directly: only the functions below.
CREATE TABLE status_subscribe_attempt (
  org_id    uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  page_id   uuid NOT NULL,
  ip_hash   bytea NOT NULL,
  addr_hash bytea NOT NULL,
  channel   text NOT NULL,
  sent      boolean NOT NULL,
  ts        timestamptz NOT NULL DEFAULT now(),
  FOREIGN KEY (org_id, page_id) REFERENCES status_page (org_id, id) ON DELETE CASCADE
);
CREATE INDEX status_subscribe_attempt_ip_idx   ON status_subscribe_attempt (ip_hash, ts);
CREATE INDEX status_subscribe_attempt_page_idx ON status_subscribe_attempt (page_id, ts);
CREATE INDEX status_subscribe_attempt_ts_idx   ON status_subscribe_attempt (ts);
ALTER TABLE status_subscribe_attempt ENABLE ROW LEVEL SECURITY;
CREATE POLICY deny_all ON status_subscribe_attempt USING (false) WITH CHECK (false);

-- Messages to subscribers ride the notification queue: confirmation requests and page updates.
-- They have a subscriber instead of a person, and carry their own subject and text.
ALTER TABLE notification ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE notification ALTER COLUMN contact_method_id DROP NOT NULL;
ALTER TABLE notification ADD COLUMN subscriber_id uuid;
ALTER TABLE notification ADD COLUMN subject text;
ALTER TABLE notification ADD FOREIGN KEY (org_id, subscriber_id) REFERENCES status_subscriber (org_id, id) ON DELETE CASCADE;
ALTER TABLE notification DROP CONSTRAINT notification_purpose_check;
ALTER TABLE notification ADD CONSTRAINT notification_purpose_check CHECK (purpose IN ('incident','shift_reminder','status_confirm','status_update'));
ALTER TABLE notification DROP CONSTRAINT notification_purpose_shape;
ALTER TABLE notification ADD CONSTRAINT notification_purpose_shape CHECK (
  (purpose = 'incident' AND incident_id IS NOT NULL AND user_id IS NOT NULL AND contact_method_id IS NOT NULL
     AND message IS NULL AND subscriber_id IS NULL)
  OR (purpose = 'shift_reminder' AND incident_id IS NULL AND user_id IS NOT NULL AND contact_method_id IS NOT NULL
     AND message IS NOT NULL AND length(message) <= 500 AND subscriber_id IS NULL)
  OR (purpose IN ('status_confirm','status_update') AND subscriber_id IS NOT NULL AND incident_id IS NULL
     AND user_id IS NULL AND contact_method_id IS NULL
     AND message IS NOT NULL AND length(message) <= 2000 AND subject IS NOT NULL AND length(subject) <= 300));
GRANT SELECT (subscriber_id, subject) ON notification TO openduty_claim;

-- Which subscription forms a published page shows.
CREATE FUNCTION public_subscribe_options(p_slug text, p_host text)
  RETURNS TABLE (email boolean, sms boolean)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT sp.subscribe_email, sp.subscribe_sms FROM status_page sp
   WHERE sp.published AND (
       (p_slug <> '' AND sp.slug = p_slug)
       OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id)))
   LIMIT 1 $$;

-- A visitor asks to subscribe. Outcomes: unavailable (no such page, or this channel is off),
-- invalid (the address is malformed), limited (a limit below was hit), exists (already confirmed:
-- nothing to send) and sent (a confirmation message should go out; the row is pending until the
-- visitor confirms, and is dropped after 48 hours).
--   per client address: 10 requests an hour        per address: 3 confirmations a day
--   per page: 300 confirmations a day (30 by SMS)  per page: 5000 subscribers
CREATE FUNCTION status_subscribe(p_slug text, p_host text, p_channel text, p_address text, p_ip bytea, p_addr bytea)
  RETURNS TABLE (outcome text, subscriber_id uuid, org_id uuid, page_title text)
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  pg record; n int; sid uuid; was_confirmed timestamptz; found_row boolean;
BEGIN
  SELECT sp.id, sp.org_id, sp.title, sp.subscribe_email, sp.subscribe_sms INTO pg FROM status_page sp
   WHERE sp.published AND (
       (p_slug <> '' AND sp.slug = p_slug)
       OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id)))
   LIMIT 1;
  IF NOT FOUND OR NOT (CASE p_channel WHEN 'email' THEN pg.subscribe_email WHEN 'sms' THEN pg.subscribe_sms ELSE false END) THEN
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

  IF (p_channel = 'email' AND (length(p_address) > 254 OR p_address !~ '^[^@[:space:],;<>]+@[^@[:space:],;<>]+\.[^@[:space:],;<>]+$'))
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
    INSERT INTO status_subscriber (org_id, page_id, channel, address) VALUES (pg.org_id, pg.id, p_channel, p_address) RETURNING id INTO sid;
  END IF;
  INSERT INTO status_subscribe_attempt (org_id, page_id, ip_hash, addr_hash, channel, sent) VALUES (pg.org_id, pg.id, p_ip, p_addr, p_channel, true);
  RETURN QUERY SELECT 'sent'::text, sid, pg.org_id, pg.title;
END $$;

-- The visitor follows the confirmation link. Repeating it is harmless; an unconfirmed
-- subscription older than 48 hours no longer confirms.
CREATE FUNCTION status_confirm(p_slug text, p_host text, p_id uuid)
  RETURNS TABLE (page_title text)
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE status_subscriber s SET confirmed_at = coalesce(s.confirmed_at, now())
    FROM status_page sp
   WHERE s.id = p_id AND sp.id = s.page_id AND sp.org_id = s.org_id AND sp.published
     AND (s.confirmed_at IS NOT NULL OR s.created_at > now() - interval '48 hours')
     AND ((p_slug <> '' AND sp.slug = p_slug)
       OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id)))
  RETURNING sp.title $$;

-- Unsubscribing works even if the page has since been unpublished.
CREATE FUNCTION status_unsubscribe(p_slug text, p_host text, p_id uuid)
  RETURNS TABLE (page_title text)
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  DELETE FROM status_subscriber s USING status_page sp
   WHERE s.id = p_id AND sp.id = s.page_id AND sp.org_id = s.org_id
     AND ((p_slug <> '' AND sp.slug = p_slug)
       OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id)))
  RETURNING sp.title $$;

REVOKE ALL ON FUNCTION public_subscribe_options(text,text), status_subscribe(text,text,text,text,bytea,bytea),
  status_confirm(text,text,uuid), status_unsubscribe(text,text,uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public_subscribe_options(text,text), status_subscribe(text,text,text,text,bytea,bytea),
  status_confirm(text,text,uuid), status_unsubscribe(text,text,uuid) TO openduty_app;
