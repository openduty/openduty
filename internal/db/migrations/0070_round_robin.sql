ALTER TABLE escalation_step
 ADD COLUMN routing text NOT NULL DEFAULT 'all'
 CHECK (routing='all' OR (routing='round_robin' AND target_kind <> 'agent')),
 ADD COLUMN assignment_count bigint NOT NULL DEFAULT 0;
