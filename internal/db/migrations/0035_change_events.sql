-- Change events: deploys, config changes, feature-flag flips. They are context, not alerts: they never
-- page anyone. They show on an incident's timeline when it opens near one, and on the changes page.
CREATE TABLE change_event (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  service_id  uuid NOT NULL,
  ts          timestamptz NOT NULL,                 -- when the change happened, as the sender said
  kind        text NOT NULL DEFAULT 'deploy' CHECK (kind IN ('deploy','config','flag','other')),
  title       text NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
  url         text NOT NULL DEFAULT '' CHECK (length(url) <= 500),
  actor       text NOT NULL DEFAULT '' CHECK (length(actor) <= 100),
  -- A sender's own id for the change (a CI run id), so a retried post does not record it twice.
  external_id text CHECK (external_id IS NULL OR length(external_id) BETWEEN 1 AND 100),
  created_at  timestamptz NOT NULL DEFAULT now(),
  FOREIGN KEY (org_id, service_id) REFERENCES service (org_id, id) ON DELETE CASCADE
);
CREATE INDEX change_event_service_idx ON change_event (org_id, service_id, ts DESC);
CREATE INDEX change_event_org_idx ON change_event (org_id, ts DESC);
CREATE UNIQUE INDEX change_event_external_idx ON change_event (org_id, service_id, external_id) WHERE external_id IS NOT NULL;
ALTER TABLE change_event ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON change_event
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());
