ALTER TABLE incident
  ADD COLUMN priority text CHECK (priority IN ('P1','P2','P3','P4','P5')),
  ADD COLUMN commander_id uuid REFERENCES app_user(id) ON DELETE SET NULL,
  ADD COLUMN responder_ids uuid[] NOT NULL DEFAULT '{}';

CREATE INDEX audit_bulk_request ON audit_log (org_id, subject, actor, (detail_json->>'request_id'))
  WHERE action IN ('incident.bulk.ack','incident.bulk.resolve');
