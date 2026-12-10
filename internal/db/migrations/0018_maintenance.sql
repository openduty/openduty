-- Planned maintenance windows. An alert that arrives inside a window opens an
-- incident in the new state 'held' (state 'maintenance'): recorded, deduplicated
-- and visible, but not paged. When the window ends, anything still open is
-- promoted to a normal incident and escalates.

ALTER TABLE incident DROP CONSTRAINT incident_state_check;
ALTER TABLE incident ADD CONSTRAINT incident_state_check CHECK (state IN ('triggered','acknowledged','resolved','suppressed','maintenance'));

-- A held incident is open: repeats of the same alert join it, and a resolve closes it.
DROP INDEX incident_open_fp_idx;
CREATE UNIQUE INDEX incident_open_fp_idx ON incident (org_id, fingerprint)
  WHERE state IN ('triggered','acknowledged','maintenance');

CREATE TABLE maintenance_window (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id       uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  service_id   uuid,                      -- NULL = every service in the org
  name         text NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
  starts_at    timestamptz NOT NULL,
  ends_at      timestamptz NOT NULL CHECK (ends_at > starts_at),
  recurrence   text NOT NULL DEFAULT 'none' CHECK (recurrence IN ('none','daily','weekly')),
  repeat_until timestamptz,
  timezone     text NOT NULL DEFAULT 'UTC',
  public_note  text NOT NULL DEFAULT '' CHECK (length(public_note) <= 500),  -- the only text a status page may show
  cancelled_at timestamptz,
  created_by   uuid,
  created_at   timestamptz NOT NULL DEFAULT now(),
  FOREIGN KEY (org_id, service_id) REFERENCES service (org_id, id) ON DELETE CASCADE
);
CREATE INDEX maintenance_window_svc_idx ON maintenance_window (org_id, service_id) WHERE cancelled_at IS NULL;
ALTER TABLE maintenance_window ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON maintenance_window
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- Public status pages show which components are under maintenance, and when:
-- component names, times and the author-written public_note, nothing else.
CREATE FUNCTION public_maintenance(p_slug text, p_host text)
  RETURNS TABLE (component text, starts_at timestamptz, ends_at timestamptz, recurrence text, repeat_until timestamptz, timezone text, public_note text)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH pg AS (
    SELECT sp.id, sp.org_id FROM status_page sp
     WHERE sp.published AND (
       (p_slug <> '' AND sp.slug = p_slug)
       OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id)))
     LIMIT 1)
  SELECT c.display_name, w.starts_at, w.ends_at, w.recurrence, w.repeat_until, w.timezone, w.public_note
    FROM pg JOIN status_page_component c ON c.page_id = pg.id
    JOIN maintenance_window w ON w.org_id = pg.org_id AND (w.service_id IS NULL OR w.service_id = c.service_id)
   WHERE w.cancelled_at IS NULL
     AND (w.recurrence <> 'none' AND (w.repeat_until IS NULL OR w.repeat_until > now()) OR w.ends_at > now()) $$;
REVOKE ALL ON FUNCTION public_maintenance(text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public_maintenance(text,text) TO openduty_app;
