-- A person hands part of their own on-call time to a colleague. Nothing changes until the
-- colleague accepts, and only then is an override written.
CREATE TABLE swap_request (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  schedule_id uuid NOT NULL,
  from_user   uuid NOT NULL REFERENCES app_user(id),
  to_user     uuid NOT NULL REFERENCES app_user(id),
  starts_at   timestamptz NOT NULL,
  ends_at     timestamptz NOT NULL,
  note        text NOT NULL DEFAULT '' CHECK (length(note) <= 200),
  state       text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','accepted','declined','cancelled')),
  created_at  timestamptz NOT NULL DEFAULT now(),
  decided_at  timestamptz,
  CHECK (ends_at > starts_at),
  CHECK (from_user <> to_user),
  FOREIGN KEY (org_id, schedule_id) REFERENCES schedule (org_id, id) ON DELETE CASCADE
);
CREATE INDEX swap_request_to_idx   ON swap_request (org_id, to_user, state);
CREATE INDEX swap_request_from_idx ON swap_request (org_id, from_user, state);
ALTER TABLE swap_request ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON swap_request
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- Reminders, the calendar feed and the on-call page all look up upcoming shifts across schedules.
CREATE INDEX shift_org_start_idx ON shift (org_id, starts_at_utc);
