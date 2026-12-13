-- A Slack channel per qualifying incident. A service opts in, with the lowest urgency that qualifies;
-- when an incident of that service starts paging, a row is queued here and a timer makes the channel.
-- Everything after that happens on the timer worker, outside the transaction that opened the
-- incident, so Slack being slow, down or misconfigured can never delay a page.
ALTER TABLE service ADD COLUMN incident_room boolean NOT NULL DEFAULT false;
ALTER TABLE service ADD COLUMN incident_room_urgency text NOT NULL DEFAULT 'high' CHECK (incident_room_urgency IN ('high','any'));

CREATE TABLE incident_room (
  org_id             uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  incident_id        uuid NOT NULL,
  state              text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','created','failed','skipped')),
  channel_id         text,
  channel_name       text,
  attempts           int NOT NULL DEFAULT 0,
  last_error         text,
  opened_posted_at   timestamptz,
  resolved_posted_at timestamptz,
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (incident_id),
  FOREIGN KEY (org_id, incident_id) REFERENCES incident (org_id, id) ON DELETE CASCADE
);
ALTER TABLE incident_room ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON incident_room USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- Queue the room when an incident starts paging (including one released from a maintenance or
-- upstream hold), and queue the resolution post when it resolves. It only inserts two small rows
-- and swallows its own errors: a problem here is logged and must never fail the incident's transaction.
CREATE FUNCTION incident_room_sync() RETURNS trigger
  LANGUAGE plpgsql AS $$
BEGIN
  BEGIN
    IF NEW.state IN ('triggered','acknowledged') AND (TG_OP = 'INSERT' OR OLD.state IS DISTINCT FROM NEW.state) THEN
      INSERT INTO incident_room (org_id, incident_id)
        SELECT NEW.org_id, NEW.id FROM service s
         WHERE s.id = NEW.service_id AND s.org_id = NEW.org_id AND s.incident_room
           AND (s.incident_room_urgency = 'any' OR NEW.urgency = 'high')
        ON CONFLICT (incident_id) DO NOTHING;
      IF FOUND THEN
        INSERT INTO timer (org_id, kind, subject_id, dedupe_key, due_at, max_attempts)
          VALUES (NEW.org_id, 'incident_room', NEW.id, 'room:' || NEW.id, now(), 5)
          ON CONFLICT (org_id, dedupe_key) DO NOTHING;
        PERFORM pg_notify('timer_due', '');
      END IF;
    ELSIF NEW.state = 'resolved' AND OLD.state IS DISTINCT FROM NEW.state THEN
      IF EXISTS (SELECT 1 FROM incident_room r WHERE r.incident_id = NEW.id AND r.state IN ('pending','created') AND r.resolved_posted_at IS NULL) THEN
        INSERT INTO timer (org_id, kind, subject_id, dedupe_key, due_at, max_attempts)
          VALUES (NEW.org_id, 'incident_room', NEW.id, 'roomres:' || NEW.id, now(), 5)
          ON CONFLICT (org_id, dedupe_key) DO NOTHING;
        PERFORM pg_notify('timer_due', '');
      END IF;
    END IF;
  EXCEPTION WHEN OTHERS THEN
    RAISE WARNING 'incident room not queued for %: %', NEW.id, SQLERRM;
  END;
  RETURN NULL;
END $$;

CREATE TRIGGER incident_room_sync AFTER INSERT OR UPDATE OF state ON incident
  FOR EACH ROW EXECUTE FUNCTION incident_room_sync();
