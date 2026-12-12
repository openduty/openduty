-- Mattermost incoming webhooks are a contact method kind.
ALTER TABLE contact_method DROP CONSTRAINT contact_method_kind_check;
ALTER TABLE contact_method ADD CONSTRAINT contact_method_kind_check CHECK (kind IN
  ('push','sms','voice','email','telegram','slack_dm','pushover','ntfy','webhook',
   'discord','teams','gchat','matrix','webpush','mattermost'));
