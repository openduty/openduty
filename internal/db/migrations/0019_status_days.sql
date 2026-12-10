-- Per-component daily status for the public page's 90-day bars. Like the other
-- public_* functions it returns only component names, UTC days and one of three
-- derived states: never incident titles, evidence or counts.
-- An incident counts from when it started paging: one held for maintenance counts
-- from the moment maintenance ended, and one resolved during maintenance not at all.
CREATE FUNCTION public_status_days(p_slug text, p_host text)
  RETURNS TABLE (component text, day date, status text, sort_order int)
  LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH pg AS (
    SELECT sp.id, sp.org_id FROM status_page sp
     WHERE sp.published AND (
       (p_slug <> '' AND sp.slug = p_slug)
       OR (p_host <> '' AND EXISTS (SELECT 1 FROM custom_domain d WHERE d.hostname = lower(p_host) AND d.page_id = sp.id AND d.org_id = sp.org_id)))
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
REVOKE ALL ON FUNCTION public_status_days(text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public_status_days(text,text) TO openduty_app;
