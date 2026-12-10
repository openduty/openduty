-- Shift reminders ride the notification queue. They have no incident, so the incident link becomes
-- optional and a row says what it is for; a reminder carries its own short text.
ALTER TABLE notification ALTER COLUMN incident_id DROP NOT NULL;
ALTER TABLE notification ADD COLUMN purpose text NOT NULL DEFAULT 'incident' CHECK (purpose IN ('incident','shift_reminder'));
ALTER TABLE notification ADD COLUMN message text;
ALTER TABLE notification ADD CONSTRAINT notification_purpose_shape CHECK (
  (purpose = 'incident' AND incident_id IS NOT NULL AND message IS NULL)
  OR (purpose = 'shift_reminder' AND incident_id IS NULL AND message IS NOT NULL AND length(message) <= 500));
GRANT SELECT (purpose, message) ON notification TO openduty_claim;

-- One reminder setting per person and organization: how long before a shift, and where to send it.
-- The kind is copied from the contact method when saved, so the sender never needs to read it.
CREATE TABLE shift_reminder_pref (
  org_id            uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  user_id           uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  minutes_before    int  NOT NULL CHECK (minutes_before BETWEEN 5 AND 2880),
  contact_method_id uuid NOT NULL,
  kind              text NOT NULL CHECK (kind IN ('email','sms','ntfy','pushover','telegram','slack_dm')),
  PRIMARY KEY (org_id, user_id),
  FOREIGN KEY (user_id, contact_method_id) REFERENCES contact_method (user_id, id) ON DELETE CASCADE
);
ALTER TABLE shift_reminder_pref ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON shift_reminder_pref
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- Queues a reminder for every shift that begins within its person's lead time. Safe to run as often
-- as you like: the idempotency key (person, schedule, start) makes a second run add nothing. A shift
-- that simply continues the same person's previous one on the same schedule is not announced again.
-- Returns how many were queued. Runs across organizations, so only the timer calls it.
CREATE FUNCTION enqueue_shift_reminders() RETURNS int
  LANGUAGE sql SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH ins AS (
    INSERT INTO notification (org_id, user_id, contact_method_id, kind, urgency, idempotency_key, send_after, purpose, message)
    SELECT p.org_id, p.user_id, p.contact_method_id, p.kind, 'low',
           'shiftrem:' || p.user_id || ':' || sh.schedule_id || ':' || extract(epoch FROM sh.starts_at_utc)::bigint,
           now(), 'shift_reminder',
           'You are on call for ' || left(sc.name, 80) || ' from '
             || to_char(sh.starts_at_utc AT TIME ZONE z.tz, 'Dy DD Mon HH24:MI') || ' until '
             || to_char(sh.ends_at_utc AT TIME ZONE z.tz, 'Dy DD Mon HH24:MI') || ' (' || z.tz || ').'
      FROM shift_reminder_pref p
      JOIN membership m ON m.user_id = p.user_id AND m.org_id = p.org_id
      JOIN app_user u ON u.id = p.user_id
      CROSS JOIN LATERAL (SELECT CASE WHEN EXISTS (SELECT 1 FROM pg_timezone_names WHERE name = u.timezone) THEN u.timezone ELSE 'UTC' END AS tz) z
      JOIN shift sh ON sh.org_id = p.org_id AND sh.user_id = p.user_id
      JOIN schedule sc ON sc.id = sh.schedule_id AND sc.org_id = sh.org_id
     WHERE sh.starts_at_utc > now() AND sh.starts_at_utc <= now() + make_interval(mins => p.minutes_before)
       AND NOT EXISTS (SELECT 1 FROM shift prev WHERE prev.org_id = sh.org_id AND prev.schedule_id = sh.schedule_id
                          AND prev.user_id = sh.user_id AND prev.ends_at_utc = sh.starts_at_utc)
    ON CONFLICT (org_id, idempotency_key) DO NOTHING
    RETURNING 1)
  SELECT count(*)::int FROM ins $$;
REVOKE ALL ON FUNCTION enqueue_shift_reminders() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION enqueue_shift_reminders() TO openduty_app;
