# OpenDuty

Self-hosted on-call and incident paging. Postgres is the only datastore and the
only bus. Three binaries: `openduty` (API, UI, timers), `openduty-notify`
(delivery) and `openduty-agent` (distributed checks; see [guides/agents.md](guides/agents.md)).

## Try it

```sh
OPENDUTY_ADMIN_EMAIL=you@example.com OPENDUTY_ADMIN_PASSWORD='choose-one' docker compose up --build
open http://localhost:8080/login
```

Create an escalation policy and a service with the REST API (see
`internal/api/rest.go`), then send an event:

```sh
curl -XPOST localhost:8080/v2/enqueue -d '{"routing_key":"<ingest token>","event_action":"trigger",
  "payload":{"summary":"disk full","source":"db1","severity":"critical"}}'
```

Ingest also accepts native alerts (`POST /api/v1/alerts`), Alertmanager webhooks
(`POST /api/v1/alertmanager`), GitHub Actions failures (`POST /webhooks/github`) and
heartbeat pings (`GET /ping/<token>`).

## Guides

- [Migrating from Grafana OnCall](guides/migrate-grafana-oncall.md)
- [Migrating from Opsgenie](guides/migrate-opsgenie.md)
- [Using OpenSRE alongside OpenDuty](guides/opensre.md)

## Develop

```sh
make test      # unit tests
make itest     # integration tests; needs OPENDUTY_TEST_{OWNER,APP,CLAIM}_URL
```

Architecture rules (which package may import which, and no telemetry
dependencies) are enforced by `internal/archtest`.
