# Migrating from Opsgenie

`openduty import --source opsgenie` works exactly like the Grafana OnCall
importer: bundle the API responses, dry-run, read the warnings and the 14-day
on-call diff, then apply.

> **Status:** written from the Opsgenie REST API's documented shapes and tested
> against hand-written fixtures, not a live account. Run `--dry-run` first.

## Bundle format

```json
{
  "users":        [ { "id": "..", "username": "ann@example.com", "fullName": "Ann", "timeZone": "Europe/Berlin" } ],
  "schedules":    [ { "id": "..", "name": "Ops", "timezone": "UTC",
                      "rotations": [ { "name": "r1", "type": "weekly", "length": 1, "startDate": "2026-01-05T08:00:00Z",
                                       "participants": [ { "type": "user", "username": "ann@example.com" } ] } ],
                      "timeline":  [ { "user": "ann@example.com", "start": "..", "end": ".." } ] } ],
  "escalations":  [ { "id": "..", "name": "Main", "repeat": { "count": 1 },
                      "rules": [ { "delay": { "timeAmount": 5, "timeUnit": "minutes" },
                                   "recipient": { "type": "user", "username": "ann@example.com" } } ] } ],
  "integrations": [ { "id": "..", "name": "Datadog", "escalation": "<escalation id>" } ]
}
```

Sources: `GET /v2/users`, `GET /v2/schedules/<id>` (rotations),
`GET /v2/schedules/<id>/timeline?interval=14&intervalUnit=days` (copy the
resulting periods into `timeline` as `{user, start, end}`), `GET /v2/escalations`,
and `GET /v2/integrations` (add `escalation`: the escalation it routes to).

## What maps

| Opsgenie | OpenDuty |
|---|---|
| daily / weekly rotation, length 1 | daily / weekly layer (DST-safe wall-clock handoffs) |
| other lengths, hourly rotation | custom layer with a fixed shift length |
| escalation rule delay | step delay |
| user / schedule recipient | user / schedule target |
| integration | service with its own ingest token |

Team recipients, time restrictions and other participant types are not
supported: they produce a warning, and the on-call diff shows any effect.

```sh
openduty import --source opsgenie --file bundle.json --dry-run
OPENDUTY_DATABASE_URL=... openduty import --source opsgenie --file bundle.json --org <org-id> --require-clean-diff
```
