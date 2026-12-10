-- Per-service alert rules: run on every inbound alert before an incident is
-- opened. The first matching enabled rule decides (see internal/alertrule).
CREATE TABLE alert_rule (
  id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id           uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  service_id       uuid NOT NULL,                 -- the service whose inbound alerts it applies to
  name             text NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
  position         int  NOT NULL DEFAULT 0,
  enabled          boolean NOT NULL DEFAULT true,
  conditions_json  jsonb NOT NULL DEFAULT '[]',
  action           text NOT NULL CHECK (action IN ('suppress','apply')),
  route_service_id uuid,
  set_urgency      text CHECK (set_urgency IN ('high','low')),
  set_severity     text CHECK (set_severity IN ('critical','error','warning','info')),
  group_by_json    jsonb NOT NULL DEFAULT '[]',
  expires_at       timestamptz,
  created_by       uuid,
  created_at       timestamptz NOT NULL DEFAULT now(),
  FOREIGN KEY (org_id, service_id) REFERENCES service (org_id, id) ON DELETE CASCADE,
  FOREIGN KEY (org_id, route_service_id) REFERENCES service (org_id, id) ON DELETE CASCADE
);
CREATE INDEX alert_rule_svc_idx ON alert_rule (org_id, service_id, position, created_at);
ALTER TABLE alert_rule ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON alert_rule
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());
