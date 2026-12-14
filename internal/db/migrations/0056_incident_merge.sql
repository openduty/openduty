-- A person's decision that one open incident (the child) is covered by another (the primary). While the primary is
-- open, the child's further escalation steps wait; they run as soon as the primary resolves or the person undoes the
-- merge. Both incidents keep their own history, state and resolution. Deleting the row is the unmerge.
CREATE TABLE incident_merge (
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  child_id    uuid NOT NULL,
  primary_id  uuid NOT NULL,
  merged_by   uuid,
  merged_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, child_id),
  CHECK (child_id <> primary_id),
  FOREIGN KEY (org_id, child_id) REFERENCES incident (org_id, id) ON DELETE CASCADE,
  FOREIGN KEY (org_id, primary_id) REFERENCES incident (org_id, id) ON DELETE CASCADE
);
CREATE INDEX incident_merge_primary_idx ON incident_merge (org_id, primary_id);
ALTER TABLE incident_merge ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON incident_merge
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());
