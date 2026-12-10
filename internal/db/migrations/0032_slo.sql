-- Service level objectives on a check: a target success rate over a rolling window, with
-- burn-rate alerts. The numbers are computed from stored check results (raw, 1-minute and
-- hourly tiers); only the objective and the current alert state live here.
CREATE TABLE slo (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  check_id    uuid NOT NULL,
  name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 120),
  target      numeric(7,4) NOT NULL CHECK (target >= 90 AND target < 100),
  window_days int NOT NULL CHECK (window_days IN (7, 14, 28, 30)),
  enabled     boolean NOT NULL DEFAULT true,
  -- 'ok', 'slow' or 'fast': the burn alert currently raised for this objective.
  state       text NOT NULL DEFAULT 'ok' CHECK (state IN ('ok', 'slow', 'fast')),
  created_by  uuid,
  created_at  timestamptz NOT NULL DEFAULT now(),
  UNIQUE (org_id, name),
  FOREIGN KEY (org_id, check_id) REFERENCES check_def (org_id, id) ON DELETE CASCADE
);
CREATE INDEX slo_check_idx ON slo (org_id, check_id);
ALTER TABLE slo ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON slo
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());
