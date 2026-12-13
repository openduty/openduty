-- Weekly reliability report: one schedule per organization, and each member chooses whether to receive it
-- and where (email only: the report is long). Nothing is stored about the report itself; it is computed
-- from incidents, alerts and check results when it is due, and the text rides the notification queue so
-- retries and provider outages are handled like any other message.
CREATE TABLE reliability_report (
  org_id          uuid PRIMARY KEY REFERENCES org(id) ON DELETE CASCADE,
  enabled         boolean NOT NULL DEFAULT false,
  weekday         int  NOT NULL DEFAULT 1 CHECK (weekday BETWEEN 0 AND 6),   -- 0 is Sunday
  hour            int  NOT NULL DEFAULT 8 CHECK (hour BETWEEN 0 AND 23),
  timezone        text NOT NULL DEFAULT 'UTC' CHECK (length(timezone) BETWEEN 1 AND 64),
  -- The end of the newest period already prepared, so a restarted timer never sends a week twice.
  last_period_end timestamptz,
  updated_at      timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE reliability_report ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON reliability_report
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

CREATE TABLE reliability_report_pref (
  org_id            uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  user_id           uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  contact_method_id uuid NOT NULL,
  PRIMARY KEY (org_id, user_id),
  FOREIGN KEY (user_id, contact_method_id) REFERENCES contact_method (user_id, id) ON DELETE CASCADE
);
ALTER TABLE reliability_report_pref ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON reliability_report_pref
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- The report is a new kind of message on the queue: to a person, over email, with its own subject and text.
ALTER TABLE notification DROP CONSTRAINT notification_purpose_check;
ALTER TABLE notification ADD CONSTRAINT notification_purpose_check
  CHECK (purpose IN ('incident','shift_reminder','status_confirm','status_update','reliability_report'));
ALTER TABLE notification DROP CONSTRAINT notification_purpose_shape;
ALTER TABLE notification ADD CONSTRAINT notification_purpose_shape CHECK (
  (purpose = 'incident' AND incident_id IS NOT NULL AND user_id IS NOT NULL AND contact_method_id IS NOT NULL
     AND message IS NULL AND subscriber_id IS NULL)
  OR (purpose = 'shift_reminder' AND incident_id IS NULL AND user_id IS NOT NULL AND contact_method_id IS NOT NULL
     AND message IS NOT NULL AND length(message) <= 500 AND subscriber_id IS NULL)
  OR (purpose IN ('status_confirm','status_update') AND subscriber_id IS NOT NULL AND incident_id IS NULL
     AND user_id IS NULL AND contact_method_id IS NULL
     AND message IS NOT NULL AND length(message) <= 2000 AND subject IS NOT NULL AND length(subject) <= 300)
  OR (purpose = 'reliability_report' AND incident_id IS NULL AND subscriber_id IS NULL
     AND user_id IS NOT NULL AND contact_method_id IS NOT NULL
     AND message IS NOT NULL AND length(message) <= 30000 AND subject IS NOT NULL AND length(subject) <= 300));

-- Choosing an address for the report is the person choosing it for this organization, like a shift reminder.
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
                        WHERE r.org_id = p_org AND r.user_id = p_user AND r.contact_method_id = p_contact_method)
            OR EXISTS (SELECT 1 FROM reliability_report_pref r
                        WHERE r.org_id = p_org AND r.user_id = p_user AND r.contact_method_id = p_contact_method));
END $$;
