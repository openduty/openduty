ALTER TABLE alert_rule ADD COLUMN group_window_seconds integer NOT NULL DEFAULT 0
  CHECK (group_window_seconds BETWEEN 0 AND 604800 AND
         (group_window_seconds = 0 OR (action = 'apply' AND jsonb_array_length(group_by_json) > 0)));
