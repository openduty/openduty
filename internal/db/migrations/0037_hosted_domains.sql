-- Domains an organization has shown it controls, by publishing a TXT record we gave it. A check may run from a
-- hosted location only against a verified domain (or a name under one), so the shared agents cannot be pointed
-- at someone else's site.
CREATE TABLE hosted_domain (
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  domain      text NOT NULL CHECK (length(domain) BETWEEN 3 AND 253 AND domain = lower(domain)),
  token       text NOT NULL CHECK (token ~ '^[0-9a-f]{32}$'),
  verified_at timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, domain)
);
ALTER TABLE hosted_domain ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON hosted_domain
  USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());
