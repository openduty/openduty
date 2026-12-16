CREATE TABLE langfuse_hook (
 org_id uuid NOT NULL REFERENCES org ON DELETE CASCADE,
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 service_id uuid NOT NULL,
 project_id text NOT NULL,
 secret_enc bytea NOT NULL,
 secret_hash bytea NOT NULL UNIQUE,
 UNIQUE(org_id,service_id,project_id),
 FOREIGN KEY (org_id,service_id) REFERENCES service(org_id,id) ON DELETE CASCADE
);
ALTER TABLE langfuse_hook ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON langfuse_hook USING (org_id=app_org_id()) WITH CHECK (org_id=app_org_id());

CREATE TABLE langfuse_monitor (
 org_id uuid NOT NULL REFERENCES org ON DELETE CASCADE,
 service_id uuid NOT NULL,
 project_id text NOT NULL,
 monitor_id text NOT NULL,
 observed_at timestamptz NOT NULL,
 recovered boolean NOT NULL,
 PRIMARY KEY (org_id,service_id,project_id,monitor_id),
 FOREIGN KEY (org_id,service_id) REFERENCES service(org_id,id) ON DELETE CASCADE
);
ALTER TABLE langfuse_monitor ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON langfuse_monitor USING (org_id=app_org_id()) WITH CHECK (org_id=app_org_id());
