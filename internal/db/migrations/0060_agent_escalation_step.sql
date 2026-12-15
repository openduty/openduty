-- An escalation step may target an automation agent: it hands the incident to the investigator hook and never pages
-- anyone. The API requires the last step of a policy to be a person or a schedule, so a person is always reached.
ALTER TABLE escalation_step DROP CONSTRAINT escalation_step_target_kind_check;
ALTER TABLE escalation_step ADD CONSTRAINT escalation_step_target_kind_check CHECK (target_kind IN ('schedule','user','agent'));
