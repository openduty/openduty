# OpenDuty

[![CI](https://github.com/openduty/openduty/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/openduty/openduty/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/openduty/openduty)](https://github.com/openduty/openduty/releases)
[![License: MIT](https://img.shields.io/github/license/openduty/openduty)](LICENSE)
[![Go version](https://img.shields.io/github/go-mod/go-version/openduty/openduty)](go.mod)
[![Wiki](https://img.shields.io/badge/docs-wiki-blue)](https://github.com/openduty/openduty/wiki)
[![Issues](https://img.shields.io/github/issues/openduty/openduty)](https://github.com/openduty/openduty/issues)

Self-hosted on-call and incident paging. Postgres is the only datastore and the
only bus. Three binaries: `openduty` (API, UI, timers), `openduty-notify`
(delivery) and `openduty-agent` (distributed checks; see [guides/agents.md](guides/agents.md); installable as a `.deb`, `.rpm` or Homebrew formula, see [guides/install.md](guides/install.md)).

## Try it

For a local trial without a checkout, download [compose.release.yaml](compose.release.yaml)
into an empty directory. It pulls the published OpenDuty images from GHCR and
initializes Postgres on first boot. The repository copy defaults to `v0.0.1`,
which predates RSS, webhook and Slack subscriptions and component filters.

```sh
OPENDUTY_ADMIN_EMAIL=you@example.com OPENDUTY_ADMIN_PASSWORD='choose-a-long-password' \
  docker compose -f compose.release.yaml up -d --wait
```

Sign in at <http://localhost:8080/>. See the [install guide](guides/install.md#standalone-compose)
for ports, credentials, optional services and shutdown.

To try the current source from a checkout instead, run

```sh
OPENDUTY_ADMIN_EMAIL=you@example.com OPENDUTY_ADMIN_PASSWORD='choose-one' docker compose up --build
open http://localhost:8080/
```

Create an escalation policy and a service with the REST API (see
`internal/api/rest.go`), then send an event:

```sh
curl -XPOST localhost:8080/v2/enqueue -d '{"routing_key":"<ingest token>","event_action":"trigger",
  "payload":{"summary":"disk full","source":"db1","severity":"critical"}}'
```

Ingest also accepts native alerts (`POST /api/v1/alerts`), Alertmanager webhooks
(`POST /api/v1/alertmanager`), GitHub Actions failures (`POST /webhooks/github`) and
heartbeat pings (`GET /ping/<token>`; see [guides/heartbeats.md](guides/heartbeats.md)).

## Running more than one replica (Tier 3)

Everything stateful is in Postgres, so the processes are replaceable. Run N
`openduty` replicas with the `api,web` roles behind any load balancer, two or
more with the `timer` role, any number of `openduty-notify` workers, and agents
that dial the load balancer. Sessions, timers, notifications and agent session
tokens all live in the database, so any replica serves any request.

| Failure | What happens | Verified by |
|---|---|---|
| An api/web replica dies | The load balancer routes around it; sessions are valid on every other replica | `TestHAReplicasDedupConcurrentTriggersAndSurviveReplicaLoss` |
| The same alert reaches several replicas at once | One incident (a partial unique index, not application locking) | same test, 30 concurrent triggers across 3 replicas |
| Several timer and notify workers race | Each timer fires and each notification is sent once | `TestHACompetingTimerAndNotifyWorkersFireEachThingExactlyOnce`, `TestEachTimerClaimedExactlyOnceAcrossConcurrentWorkers`, `TestEachNotificationClaimedOnceAcrossWorkers` |
| A worker is killed mid-handler | Its lease expires, another worker takes over, the page is still sent once | `TestChaosKillWorkerMidHandlerPageStillSentExactlyOnce`, `TestLeaseExpiryAllowsReclaimAndStaleWorkerCannotCommit` |
| A poison timer | Stops at max attempts and is surfaced, not retried forever | `TestPoisonTimerStopsAtMaxAttemptsAndIsSurfaced` |
| The replica an agent is connected to dies | The agent reconnects through the load balancer within seconds; no incident, no operator action | `TestAgentReconnectsTransparentlyWhenItsCoreReplicaDies` |
| An agent loses core, or comes back with a wrong clock and stale results | It keeps checking from its cached assignments and buffers; on return, buffered results are history, never a live page | `TestSkewedAgentClockWithStaleFailureBufferDoesNotPageButFreshFailureDoes`, `TestBufferOverflowDropsOldestAndReportsAnExplicitGap` |
| Timers and notifications stall | The watchdog alarms directly (bypassing the stalled path) | `TestStalledQueueAlarmsDirectlyOnceThenRenotifiesAndRecovers` |
| The database is unreachable | Nothing can be paged by core. The watchdog can still alarm from its last snapshot, and the self-heartbeat lets an outside service notice silence | `TestDatabaseDownStillAlarmsFromSnapshot` |

What is **not** claimed or tested: Postgres failover itself (it is your
database; use streaming replication and a failover tool, and note core simply
resumes when the database is reachable again), multi-machine network
partitions, and TLS termination on the load balancer. Delivery to providers is
at-least-once: a crash after a provider accepts a message but before the
database records it can send that one page twice, never zero times.

## Guides

The [wiki](https://github.com/openduty/openduty/wiki) is the map; these are the detail.

- [Migrating from Grafana OnCall](guides/migrate-grafana-oncall.md)
- [Migrating from Opsgenie](guides/migrate-opsgenie.md)
- [Using OpenSRE alongside OpenDuty](guides/opensre.md)
- [Root-cause drafts (optional, AI)](guides/root-cause-drafts.md)
- [Install, releases and verifying signatures](guides/install.md)
- [Regional probes for one-off checks](guides/probe.md)
- [Notification channels and the delivery webhook](guides/integrations.md)
- [Alert rules: drop, route, re-prioritise and group alerts](guides/alert-rules.md)
- [Runbook links and post-incident reviews](guides/runbooks-and-reviews.md)
- [Analytics: response times, alert volume and on-call load](guides/analytics.md)
- [On-call: overrides, shift swaps, calendar feed and shift reminders](guides/oncall.md)
- [Status page subscribers: RSS, email, SMS, Slack and webhooks](guides/status-subscribers.md)
- [Private status pages: readable only by signed-in members of your organization](guides/private-status-pages.md)
- [Weekly reliability report: where pages came from, what repeats, which budgets burn; emailed weekly, no AI](guides/weekly-reliability-report.md)
- [Possibly related incidents: suggestions a person confirms, linking and merging by a person, never automatic](guides/related-incidents.md)
- [Seen before: similar past incidents and search, with what fixed them](guides/similar-incidents.md)
- [OpenDuty as an MCP server: read and act on incidents from an editor or coding agent](guides/mcp.md)
- [Install an agent and manage services, escalation policies and HTTP checks with Terraform](guides/terraform.md)
- [A change stream for agents: server-sent events with a resume cursor](guides/event-stream.md)
- [A first-responder investigator: evidence from metrics, Kubernetes, logs and deploys, read-only](guides/investigator.md)
- [Automation agents: scoped, audited tokens for software that reads OpenDuty or acts on incidents](guides/automation-agents.md)
- [Latency baseline preview: what a learned latency range would have flagged, next to a fixed limit (no alerts)](guides/latency-baseline-preview.md)
- [Plugin runner: run the Nagios plugins you already have and report them as external checks](guides/plugin-runner.md)
- [Browser journeys: drive a real browser through checkout, see the failed step and a screenshot](guides/browser-journeys.md)
- [Slack incident channels: a room per qualifying incident, resolution posted back](guides/slack-incident-channels.md)
- [Authentication: two-factor and single sign-on](guides/authentication.md)
- [SLOs: error budgets and burn-rate alerts](guides/slos.md)
- [Service dependencies: hold downstream pages during an upstream outage](guides/dependencies.md)
- [Archiving a service: hide it and stop its alerts, keep its history](guides/archiving-services.md)
- [Multi-step HTTP journeys: log in, then check what needs the login](guides/journeys.md)
- [Check agents](guides/agents.md) and [how many checks one instance handles](guides/check-capacity.md)
- [Custom agents: your own check types, declared by an agent you write in any language](guides/custom-agents.md)
- [Web Push, the installable web app, and the mobile app contract](guides/push-and-mobile.md)
- [Slack chat-ops: acknowledge and resolve from Slack](guides/slack-chatops.md)
- [Telegram buttons: acknowledge and resolve as the member who pressed](guides/telegram-chatops.md)
- [Change events: show deploys next to incidents](guides/changes.md)
- [Hosted locations: shared agents that check your public sites](guides/hosted-locations.md)
- [External checks: let any script or job report its own result](guides/external-checks.md)
- [Building plugins: the full reference, recipes in six languages and platforms, testing and security](guides/building-plugins.md)
- [Agent playbook: instructions for AI agents that configure OpenDuty or build plugins](guides/agent-playbook.md) and [llms.txt](llms.txt)
- [SMS, voice and LLM explanations](guides/notifications.md)

## Develop

```sh
make test      # unit tests
make itest     # integration tests; needs OPENDUTY_TEST_{OWNER,APP,CLAIM}_URL
```

Architecture rules (which package may import which, and no telemetry
dependencies) are enforced by `internal/archtest`.

## License

MIT. See [LICENSE](LICENSE).
