# Archiving a service

A service that has had any incident or alert cannot be deleted, because that history is kept. A service nobody uses
any more would stay in every list and picker forever, so it can be **archived** instead.

## What archiving does

- It is hidden from the services list and from every picker (new checks, heartbeats, status page components,
  maintenance windows and so on). **Show archived** on the Services page, or `GET /api/v1/services?archived=include`
  (or `=only`), brings it back into view; each service carries `archived` and `archived_at`.
- It takes **no new alerts**, from any source: the alert APIs, Events v2, Alertmanager and inbound webhooks answer
  `409` with a message saying the service is archived. Nothing is recorded and nobody is paged. The same goes for an
  alert that an alert rule routes to an archived service. (There is no fallback target: send to another service, or
  unarchive.)
- Its **checks and heartbeats are paused**. OpenDuty remembers which ones archiving paused; **unarchiving resumes
  exactly those**, and a check somebody had paused by hand stays paused. A resumed heartbeat starts a fresh period, so
  the time spent archived is never reported as a missed ping.
- New checks and heartbeats cannot be added to an archived service, and a paused check on it cannot be switched on.
- **History is untouched.** Incidents, alerts, timelines, analytics and the audit log still show the service by name.

## Archive and unarchive

UI: **Services → Archive** (and **Unarchive** under *Show archived*). API:

```sh
curl -X PATCH "$OD/api/v1/services/$SERVICE_ID" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"archived": true}'     # false brings it back
```

Both need the manage role and are audit-logged as `service.archive` and `service.unarchive`.

Archiving is refused (`409`) when:

- the service has an **open incident** (triggered, acknowledged or held): someone is being paged for it, so resolve it
  first; or
- it is the organization's **fallback service**.

## Limits to know about

- Status page components that point at an archived service stay as they were; remove them from the page yourself if you
  do not want them shown.
- Deleting is still only possible for a service with no history and no dependents; an archived service with history
  cannot be deleted.
- A service that others depend on ([service dependencies](dependencies.md)) can be archived; it simply has no incidents
  to hold anyone for.
