CREATE TABLE escalation_channel (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id uuid NOT NULL REFERENCES org ON DELETE CASCADE,
  name text NOT NULL,
  destination bytea NOT NULL,
  UNIQUE (org_id, name)
);
ALTER TABLE escalation_channel ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON escalation_channel USING (org_id=app_org_id()) WITH CHECK (org_id=app_org_id());

ALTER TABLE escalation_step DROP CONSTRAINT escalation_step_target_kind_check;
ALTER TABLE escalation_step ADD CONSTRAINT escalation_step_target_kind_check
  CHECK (target_kind IN ('schedule','user','agent','channel') AND (target_kind <> 'channel' OR routing = 'all'));

ALTER TABLE notification DROP CONSTRAINT notification_purpose_shape;
ALTER TABLE notification ADD CONSTRAINT notification_purpose_shape CHECK (
  (purpose = 'incident' AND incident_id IS NOT NULL AND user_id IS NOT NULL AND contact_method_id IS NOT NULL
     AND message IS NULL AND subscriber_id IS NULL)
  OR (purpose = 'incident' AND kind = 'slack' AND incident_id IS NOT NULL AND subject IS NOT NULL
      AND user_id IS NULL AND contact_method_id IS NULL AND notification_rule_id IS NULL
      AND message IS NULL AND subscriber_id IS NULL)
  OR (purpose IN ('shift_reminder','contact_test') AND incident_id IS NULL AND user_id IS NOT NULL AND contact_method_id IS NOT NULL
     AND message IS NOT NULL AND length(message) <= 500 AND subscriber_id IS NULL)
  OR (purpose IN ('status_confirm','status_update') AND subscriber_id IS NOT NULL AND incident_id IS NULL
     AND user_id IS NULL AND contact_method_id IS NULL
     AND message IS NOT NULL AND length(message) <= 2000 AND subject IS NOT NULL AND length(subject) <= 300)
  OR (purpose = 'reliability_report' AND incident_id IS NULL AND subscriber_id IS NULL
     AND user_id IS NOT NULL AND contact_method_id IS NOT NULL
     AND message IS NOT NULL AND length(message) <= 30000 AND subject IS NOT NULL AND length(subject) <= 300)
  OR (purpose IN ('account_verify','password_reset') AND kind = 'email' AND incident_id IS NULL AND subscriber_id IS NULL
     AND user_id IS NOT NULL AND contact_method_id IS NULL
     AND message IS NOT NULL AND length(message) <= 2000 AND subject IS NOT NULL AND length(subject) <= 300)
  OR (purpose IN ('lifecycle','member_invite') AND incident_id IS NULL AND subscriber_id IS NULL
      AND user_id IS NULL AND contact_method_id IS NULL AND message IS NOT NULL AND subject IS NOT NULL
      AND ((purpose='lifecycle' AND kind='webhook') OR (purpose='member_invite' AND kind='email'))));
