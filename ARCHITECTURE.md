# OpenDuty architecture

OpenDuty is [MIT licensed](LICENSE). A self-hosted installation needs Postgres,
`openduty` and `openduty-notify`. The [release workflow](.github/workflows/release.yml)
builds five binaries. Four also have GHCR images.

| Binary | Responsibility | GHCR image |
| --- | --- | --- |
| `openduty` | HTTP API, embedded web app, agent gRPC service, incident engine and timers | Yes |
| `openduty-notify` | Claims queued deliveries and calls notification providers | Yes |
| `openduty-agent` | Enrols with the server, runs checks and reports results | Yes |
| `openduty-relay` | Relays mobile pushes to APNs and FCM | Yes |
| `openduty-probe` | Runs regional website checks | No |

Additional commands under [cmd](cmd) include the Chromium journey runner
(`openduty-browser`), external check plugin runner (`openduty-plugins`),
stdio bridge (`openduty-mcp`) and reference investigator (`openduty-investigator`).

## From alert to page

1. The API resolves the ingest credential to an organization and service.
   The incident engine groups alerts and records state transitions in Postgres.
2. Timer workers claim scheduled work. Escalations use materialized shifts to
   resolve on-call people, then queue deliveries for their notification rules.
3. Notify workers lease due rows, check that the delivery is still needed,
   resolve contact details and call the adapter outside the database transaction.
   The result is recorded against the lease. A timeout after a provider accepts
   a request can produce duplicate deliveries.
4. Acknowledging or resolving an incident stops further paging for it.

Postgres holds durable state and queues. Workers use LISTEN/NOTIFY to wake
up and poll for missed work. The migration owner owns the schema, the app
role runs tenant transactions under row-level security, and a separate claim
role leases work across organizations. Agents and probes have no database
credentials. See [bootstrap.sql](deploy/bootstrap.sql) and [migrations](internal/db/migrations).

## Web and authentication

[web](web) is a Next.js static export embedded in the Go binary under
`/app/`. Build it with `make ui` before compiling the server. The classic
Go HTML interface remains available when the export is absent or
`OPENDUTY_CLASSIC_UI=true`. Public status pages are rendered by the server.

The web app uses a persistent HttpOnly session cookie and a same-origin
request header. API clients can continue to use bearer sessions. See
[authentication](guides/authentication.md) and [installation](guides/install.md).
