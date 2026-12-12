# Service dependencies: do not page everyone for one outage

When a shared service fails (a database, an auth provider, a message bus), every service that depends on it fails
too. The team that owns the shared service needs a page. The five teams whose apps are down because of it mostly
need to know, not to be woken up. They do need a page if their service is still down after the shared one recovers.

A service can therefore name the services it **depends on**. While one of those has an incident that someone is
being paged for, a new failure of the dependent service is **recorded but not paged**.

## Set it up

In the UI: **Services → Edit** on the dependent service, then tick what it depends on and set the longest hold.

Over the API (see the [agent playbook](agent-playbook.md) for authentication):

```sh
curl -X PATCH "$OD/api/v1/services/$SERVICE_ID" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"depends_on": ["<upstream service id>", "<another>"], "hold_max_seconds": 1800}'
```

- `depends_on` replaces the whole list; `[]` clears it. Leaving the field out changes nothing.
- It must be services of your own organization. A service cannot depend on itself, and a change that would make a
  cycle (A depends on B, B depends on A, directly or through others) is refused with `409`. At most 20 upstreams.
- `hold_max_seconds` is the longest a failure is held, from 60 (one minute) to 86400 (one day). The default is 1800.
- The change is audit-logged as `service.dependencies_change`. `GET /api/v1/services` shows `depends_on` and
  `hold_max_seconds`.

Dependencies count through other services: if C depends on B and B depends on A, an outage at A holds failures of C.

## What happens

1. The shared service (the upstream) fails and pages its owners as usual.
2. A dependent service then fails. Its incident is opened in the **held** state: it is deduplicated like any other
   incident (the same alert joins it, a resolve closes it) and visible in the incident list, but nobody is notified and
   no escalation starts. Its timeline says which upstream service it is waiting for and until when.
3. Alerts from services that do not depend on the failing one page normally.
4. When the upstream recovers, each held failure is checked again after a short grace period (two minutes), because
   most dependent services recover by themselves. One that is still open is **paged once**, from the start of its
   escalation policy, and its timeline shows `Hold ended, still open: escalating`. One that has already recovered
   stays resolved and never paged anyone.
5. If the upstream is still failing when the maximum hold time runs out, the failure is paged anyway, so a long
   outage can never hide a problem forever.

A failure that is held for an upstream that is itself waiting on another upstream keeps waiting, so a chain of
dependent services is paged one level at a time, after the level above it has been dealt with, not all at once.

## Limits to know about

- It applies to incidents that **open** while the upstream is down. An incident already open and paged is not changed
  when an upstream fails later.
- Only an upstream incident that is **triggered or acknowledged** counts. An upstream incident that is held for planned
  maintenance does not: nobody is being paged for it, so the dependent service is paged normally.
- OpenDuty cannot tell whether a dependent service is failing because of the upstream or for its own reasons: every
  new failure of it is held. The maximum hold time is the safety net; keep it as short as you can bear.
- If a held incident's planned-maintenance window ends while an upstream is still down, it keeps being held for the
  upstream rather than paging then.
- A held failure does not turn a status page component red by itself: the current status looks only at triggered and
  acknowledged incidents. It does once the failure is paged. (The 90-day history bar was not checked for held incidents.)
