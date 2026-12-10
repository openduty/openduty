-- Declarative mappings from arbitrary JSON alert payloads to OpenDuty alerts.
CREATE TABLE inbound_mapping (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  service_id  uuid NOT NULL,
  name        text NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
  config_json jsonb NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  UNIQUE (org_id, service_id, name),
  FOREIGN KEY (org_id, service_id) REFERENCES service (org_id, id) ON DELETE CASCADE
);
ALTER TABLE inbound_mapping ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON inbound_mapping
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());
