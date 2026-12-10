# How many checks can one OpenDuty handle?

Short answer: the ceiling is Postgres write throughput on `check_result`, and
on a laptop-class Postgres it is far above what almost any team runs. This page
says what was measured, what was not, and how to measure on your own hardware.

## What was measured

`internal/checks/ceiling_test.go` (`TestMeasureIngestCeiling`) drives the real
ingest path (`checks.IngestBatch`: batch de-duplication, assignment check,
skew correction, replay classification, one `unnest` insert, state upsert)
through the app role with row-level security on.

| Setup | Result |
|---|---|
| 8 concurrent agents, 250 checks each, batches of 100 results, all passing | about 17,800 results/s sustained for 10 s |
| Database | PostgreSQL in a Docker container on a developer laptop, default settings, no tuning |

At a 60 s interval that is roughly 1,000,000 checks of ingest headroom, and at
a 10 s interval about 170,000. Treat these as an order-of-magnitude figure.

## What that number does not include

- **Failure storms.** Only failing results (and state transitions) trigger a
  quorum evaluation and possibly an incident. A mass failure costs more per
  result than the all-passing case measured here. It was not measured.
- **A production-shaped database.** Network latency between core and Postgres,
  replication, `synchronous_commit`, and disk all change the number. Measure on
  yours.
- **The gRPC and TLS layers**, and many thousands of concurrent agent streams.
  The test calls the ingest function directly.
- **Reads** (status pages, the UI) competing for the same database.

## Why the design keeps the ceiling high

- Agents send batches, not one row per check. A batch is one transaction.
- Only failures and state changes are evaluated; a steady stream of passing
  results touches one coarse state row, not the incident engine.
- `check_result` is partitioned daily. Old partitions are rolled up into
  one-minute and one-hour tables (agent id is kept) and then dropped, so
  retention is a `DROP TABLE`, not a bulk `DELETE`.
- Results older than the live window, or flagged as replays, are stored but
  never evaluated, so a reconnecting agent with a big buffer cannot cause a
  burst of evaluations.

## Measure your own

```sh
export OPENDUTY_TEST_OWNER_URL=... OPENDUTY_TEST_APP_URL=...   # a scratch database
OPENDUTY_BENCH=1 go test -count=1 -v -run MeasureIngest ./internal/checks
```

Use a scratch database: the test creates an organisation, agents and 250 checks.
