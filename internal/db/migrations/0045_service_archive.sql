-- Archiving a service: hidden from lists and pickers, refuses new alerts, its checks and heartbeats are paused.
-- History (incidents, alerts, audit) is untouched. Unarchiving puts back what archiving paused.
ALTER TABLE service ADD COLUMN archived_at timestamptz;

-- Which checks and heartbeats archiving paused, so unarchiving resumes only those and not ones a person paused.
ALTER TABLE check_def ADD COLUMN paused_by_archive boolean NOT NULL DEFAULT false;
ALTER TABLE heartbeat ADD COLUMN paused_by_archive boolean NOT NULL DEFAULT false;
