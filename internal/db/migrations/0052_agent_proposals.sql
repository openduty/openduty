-- Approvals for automation agents. An agent action that silences a pager (snooze, resolve) can be held as a
-- proposal that a responder approves or rejects. Which actions are held is a per-organization policy; with no row,
-- snooze and resolve are held.
CREATE TABLE automation_policy (
  org_id           uuid PRIMARY KEY REFERENCES org(id) ON DELETE CASCADE,
  require_approval text[] NOT NULL DEFAULT ARRAY['snooze','resolve']
                   CHECK (require_approval <@ ARRAY['ack','snooze','note','resolve']::text[]),
  updated_by       uuid,
  updated_at       timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE automation_policy ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON automation_policy
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

CREATE TABLE agent_proposal (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id        uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  agent_id      uuid NOT NULL,
  agent_name    text NOT NULL,
  incident_id   uuid NOT NULL,
  action        text NOT NULL CHECK (action IN ('ack','snooze','note','resolve')),
  params_json   jsonb NOT NULL DEFAULT '{}',
  reason        text NOT NULL,
  state         text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','approved','rejected','obsolete')),
  created_at    timestamptz NOT NULL DEFAULT now(),
  expires_at    timestamptz NOT NULL,
  decided_by    uuid,
  decided_at    timestamptz,
  decision_note text,
  FOREIGN KEY (org_id, incident_id) REFERENCES incident (org_id, id) ON DELETE CASCADE
);
CREATE INDEX agent_proposal_incident_idx ON agent_proposal (org_id, incident_id, created_at DESC);
CREATE INDEX agent_proposal_pending_idx ON agent_proposal (org_id, created_at DESC) WHERE state = 'pending';
ALTER TABLE agent_proposal ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON agent_proposal
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());
