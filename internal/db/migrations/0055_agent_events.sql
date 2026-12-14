-- The change stream for automation agents (GET /api/v1/events). Every incident timeline entry is copied here, but
-- only while the organization has an automation agent that could read it, so an installation that does not use
-- agents pays nothing. The table is a bounded window, not a history: rows older than a day, and all but the newest
-- 20000 per organization, are pruned, and the pruning point is remembered so a client that comes back too late is
-- told to start again instead of being silently given a gap. The timeline itself stays the record.
CREATE TABLE agent_event (
  seq         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  incident_id uuid NOT NULL,
  kind        text NOT NULL,
  actor       text NOT NULL,
  at          timestamptz NOT NULL DEFAULT clock_timestamp(),
  detail      jsonb NOT NULL DEFAULT '{}'
);
CREATE INDEX agent_event_org_idx ON agent_event (org_id, seq);
CREATE INDEX agent_event_age_idx ON agent_event (org_id, at);

-- The newest sequence number that was pruned away, per organization.
CREATE TABLE agent_event_floor (
  org_id uuid PRIMARY KEY REFERENCES org(id) ON DELETE CASCADE,
  seq    bigint NOT NULL
);

ALTER TABLE agent_event ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON agent_event USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());
ALTER TABLE agent_event_floor ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON agent_event_floor USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

CREATE FUNCTION agent_event_copy() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE cut bigint; mine bigint;
BEGIN
  IF NOT EXISTS (SELECT 1 FROM automation_agent WHERE org_id = NEW.org_id AND revoked_at IS NULL
                   AND (expires_at IS NULL OR expires_at > now())) THEN
    RETURN NEW;
  END IF;
  INSERT INTO agent_event (org_id, incident_id, kind, actor, detail)
  VALUES (NEW.org_id, NEW.incident_id, NEW.kind, NEW.actor,
          CASE WHEN octet_length(NEW.detail_json::text) <= 4096 THEN NEW.detail_json ELSE '{"truncated":true}'::jsonb END)
  RETURNING seq INTO mine;
  -- Prune on every 50th row rather than on every row.
  IF mine % 50 = 0 THEN
    SELECT seq INTO cut FROM agent_event WHERE org_id = NEW.org_id ORDER BY seq DESC OFFSET 20000 LIMIT 1;
    SELECT greatest(coalesce(cut, 0), coalesce(max(seq), 0)) INTO cut FROM agent_event
      WHERE org_id = NEW.org_id AND (at < now() - interval '1 day' OR seq <= coalesce(cut, 0));
    IF cut > 0 THEN
      DELETE FROM agent_event WHERE org_id = NEW.org_id AND seq <= cut;
      INSERT INTO agent_event_floor (org_id, seq) VALUES (NEW.org_id, cut)
        ON CONFLICT (org_id) DO UPDATE SET seq = greatest(agent_event_floor.seq, EXCLUDED.seq);
    END IF;
  END IF;
  RETURN NEW;
END $$;

CREATE TRIGGER incident_event_agent_copy AFTER INSERT ON incident_event
  FOR EACH ROW EXECUTE FUNCTION agent_event_copy();
