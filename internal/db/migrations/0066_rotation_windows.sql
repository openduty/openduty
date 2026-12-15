-- Existing layers remain continuous. A blank zone inherits the schedule zone.
ALTER TABLE schedule_layer
 ADD COLUMN windows jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(windows) = 'array'),
 ADD COLUMN timezone text NOT NULL DEFAULT '';
