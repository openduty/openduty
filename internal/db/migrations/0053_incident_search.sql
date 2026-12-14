-- Full-text search over past incidents, with nothing but Postgres: "have we seen this before, and what fixed it?"
--
-- incident_search holds one tsvector per incident, built by the application from text that has already had
-- credential-shaped strings removed (title, resolution note, review, notes and alert summaries). Only lexemes are
-- stored, never the text. A change to any of those marks the incident dirty; the next search for the organization
-- re-indexes what is dirty first, so results are never stale and no background job or per-organization timer is
-- needed.
CREATE TABLE incident_search (
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  incident_id uuid NOT NULL,
  doc         tsvector NOT NULL,
  indexed_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, incident_id),
  FOREIGN KEY (org_id, incident_id) REFERENCES incident (org_id, id) ON DELETE CASCADE
);
CREATE INDEX incident_search_doc_idx ON incident_search USING gin (doc);
ALTER TABLE incident_search ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON incident_search
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

CREATE TABLE incident_search_dirty (
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  incident_id uuid NOT NULL,
  marked_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, incident_id),
  FOREIGN KEY (org_id, incident_id) REFERENCES incident (org_id, id) ON DELETE CASCADE
);
CREATE INDEX incident_search_dirty_idx ON incident_search_dirty (org_id, marked_at);
ALTER TABLE incident_search_dirty ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON incident_search_dirty
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- Marking runs as the table owner so that it works from any write path, and writes only the row's own org and id.
CREATE FUNCTION mark_incident_search_dirty() RETURNS trigger
  LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE inc uuid;
BEGIN
  IF TG_TABLE_NAME = 'incident' THEN inc := NEW.id; ELSE inc := NEW.incident_id; END IF;
  INSERT INTO incident_search_dirty (org_id, incident_id) VALUES (NEW.org_id, inc)
  ON CONFLICT (org_id, incident_id) DO UPDATE SET marked_at = now();
  RETURN NULL;
END $$;

CREATE TRIGGER incident_search_mark AFTER INSERT OR UPDATE OF title, resolution_note, state ON incident
  FOR EACH ROW EXECUTE FUNCTION mark_incident_search_dirty();
CREATE TRIGGER incident_event_search_mark AFTER INSERT ON incident_event
  FOR EACH ROW WHEN (NEW.kind = 'note') EXECUTE FUNCTION mark_incident_search_dirty();
CREATE TRIGGER incident_review_search_mark AFTER INSERT OR UPDATE OF body ON incident_review
  FOR EACH ROW EXECUTE FUNCTION mark_incident_search_dirty();

-- Everything that exists now is indexed on first use.
INSERT INTO incident_search_dirty (org_id, incident_id) SELECT org_id, id FROM incident ON CONFLICT DO NOTHING;
