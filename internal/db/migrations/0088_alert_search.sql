CREATE TRIGGER alert_search_mark AFTER INSERT ON alert
  FOR EACH ROW WHEN (NEW.incident_id IS NOT NULL AND NEW.summary IS NOT NULL)
  EXECUTE FUNCTION mark_incident_search_dirty();

-- Rebuild vectors that may contain fragments of credentials clipped before redaction.
INSERT INTO incident_search_dirty (org_id, incident_id)
  SELECT org_id, incident_id FROM incident_search ON CONFLICT DO NOTHING;
DELETE FROM incident_search;
