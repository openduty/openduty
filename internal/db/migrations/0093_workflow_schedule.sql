CREATE TABLE workflow_schedule (
 org_id uuid NOT NULL REFERENCES org ON DELETE CASCADE,
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 service_id uuid NOT NULL,
 name text NOT NULL,
 config jsonb NOT NULL,
 token_hash bytea NOT NULL UNIQUE,
 next_at timestamptz,
 UNIQUE(org_id,id), UNIQUE(org_id,name),
 FOREIGN KEY (org_id,service_id) REFERENCES service(org_id,id)
);
CREATE TABLE workflow_execution (
 org_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 schedule_id uuid NOT NULL,
 due_at timestamptz NOT NULL,
 manual boolean NOT NULL,
 state text NOT NULL DEFAULT 'queued',
 attempts integer NOT NULL DEFAULT 0,
 github_id bigint,
 started_at timestamptz,
 deadline timestamptz,
 finished_at timestamptz,
 FOREIGN KEY (org_id,schedule_id) REFERENCES workflow_schedule(org_id,id) ON DELETE CASCADE,
 UNIQUE(schedule_id,github_id)
);
CREATE UNIQUE INDEX workflow_slot ON workflow_execution(schedule_id,due_at) WHERE NOT manual;
CREATE INDEX workflow_history ON workflow_execution(schedule_id,due_at DESC);
ALTER TABLE workflow_schedule ENABLE ROW LEVEL SECURITY;
ALTER TABLE workflow_execution ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON workflow_schedule USING (org_id=app_org_id()) WITH CHECK (org_id=app_org_id());
CREATE POLICY tenant_isolation ON workflow_execution USING (org_id=app_org_id()) WITH CHECK (org_id=app_org_id());
