-- A paused external check must not alert on silence the moment it is turned back on: the silence clock
-- starts again from the moment it was resumed.
ALTER TABLE check_def ADD COLUMN resumed_at timestamptz;
