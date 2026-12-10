# Heartbeats

A heartbeat is a dead-man switch for a job that should run on a schedule: a
backup, a cron task, a nightly import. The job pings OpenDuty; when the pings
stop, you are paged.

Create one in the UI (Heartbeats) or through the API. You get a ping URL once;
only a hash of its token is stored.

## Pings

| Request | Meaning |
|---|---|
| `GET /ping/<token>` | The job finished successfully. Moves the deadline forward and resolves a "missed" incident. |
| `GET /ping/<token>/start` | The job began. Starts the run-time clock. Does not move the deadline. |
| `GET /ping/<token>/fail` | The job finished and failed. Pages at once. A request body (up to 10 KB) is kept as redacted evidence. |

`POST`, `PUT` and `HEAD` work as well as `GET`. An unknown token answers 404.

```sh
curl -fsS "$OPENDUTY/ping/$TOKEN/start"
./backup.sh && curl -fsS "$OPENDUTY/ping/$TOKEN" || curl -fsS --data-binary @backup.log "$OPENDUTY/ping/$TOKEN/fail"
```

## What pages you

- **Missed**: no finishing ping within `interval_seconds + grace_seconds`.
- **Failed**: a `/fail` ping.
- **Running too long**: set `max_duration_seconds`. If a run started with `/start`
  is still going that long later, an incident is raised, and it resolves when the
  job finishes (success or fail).

The run-time limit needs the job to send `/start`; without it there is no start
time to measure from. The time a finished run took is shown as "Last run".

A run that overruns and then finishes is reported while it is still running, not
afterwards. If a person resolves the "running too long" incident while the job is
still hung, the next overrun pages again.

## API

```sh
curl -X POST $OPENDUTY/api/v1/heartbeats -H "Authorization: Bearer $TOKEN" \
  -d '{"service_id":"...","name":"nightly-backup","interval_seconds":86400,"grace_seconds":900,"max_duration_seconds":3600}'
```

`PATCH /api/v1/heartbeats/{id}` changes `name`, `interval_seconds`, `grace_seconds`
and `max_duration_seconds` (0 removes the limit). `DELETE` removes the heartbeat.
`max_duration_seconds` is 1 to 604800 (seven days).
