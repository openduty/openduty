# Change events

"What changed?" is the first question in most incidents. Post your deploys, config changes and feature-flag
flips to OpenDuty and they appear where you look: on the incident, and on one page of their own. A change is
**context, not an alert**: it never pages anyone and never opens an incident.

## Post a change

Use a service's ingest token (the same one alerts use) as a bearer token:

```sh
curl -X POST https://duty.example.com/api/v1/changes \
  -H "Authorization: Bearer $OPENDUTY_SERVICE_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"title":"Deploy web v41","kind":"deploy","url":"https://ci.example.com/runs/41","actor":"dana","external_id":"run-41"}'
```

| Field | | |
|---|---|---|
| `title` | required | one line, at most 200 characters |
| `kind` | optional | `deploy` (default), `config`, `flag` or `other` |
| `url` | optional | an http(s) link, at most 500 characters: the run, the commit, the flag |
| `actor` | optional | who or what made the change, at most 100 characters |
| `time` | optional | when it happened, RFC 3339. Default: now. Not more than 30 days ago, and not in the future (5 minutes of clock skew allowed) |
| `external_id` | optional | your own id for it, such as a CI run id. A retried post with the same id on the same service is recorded once: the answer is `200` with `"duplicate": true` and the original `id` |

A new change answers `201` with its `id`. The token decides the service, so a token can only record changes
for its own service. Wrong or missing tokens get `401`; a bad field gets `400` with the reason.

In GitHub Actions, after the deploy step:

```yaml
- name: Tell OpenDuty
  if: success()
  run: |
    curl -fsS -X POST "$OPENDUTY_URL/api/v1/changes" \
      -H "Authorization: Bearer ${{ secrets.OPENDUTY_SERVICE_TOKEN }}" \
      -H "Content-Type: application/json" \
      -d "{\"title\":\"Deploy ${{ github.event.repository.name }} ${{ github.sha }}\",\"url\":\"${{ github.server_url }}/${{ github.repository }}/actions/runs/${{ github.run_id }}\",\"actor\":\"${{ github.actor }}\",\"external_id\":\"${{ github.run_id }}-${{ github.run_attempt }}\"}"
```

## Add or delete one by hand

People with the manage role can record a change from the web app (**Changes → Add change**) or the API, for
something no pipeline posts, such as a rollback done at a console:

```sh
curl -X POST https://duty.example.com/api/v1/changes/manual \
  -H "Authorization: Bearer $OPENDUTY_API_TOKEN" -H "Content-Type: application/json" \
  -d '{"service_id":"<service id>","title":"Rolled back checkout to v41","kind":"config"}'
```

The fields are those above plus `service_id`. `actor` defaults to the member who added it. A service that is
[archived](archiving-services.md) refuses new changes with `409`, whichever way they arrive.
To remove a wrong one: the delete button on the Changes page, or `DELETE /api/v1/changes/<id>`. Both are
audit-logged (`change.add`, `change.delete`) and refused without the manage role.

## How long they are kept

Changes are deleted **90 days after the time they say they happened**, once a day, by the same maintenance timer
that tidies check results. Change it per organization on the Changes page, or with
`PATCH /api/v1/org/retention` and `{"change_retention_days": 30}` (1 to 3650; `GET` shows the current values;
the call is audit-logged as `retention.change`). It also accepts `evidence_retention_days`, which
sets how long collected incident evidence is kept. A shorter setting takes effect at the next daily run and
deletes what is already older than it.

## Where they show

- **On an incident's timeline**, when it opens: up to the three latest changes to the same service in the
  two hours before, as "Deploy: Deploy web v41 · 4 min before".
- **In the incident's "Changes around this incident" card**: every change to its service from two hours
  before it opened until it closed (up to 20), including changes made *during* it, such as a rollback.
- **On the Changes page**, newest first, filterable by service.
- **Through the API**: `GET /api/v1/changes?service=<id>&limit=50` (any member of the organization), and a
  `changes` list on `GET /api/v1/incidents/{id}`.

## What it does not claim

- It states **order, not cause**. "4 minutes before" means the change was posted for that time, not that it
  broke anything.
- Only changes posted **for the same service** are shown. A deploy of a dependency is not linked.
- The time is the sender's. If CI posts late, or sends a wrong `time`, the placement is wrong to match.
- The note on the timeline is written **once, when the incident opens**. A change posted a minute later shows
  in the card, not on the timeline.
- A change cannot be edited. Delete a wrong one and add it again.
- They are not in the page text of notifications: open the incident to see them.
- Only a service token can post. People cannot add a change by hand in the web app.
