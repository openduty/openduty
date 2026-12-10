-- GitHub App routing: which service a repository's failures page.
CREATE TABLE github_route (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id          uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  installation_id bigint NOT NULL,
  repo_pattern    text NOT NULL CHECK (repo_pattern ~ '^(\*|[A-Za-z0-9_.-]+/(\*|[A-Za-z0-9_.-]+))$'),
  service_id      uuid NOT NULL,
  created_at      timestamptz NOT NULL DEFAULT now(),
  UNIQUE (installation_id, repo_pattern),
  FOREIGN KEY (org_id, service_id) REFERENCES service (org_id, id) ON DELETE CASCADE
);
ALTER TABLE github_route ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON github_route USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id());

-- Pre-tenant lookup for the webhook: most specific match wins
-- (owner/repo, then owner/*, then *). One installation belongs to one org
-- (enforced by the unique index plus the creation check in the API layer).
CREATE FUNCTION resolve_github_route(p_installation bigint, p_repo text)
  RETURNS TABLE (org_id uuid, service_id uuid)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.org_id, r.service_id FROM github_route r
   WHERE r.installation_id = p_installation
     AND (r.repo_pattern = p_repo
          OR r.repo_pattern = split_part(p_repo, '/', 1) || '/*'
          OR r.repo_pattern = '*')
   ORDER BY CASE WHEN r.repo_pattern = p_repo THEN 0 WHEN r.repo_pattern = '*' THEN 2 ELSE 1 END
   LIMIT 1 $$;
REVOKE ALL ON FUNCTION resolve_github_route(bigint, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION resolve_github_route(bigint, text) TO openduty_app;

-- An installation may only ever route into one org: checked pre-tenant so org B
-- cannot claim org A's installation id.
CREATE FUNCTION github_installation_org(p_installation bigint) RETURNS uuid
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT org_id FROM github_route WHERE installation_id = p_installation LIMIT 1 $$;
REVOKE ALL ON FUNCTION github_installation_org(bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION github_installation_org(bigint) TO openduty_app;
