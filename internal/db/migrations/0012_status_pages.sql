-- Public status pages. Public output is limited by construction: component
-- state is derived from open incidents WITHOUT their titles or evidence, and
-- narrative text comes only from posts a human wrote for the page.
CREATE TABLE status_page (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id     uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  slug       text NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9][a-z0-9-]{1,62}$'),
  title      text NOT NULL,
  published  boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (org_id, id)
);
CREATE TABLE status_page_component (
  org_id       uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  page_id      uuid NOT NULL,
  service_id   uuid NOT NULL,
  display_name text NOT NULL,
  sort_order     int NOT NULL DEFAULT 0,
  PRIMARY KEY (page_id, service_id),
  FOREIGN KEY (org_id, page_id) REFERENCES status_page (org_id, id) ON DELETE CASCADE,
  FOREIGN KEY (org_id, service_id) REFERENCES service (org_id, id) ON DELETE CASCADE
);
CREATE TABLE status_post (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id      uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  page_id     uuid NOT NULL,
  title       text NOT NULL,
  body        text NOT NULL DEFAULT '',
  state       text NOT NULL DEFAULT 'investigating' CHECK (state IN ('investigating','identified','monitoring','resolved')),
  started_at  timestamptz NOT NULL DEFAULT now(),
  resolved_at timestamptz,
  FOREIGN KEY (org_id, page_id) REFERENCES status_page (org_id, id) ON DELETE CASCADE
);
CREATE INDEX status_post_page_idx ON status_post (page_id, started_at DESC);

-- Multi-tenant mode: a hostname maps to one org's status page.
CREATE TABLE custom_domain (
  org_id     uuid NOT NULL REFERENCES org(id) ON DELETE CASCADE,
  hostname   text NOT NULL UNIQUE CHECK (hostname = lower(hostname) AND hostname ~ '^[a-z0-9.-]+$'),
  page_id    uuid NOT NULL,
  cert_state text NOT NULL DEFAULT 'pending' CHECK (cert_state IN ('pending','issued','failed')),
  PRIMARY KEY (hostname),
  FOREIGN KEY (org_id, page_id) REFERENCES status_page (org_id, id) ON DELETE CASCADE
);

DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['status_page','status_page_component','status_post','custom_domain'] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY tenant_isolation ON %I USING (org_id = app_org_id()) WITH CHECK (org_id = app_org_id())', t);
  END LOOP;
END $$;

-- The only public read path. Returns nothing for unpublished pages.
CREATE FUNCTION public_status(p_slug text, p_host text)
  RETURNS TABLE (title text, component text, status text, sort_order int)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH pg AS (
    SELECT sp.id, sp.org_id, sp.title FROM status_page sp
     WHERE sp.published AND (
       (p_slug <> '' AND sp.slug = p_slug)
       OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id)))
     LIMIT 1)
  SELECT pg.title, c.display_name,
         CASE WHEN EXISTS (SELECT 1 FROM incident i WHERE i.service_id = c.service_id AND i.org_id = c.org_id
                             AND i.state IN ('triggered','acknowledged') AND i.urgency = 'high') THEN 'major_outage'
              WHEN EXISTS (SELECT 1 FROM incident i WHERE i.service_id = c.service_id AND i.org_id = c.org_id
                             AND i.state IN ('triggered','acknowledged')) THEN 'degraded'
              ELSE 'operational' END,
         c.sort_order
    FROM pg LEFT JOIN status_page_component c ON c.page_id = pg.id
   ORDER BY c.sort_order, c.display_name $$;

CREATE FUNCTION public_status_posts(p_slug text, p_host text)
  RETURNS TABLE (title text, body text, state text, started_at timestamptz, resolved_at timestamptz)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.title, p.body, p.state, p.started_at, p.resolved_at
    FROM status_post p JOIN status_page sp ON sp.id = p.page_id AND sp.org_id = p.org_id
   WHERE sp.published AND p.started_at > now() - interval '14 days' AND (
       (p_slug <> '' AND sp.slug = p_slug)
       OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id)))
   ORDER BY p.started_at DESC LIMIT 50 $$;
REVOKE ALL ON FUNCTION public_status(text,text), public_status_posts(text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public_status(text,text), public_status_posts(text,text) TO openduty_app;
