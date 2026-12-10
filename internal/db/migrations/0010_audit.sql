-- Append-only audit log of administrative and responder actions.
CREATE TABLE audit_log (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  org_id     uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  ts         timestamptz NOT NULL DEFAULT now(),
  actor      text NOT NULL,           -- user:<id> | link:<id> | slack:<name> | telegram:<id> | system
  action     text NOT NULL,           -- e.g. service.create, incident.ack
  subject    text NOT NULL DEFAULT '',
  detail_json jsonb NOT NULL DEFAULT '{}'::jsonb
);
CREATE INDEX audit_log_org_ts_idx ON audit_log (org_id, ts DESC);
ALTER TABLE audit_log ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON audit_log USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());
-- Append-only for the app role: it can read and insert, never change history.
REVOKE UPDATE, DELETE, TRUNCATE ON audit_log FROM openduty_app;
GRANT SELECT, INSERT ON audit_log TO openduty_app;
