CREATE TABLE incident_broadcast (
 org_id uuid NOT NULL REFERENCES org ON DELETE CASCADE,
 position bigint NOT NULL CHECK (position > 0),
 event_id uuid NOT NULL,
 incident_id uuid NOT NULL,
 sequence bigint NOT NULL CHECK (sequence > 0),
 payload bytea NOT NULL CHECK (octet_length(payload) BETWEEN 1 AND 8192),
 key_id uuid NOT NULL,
 signature bytea NOT NULL CHECK (octet_length(signature) > 0),
 FOREIGN KEY (org_id,key_id) REFERENCES broadcast_key(org_id,id),
 PRIMARY KEY (org_id,event_id),
 UNIQUE (org_id,incident_id,sequence),
 UNIQUE (org_id,position)
);
ALTER TABLE incident_broadcast ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON incident_broadcast USING (org_id=app_org_id()) WITH CHECK (org_id=app_org_id());
REVOKE UPDATE, DELETE ON incident_broadcast FROM openduty_app;

ALTER TABLE lifecycle_hook ADD COLUMN broadcast_only boolean NOT NULL DEFAULT false
 CHECK (NOT broadcast_only OR service_id IS NULL);

CREATE OR REPLACE FUNCTION emit_lifecycle() RETURNS trigger LANGUAGE plpgsql SET search_path=public,pg_temp AS $$
BEGIN
 INSERT INTO notification(org_id,purpose,kind,urgency,idempotency_key,send_after,subject,message)
 SELECT NEW.org_id,'lifecycle','webhook','low','hook:'||h.id||':'||NEW.id,now(),h.id::text,
  jsonb_build_object('version',1,'event_id',NEW.id,'occurred_at',NEW.ts,
   'event',CASE NEW.kind WHEN 'note' THEN 'note_added' ELSE NEW.kind END,
   'incident_id',i.id,'service_id',i.service_id,'title',i.title,'state',i.state,
   'urgency',i.urgency,'step',NEW.detail_json->'step',
   'note',CASE WHEN NEW.kind='note' THEN NEW.detail_json->>'text' END)::text
 FROM lifecycle_hook h JOIN incident i ON i.org_id=h.org_id AND i.id=NEW.incident_id
 WHERE NOT h.broadcast_only AND h.org_id=NEW.org_id AND (h.service_id IS NULL OR h.service_id=i.service_id);
 RETURN NEW;
END $$;
