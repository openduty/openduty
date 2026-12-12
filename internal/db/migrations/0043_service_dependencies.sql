-- Service dependencies. A service can name upstream services it depends on. While an upstream service has an
-- active incident, a failure of the dependent service is recorded but not paged (it is "held", like planned
-- maintenance), because the people who own the upstream are already being paged for the cause. The hold ends when
-- the upstream recovers (if the dependent service is still failing it is paged then) or after a maximum hold time.

CREATE TABLE service_dependency (
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  service_id  uuid NOT NULL,   -- the dependent service
  upstream_id uuid NOT NULL,   -- what it depends on
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (service_id, upstream_id),
  CHECK (service_id <> upstream_id),
  -- Both ends must be services of this organization: a reference across organizations cannot exist.
  FOREIGN KEY (org_id, service_id)  REFERENCES service (org_id, id) ON DELETE CASCADE,
  FOREIGN KEY (org_id, upstream_id) REFERENCES service (org_id, id) ON DELETE CASCADE
);
CREATE INDEX service_dependency_upstream_idx ON service_dependency (upstream_id);
ALTER TABLE service_dependency ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON service_dependency
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- How long a failure of this service is held back while an upstream service has an incident.
ALTER TABLE service ADD COLUMN hold_max_seconds integer NOT NULL DEFAULT 1800
  CHECK (hold_max_seconds BETWEEN 60 AND 86400);

-- Why an incident in the held state ('maintenance') is held, and when the hold ends at the latest.
-- Rows held before this column existed were held for maintenance.
ALTER TABLE incident ADD COLUMN held_by text CHECK (held_by IN ('maintenance','upstream'));
ALTER TABLE incident ADD COLUMN held_until timestamptz;
UPDATE incident SET held_by = 'maintenance' WHERE state = 'maintenance';
