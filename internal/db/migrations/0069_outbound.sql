ALTER TABLE notification DROP CONSTRAINT notification_purpose_check;
ALTER TABLE notification ADD CONSTRAINT notification_purpose_check
  CHECK (purpose IN ('incident','shift_reminder','status_confirm','status_update','reliability_report','account_verify','password_reset','contact_test','lifecycle','member_invite'));
ALTER TABLE notification DROP CONSTRAINT notification_purpose_shape;
ALTER TABLE notification ADD CONSTRAINT notification_purpose_shape CHECK (
  (purpose = 'incident' AND incident_id IS NOT NULL AND user_id IS NOT NULL AND contact_method_id IS NOT NULL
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

ALTER TABLE member_invite ADD COLUMN id uuid UNIQUE NOT NULL DEFAULT gen_random_uuid(),
 ADD COLUMN delivery_token bytea;

CREATE TABLE lifecycle_hook (
 id uuid PRIMARY KEY,
 org_id uuid NOT NULL REFERENCES org ON DELETE CASCADE,
 service_id uuid,
 destination bytea NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 FOREIGN KEY (org_id,service_id) REFERENCES service(org_id,id) ON DELETE CASCADE
);
CREATE INDEX lifecycle_by_org ON lifecycle_hook(org_id,service_id);
ALTER TABLE lifecycle_hook ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON lifecycle_hook USING (org_id=app_org_id()) WITH CHECK (org_id=app_org_id());

-- A timeline event and its outbound copies commit together. No incident_id
-- on these queue entries: acknowledging a page must not cancel an event.
CREATE FUNCTION emit_lifecycle() RETURNS trigger LANGUAGE plpgsql SET search_path=public,pg_temp AS $$
BEGIN
 INSERT INTO notification(org_id,purpose,kind,urgency,idempotency_key,send_after,subject,message)
 SELECT NEW.org_id,'lifecycle','webhook','low','hook:'||h.id||':'||NEW.id,now(),h.id::text,
  jsonb_build_object('version',1,'event_id',NEW.id,'occurred_at',NEW.ts,
   'event',CASE NEW.kind WHEN 'note' THEN 'note_added' ELSE NEW.kind END,
   'incident_id',i.id,'service_id',i.service_id,'title',i.title,'state',i.state,
   'urgency',i.urgency,'step',NEW.detail_json->'step',
   'note',CASE WHEN NEW.kind='note' THEN NEW.detail_json->>'text' END)::text
 FROM lifecycle_hook h JOIN incident i ON i.org_id=h.org_id AND i.id=NEW.incident_id
 WHERE h.org_id=NEW.org_id AND (h.service_id IS NULL OR h.service_id=i.service_id);
 RETURN NEW;
END $$;
CREATE TRIGGER lifecycle_delivery AFTER INSERT ON incident_event FOR EACH ROW
 WHEN (NEW.kind IN ('triggered','acknowledged','resolved','escalated','note'))
 EXECUTE FUNCTION emit_lifecycle();
