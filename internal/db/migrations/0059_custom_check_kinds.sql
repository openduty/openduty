-- Custom agents: an agent in any language declares the check kinds it can run (Hello.kinds, protocol minor 6). Core
-- stores the declaration per agent, validates checks of the kind against its schema, and assigns a custom:<name>
-- check only to agents that declared the name. Core executes nothing.
CREATE TABLE agent_kind (
  org_id             uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  agent_id           uuid NOT NULL,
  name               text NOT NULL CHECK (name ~ '^[a-z][a-z0-9_-]{0,31}$'),
  title              text NOT NULL,
  target_label       text NOT NULL DEFAULT '',
  target_placeholder text NOT NULL DEFAULT '',
  schema_json        jsonb NOT NULL,
  secrets            text[] NOT NULL DEFAULT '{}',
  declared_at        timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (agent_id, name),
  FOREIGN KEY (org_id, agent_id) REFERENCES agent (org_id, id) ON DELETE CASCADE
);
CREATE INDEX agent_kind_org_idx ON agent_kind (org_id, name);
ALTER TABLE agent_kind ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON agent_kind USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON agent_kind TO openduty_app;

-- An organization can turn custom kinds off: declarations are then ignored and no custom check is assigned.
ALTER TABLE org ADD COLUMN custom_kinds_enabled boolean NOT NULL DEFAULT true;

-- A check's kind is one of the built-in names, or custom:<name> for a declared one.
ALTER TABLE check_def DROP CONSTRAINT check_def_kind_check;
ALTER TABLE check_def ADD CONSTRAINT check_def_kind_check
  CHECK (kind IN ('http','tcp','tls','dns','icmp','smtp','grpc','postgres','redis','domain','host','libp2p','external','journey')
         OR kind ~ '^custom:[a-z][a-z0-9_-]{0,31}$');
