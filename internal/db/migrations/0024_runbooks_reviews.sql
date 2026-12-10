-- A runbook link per service, shown on its incidents.
ALTER TABLE service ADD COLUMN runbook_url text
  CHECK (runbook_url IS NULL OR (length(runbook_url) <= 2048 AND runbook_url ~* '^https?://[^[:space:]]+$'));

-- One post-incident review per incident: Markdown, started from a draft built from the timeline.
CREATE TABLE incident_review (
  incident_id uuid PRIMARY KEY,
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  body        text NOT NULL CHECK (length(body) BETWEEN 1 AND 50000),
  status      text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','final')),
  created_by  uuid,
  updated_by  uuid,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  FOREIGN KEY (org_id, incident_id) REFERENCES incident (org_id, id) ON DELETE CASCADE
);
ALTER TABLE incident_review ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON incident_review
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());
