-- Chat channels that need only a webhook URL or a room id.
ALTER TABLE contact_method DROP CONSTRAINT contact_method_kind_check;
ALTER TABLE contact_method ADD CONSTRAINT contact_method_kind_check CHECK (kind IN
  ('push','sms','voice','email','telegram','slack_dm','pushover','ntfy','webhook',
   'discord','teams','gchat','matrix'));
