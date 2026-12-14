-- A person's decision about two incidents that look related. Suggestions themselves are computed when asked and
-- stored nowhere; only a decision is: "linked" (show them together) or "dismissed" (stop suggesting this pair).
-- A link changes nothing about paging: each incident still pages by its own policy. Deleting the row undoes it.
CREATE TABLE incident_link (
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  a_id        uuid NOT NULL,
  b_id        uuid NOT NULL,
  state       text NOT NULL CHECK (state IN ('linked','dismissed')),
  reasons     jsonb NOT NULL DEFAULT '[]',
  decided_by  uuid,
  decided_at  timestamptz NOT NULL DEFAULT now(),
  -- One row per pair, stored with the smaller id first.
  PRIMARY KEY (org_id, a_id, b_id),
  CHECK (a_id < b_id),
  FOREIGN KEY (org_id, a_id) REFERENCES incident (org_id, id) ON DELETE CASCADE,
  FOREIGN KEY (org_id, b_id) REFERENCES incident (org_id, id) ON DELETE CASCADE
);
CREATE INDEX incident_link_b_idx ON incident_link (org_id, b_id);
ALTER TABLE incident_link ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON incident_link
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());
