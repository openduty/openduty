-- Who may read a status page. 'public' (the default) is what every page has been so far;
-- 'members' limits it to signed-in members of the organization.
--
-- A members-only page is invisible to every public read path: the public_* functions return
-- nothing for it, so the slug route, custom domains and the subscribe, confirm and
-- unsubscribe links cannot reach it, and an anonymous visitor learns nothing from them.
-- It has no subscribers (they are external people, not members), which the CHECK keeps true.
ALTER TABLE status_page ADD COLUMN audience text NOT NULL DEFAULT 'public' CHECK (audience IN ('public','members'));
ALTER TABLE status_page ADD CONSTRAINT status_page_members_no_subscribe
  CHECK (audience = 'public' OR (NOT subscribe_email AND NOT subscribe_sms));

-- The public functions take one more argument: a page id, used by the signed-in view of a
-- page. It only resolves inside a tenant transaction and only for that organization's pages
-- (app_org_id()), so it cannot be used to read another tenant's page. Without it the
-- functions behave as before, plus: only pages whose audience is 'public'.
DROP FUNCTION public_status(text,text), public_status_posts(text,text), public_status_days(text,text), public_maintenance(text,text);

CREATE FUNCTION public_status(p_slug text, p_host text, p_page uuid DEFAULT NULL)
  RETURNS TABLE (title text, component text, status text, sort_order int)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH pg AS (
    SELECT sp.id, sp.org_id, sp.title FROM status_page sp
     WHERE CASE WHEN p_page IS NOT NULL THEN sp.id = p_page AND sp.org_id = app_org_id()
           ELSE sp.published AND sp.audience = 'public' AND (
             (p_slug <> '' AND sp.slug = p_slug)
             OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id))) END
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

CREATE FUNCTION public_status_posts(p_slug text, p_host text, p_page uuid DEFAULT NULL)
  RETURNS TABLE (title text, body text, state text, started_at timestamptz, resolved_at timestamptz)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.title, p.body, p.state, p.started_at, p.resolved_at
    FROM status_post p JOIN status_page sp ON sp.id = p.page_id AND sp.org_id = p.org_id
   WHERE p.started_at > now() - interval '14 days' AND
     CASE WHEN p_page IS NOT NULL THEN sp.id = p_page AND sp.org_id = app_org_id()
     ELSE sp.published AND sp.audience = 'public' AND (
       (p_slug <> '' AND sp.slug = p_slug)
       OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id))) END
   ORDER BY p.started_at DESC LIMIT 50 $$;

CREATE FUNCTION public_status_days(p_slug text, p_host text, p_page uuid DEFAULT NULL)
  RETURNS TABLE (component text, day date, status text, sort_order int)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH pg AS (
    SELECT sp.id, sp.org_id FROM status_page sp
     WHERE CASE WHEN p_page IS NOT NULL THEN sp.id = p_page AND sp.org_id = app_org_id()
           ELSE sp.published AND sp.audience = 'public' AND (
             (p_slug <> '' AND sp.slug = p_slug)
             OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id))) END
     LIMIT 1),
  comps AS (
    SELECT c.org_id, c.service_id, c.display_name, c.sort_order FROM pg JOIN status_page_component c ON c.page_id = pg.id),
  inc AS (
    SELECT i.org_id, i.service_id, i.urgency,
           coalesce((SELECT max(e.ts) FROM incident_event e WHERE e.incident_id = i.id AND e.org_id = i.org_id AND e.kind = 'maintenance_ended'), i.triggered_at) AS s,
           coalesce(i.resolved_at, now()) AS e
      FROM incident i
     WHERE i.state IN ('triggered','acknowledged','resolved')
       AND i.triggered_at > now() - interval '91 days'
       AND (NOT EXISTS (SELECT 1 FROM incident_event h WHERE h.incident_id = i.id AND h.org_id = i.org_id AND h.kind = 'held')
            OR EXISTS (SELECT 1 FROM incident_event m WHERE m.incident_id = i.id AND m.org_id = i.org_id AND m.kind = 'maintenance_ended')))
  SELECT c.display_name, d::date,
         CASE WHEN EXISTS (SELECT 1 FROM inc WHERE inc.org_id = c.org_id AND inc.service_id = c.service_id AND inc.urgency = 'high'
                             AND inc.s < d + interval '1 day' AND inc.e >= d) THEN 'major_outage'
              WHEN EXISTS (SELECT 1 FROM inc WHERE inc.org_id = c.org_id AND inc.service_id = c.service_id
                             AND inc.s < d + interval '1 day' AND inc.e >= d) THEN 'degraded'
              ELSE 'operational' END,
         c.sort_order
    FROM comps c
   CROSS JOIN generate_series((now() AT TIME ZONE 'UTC')::date - 89, (now() AT TIME ZONE 'UTC')::date, interval '1 day') AS d
   ORDER BY c.sort_order, c.display_name, d $$;

CREATE FUNCTION public_maintenance(p_slug text, p_host text, p_page uuid DEFAULT NULL)
  RETURNS TABLE (component text, starts_at timestamptz, ends_at timestamptz, recurrence text, repeat_until timestamptz, timezone text, public_note text)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH pg AS (
    SELECT sp.id, sp.org_id FROM status_page sp
     WHERE CASE WHEN p_page IS NOT NULL THEN sp.id = p_page AND sp.org_id = app_org_id()
           ELSE sp.published AND sp.audience = 'public' AND (
             (p_slug <> '' AND sp.slug = p_slug)
             OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id))) END
     LIMIT 1)
  SELECT c.display_name, w.starts_at, w.ends_at, w.recurrence, w.repeat_until, w.timezone, w.public_note
    FROM pg JOIN status_page_component c ON c.page_id = pg.id
    JOIN maintenance_window w ON w.org_id = pg.org_id AND (w.service_id IS NULL OR w.service_id = c.service_id)
   WHERE w.cancelled_at IS NULL
     AND (w.recurrence <> 'none' AND (w.repeat_until IS NULL OR w.repeat_until > now()) OR w.ends_at > now()) $$;

-- Which published members-only page a slug or hostname names: the page and its organization,
-- nothing else. The server then asks for a session and checks membership before it shows anything.
CREATE FUNCTION status_private_target(p_slug text, p_host text)
  RETURNS TABLE (page_id uuid, org_id uuid)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT sp.id, sp.org_id FROM status_page sp
   WHERE sp.published AND sp.audience = 'members' AND (
       (p_slug <> '' AND sp.slug = p_slug)
       OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id)))
   LIMIT 1 $$;

REVOKE ALL ON FUNCTION public_status(text,text,uuid), public_status_posts(text,text,uuid), public_status_days(text,text,uuid),
  public_maintenance(text,text,uuid), status_private_target(text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public_status(text,text,uuid), public_status_posts(text,text,uuid), public_status_days(text,text,uuid),
  public_maintenance(text,text,uuid), status_private_target(text,text) TO openduty_app;
