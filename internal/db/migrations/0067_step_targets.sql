-- Keep the existing primary target so older policies retain their shape.
ALTER TABLE escalation_step ADD COLUMN additional_targets jsonb NOT NULL DEFAULT '[]'
 CHECK (jsonb_typeof(additional_targets)='array' AND jsonb_array_length(additional_targets)<=31
        AND (target_kind <> 'agent' OR additional_targets='[]'));
