# Paging reliability

## Deployed architecture

OpenDuty is [MIT licensed](../LICENSE). The three primary processes share PostgreSQL. Core (`openduty`) runs the API, web and timer roles by default. The dashboard is a Next.js 16 static export embedded in Go under `/app`. Go templates serve public status pages. The delivery worker (`openduty-notify`) polls the notification queue. The check agent (`openduty-agent`) connects to core over gRPC and runs [checks](agents.md), including Docker, UDP, MQTT and ICMP.

The other six Go commands are optional. They support browser journeys (`openduty-browser`), investigations (`openduty-investigator`), MCP (`openduty-mcp`), plugins (`openduty-plugins`), regional probes (`openduty-probe`) and relay delivery (`openduty-relay`).

## Upgrade and size the database

Follow the [upgrade procedure](backup-restore-upgrade.md). Apply migrations 0064 and 0065 with the owner role before starting the new workers. Allow time for index creation on the timer and notification queues. A standalone watchdog skips migration and bootstrap so it can start during a database outage.

Budget connections across **all replicas**. Add the following ceilings for each process, then leave headroom for administration, migrations and monitoring.

- Every core process has an application pool. Each process serving HTTP adds `OPENDUTY_PING_DB_CONNS` (default 4).
- Each timer process adds a claim pool and `OPENDUTY_TIMER_DB_CONNS` (default 8, or timer concurrency plus two). Allow at least one more connection than timer slots for renewals and maintenance.
- Each notify process has application and claim pools of its own. Count each configured LISTEN session separately.
- Set `pool_max_conns` in the application and claim URLs to bound their ordinary pools. The two reserved pools override that setting. For example, a combined core with application and claim limits of 12 and 4 can use 12 + 4 + 8 + 4 = 28 connections before listeners. Multiply by replica count, including rolling upgrade overlap.

Separate pools isolate local contention. Postgres and any upstream connection proxy still need enough capacity. Agent result batches can use up to half the application pool size concurrently (minimum one batch). Excess streams receive ResourceExhausted before acknowledgement so buffered results can be replayed.

## Leases and delivery

`OPENDUTY_TIMER_CONCURRENCY` defaults to 6 and `OPENDUTY_NOTIFY_CONCURRENCY` to 8. Both accept 2 through 256. Each process dedicates one third of slots, rounded down with a minimum of one, to background work. The rest serve incident notifications or escalation, acknowledgement expiry and maintenance or dependency releases. The two groups claim work independently. Increase total concurrency if background work falls behind.

A worker leases only enough rows to fill available slots. Slow handlers such as enrichment renew their timer lease. Provider delivery remains at least once within the retry limit. If a worker exits after sending, the provider may already have accepted the page. Alert on `openduty_notification_stranded` above zero and check provider records before manually retrying an expired final attempt.

## Heartbeat writes

`OPENDUTY_PING_TIMEOUT` defaults to 5s. A deadline failure returns HTTP 503 with Retry-After. A write taking at least `OPENDUTY_PING_SLOW_AFTER` (default 2s) attempts to set a shared 30s pressure signal. While `openduty_ping_overloaded` is 1, expiry and overrun timers defer decisions in 10s increments. Investigate sustained pressure because real missed-job alerts can also be delayed. Recording pressure is best effort when Postgres is unreachable.

## Request limits

Use the same signing secret and positive integer limits on all replicas. PostgreSQL shares one-minute counters across instances. Exceeding either dimension returns 429 with Retry-After. Split batches larger than the configured allowance.

| Setting | Default | Counts |
|---|---:|---|
| `OPENDUTY_LOGIN_CLIENT_PER_MINUTE` | 120 | Password attempts per client IP across both interfaces |
| `OPENDUTY_LOGIN_ACCOUNT_PER_MINUTE` | 10 | Password attempts per normalized email |
| `OPENDUTY_INGEST_ORG_PER_MINUTE` | 30000 | Event intake per organization |
| `OPENDUTY_INGEST_SERVICE_PER_MINUTE` | 6000 | Event intake per service |

Only enable `OPENDUTY_TRUST_PROXY_HEADERS=true` behind a trusted proxy that overwrites forwarded addresses. Native alerts, Events v2, mapped requests and OTLP exports cost one each. Alertmanager costs one per alert. Acknowledgements and recoveries have separate allowances of one quarter of each intake limit, minimum one. Mixed Alertmanager batches use the normal allowance. These limits protect database writes. Use ingress controls for network and parsing load.

## Watchdog

Run `openduty --role=watchdog` on a separate host with `OPENDUTY_DATABASE_URL`, delivery adapter credentials and a fallback service for each designated organization. Set `OPENDUTY_WATCHDOG_ORG_IDS` to a comma-separated list of UUIDs. The singular `OPENDUTY_WATCHDOG_ORG_ID` still works. Each organization monitors the installation-wide pipeline and receives alarms through its own fallback contacts.

For recovery after a restart during an outage, set `OPENDUTY_WATCHDOG_SNAPSHOT_DIR` to a private persistent directory and supply a stable `OPENDUTY_SIGNING_SECRET`. Without a directory, contacts survive only in memory. Start once while the database is healthy. Confirm a sealed file exists for each organization and monitor logs for write errors. The watchdog periodically refreshes immediate contact methods from the first reachable user or schedule, skipping automation and coverage gaps. A snapshot can lag a shift change. Key rotation invalidates existing files. Expired, corrupt and wrong-organization snapshots are rejected. `OPENDUTY_WATCHDOG_MAX_AGE` defaults to 1h.

Set `OPENDUTY_WATCHDOG_HEALTH_LISTEN=127.0.0.1:8091` for standalone readiness at `/healthz`. An active alarm or missing usable contacts returns 503. Monitor readiness independently so the process can keep trying to send during outages. Configure `OPENDUTY_SELF_HEARTBEAT_URL` on the timer role with an external monitor. Calls stop when pipeline checks fail or gauges cannot be read.

## Agent transport

Agents use TLS by default. Terminate TLS at an HTTP/2 proxy with a private plaintext connection to core, or set both `OPENDUTY_GRPC_TLS_CERT` and `OPENDUTY_GRPC_TLS_KEY` to PEM file paths on core for direct TLS 1.2 or newer. A partial pair fails startup. Leave both unset only on a protected listener. Server keepalive defaults to 2m (`OPENDUTY_GRPC_KEEPALIVE`) with a 20s timeout. Client pings require an active stream and default to a 5m minimum interval (`OPENDUTY_GRPC_MIN_PING`).

The [agent](agents.md) uses selected libp2p packages. The root libp2p import is in probe tests. To reassess the build footprint after dependency changes, compare `go list -deps ./cmd/...` with `go list -deps -test ./internal/probe`. The current production graph excludes Pion, quic-go, Fx and Zap.
