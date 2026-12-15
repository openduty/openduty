-- Importing monitors from another tool (issue #129). A run is one applied plan; an item ties one source monitor to
-- the check it created. The item's primary key is the identity of the source monitor, so applying the same plan
-- twice, or the same export from a second run, can never create a second check for it, and two organizations (or two
-- source instances) that happen to use the same object id never collide.
--
-- Nothing here holds a secret: a source credential is never read (the importer sends such monitors to manual work),
-- so a run records names, ids, digests and decisions only.

CREATE TABLE monitor_import_run (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id          uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  provider        text NOT NULL,
  source_instance text NOT NULL,
  plan_digest     text NOT NULL,
  accepted        text[] NOT NULL DEFAULT '{}',   -- the approximations the operator accepted by name
  service_slug    text NOT NULL,
  agent_selector  jsonb NOT NULL DEFAULT '{}'::jsonb,
  created_by      text NOT NULL,
  created_at      timestamptz NOT NULL DEFAULT now(),
  rolled_back_at  timestamptz,
  UNIQUE (org_id, id)
);

CREATE TABLE monitor_import_item (
  org_id          uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  provider        text NOT NULL,
  source_instance text NOT NULL,
  team            text NOT NULL DEFAULT '',
  object_id       text NOT NULL,
  run_id          uuid NOT NULL,
  check_id        uuid NOT NULL,
  source_name     text NOT NULL,
  source_status   text NOT NULL DEFAULT '',
  source_paused   boolean NOT NULL,
  -- A digest of what was created (name, target, timing, options, agent selector), read back from the check itself. A
  -- later difference means someone edited the check, or the source changed and was re-planned.
  created_digest  text NOT NULL,
  rolled_back_at  timestamptz,
  rollback_note   text NOT NULL DEFAULT '',
  PRIMARY KEY (org_id, provider, source_instance, team, object_id),
  UNIQUE (org_id, check_id),
  FOREIGN KEY (org_id, run_id) REFERENCES monitor_import_run (org_id, id) ON DELETE CASCADE,
  FOREIGN KEY (org_id, check_id) REFERENCES check_def (org_id, id) ON DELETE CASCADE
);
CREATE INDEX monitor_import_item_run_idx ON monitor_import_item (org_id, run_id);

ALTER TABLE monitor_import_run ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON monitor_import_run USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());
ALTER TABLE monitor_import_item ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON monitor_import_item USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());
