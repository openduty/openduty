# Offline alert playground

This optional service has its own Go module to keep Prometheus and Alertmanager
out of the core and agent builds. From this directory run `go test ./...` and
`go run .` (defaults to `127.0.0.1:8080`, configurable via `LISTEN_ADDR`).
Alternatively build with `docker build -t openduty-playground .`. After dependency
download the image runs tests and compiles with networking disabled.

Proxy `/api/playground/` to this service from the website on the same origin.
The endpoints are unauthenticated. Apply rate limits, disable proxy body logging
and disk buffering, deny outbound connections and enforce a container memory
limit. The service uses no database, request logs, remote queries or notification
clients. Send sanitized examples only. Parser errors may quote input.

## POST /api/playground/alertmanager

Send JSON with one Alertmanager YAML document and the alert's label set.

```json
{"config":"route:\n  receiver: default\n  routes:\n    - receiver: ops\n      matchers: ['severity=\"critical\"']\nreceivers: [{name: default}, {name: ops}]","labels":{"severity":"critical"}}
```

```json
{"receivers":["ops"]}
```

Results follow upstream route order, inheritance, fallback and `continue`.
Each matching route contributes one name. This tests matching only. It does
not simulate inhibition, muting, time intervals, grouping or sending. A receiver
name alone is enough. Omit credentials, templates and delivery settings.
Limits are 64 labels, 32 KiB of YAML, depth 32, 2048 nodes and no aliases.

## POST /api/playground/promql

Supply a single alert expression, optional `for` (default `0s`), evaluation
and sample interval `step`, and evenly spaced numeric samples starting at Unix
time zero. Each series needs a unique label set including `__name__`.

```json
{"expr":"up == 0","step":"1m","for":"1m","series":[{"labels":{"__name__":"up","job":"api"},"values":[0,0,0,1,0,0]}]}
```

```json
{"alerts":[{"labels":{"job":"api"},"firing_ms":[60000,120000,300000]}]}
```

Each output label set has all firing evaluation times in milliseconds from
the first sample. Presence in the instant vector counts as active even for a
zero value. A missing step resets the hold timer. Pending-only results have
an empty list. No matches gives `{"alerts":[]}`. Metric names are removed and
colliding result label sets are rejected. Rule files, annotations, templates
and recording rules are outside this API.

Use 1–32 series with up to 32 nonempty labels each (legacy Prometheus names),
1–240 values of equal length, and steps from 1s to 1h. Expressions are limited
to 1024 bytes. Subqueries, label_join and label_replace are disabled. The
PromQL engine allows 50,000 samples and one second of execution. At most
128 result series are returned.

## Shared limits and errors

POST one JSON object with Content-Type `application/json`. Responses use
`Cache-Control: no-store`. Each evaluation runs in a fresh worker with a
three-second deadline and a 96 MiB Go soft memory target. Responses are capped
at 256 KiB. Errors have the form `{"error":"step must be a duration from 1s to 1h"}`.

| HTTP | Meaning |
| --- | --- |
| 400 | Invalid input, evaluation error or result too large |
| 408 | Worker deadline exceeded |
| 413 | Unreadable body or over 64 KiB |
| 422 | Worker failed |
| 429 | Both workers busy, retry later |
| 500 | Worker unavailable or invalid response |
