# Page from OpenTelemetry

Point an [OTLP/HTTP exporter](https://opentelemetry.io/docs/specs/otel/protocol/exporter/)
at OpenDuty with a service ingest token. For example, to page on error spans
and a queue depth over 100, set these variables in the emitting application.

```sh
export OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
export OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=https://duty.example.org/v1/traces
export OTEL_EXPORTER_OTLP_METRICS_ENDPOINT='https://duty.example.org/v1/metrics?metric=queue.depth&above=100'
export OTEL_EXPORTER_OTLP_TRACES_HEADERS="Authorization=Bearer%20${INGEST_TOKEN}"
export OTEL_EXPORTER_OTLP_METRICS_HEADERS="$OTEL_EXPORTER_OTLP_TRACES_HEADERS"
```

The endpoints accept POST with `Authorization: Bearer <service token>`,
`application/x-protobuf` or `application/json`, and optional gzip compression.
The default body limit is 1 MiB both compressed and decompressed. Configure
smaller batches if the exporter receives HTTP 413.

## Paging behavior

* **Traces** — Any span with explicit ERROR status triggers a high-urgency
  alert. The batch contributes an error count and a sample trace ID when
  available. Failures deduplicate under `traces` for the receiving service.
  Successful spans leave the incident open for a responder to resolve.
* **Metrics** — The default gauge is `openduty.alert`, with threshold 0.
  Set `metric` and `above` to select another gauge and threshold. The
  highest finite recorded value across all matching points in one export
  triggers above the threshold and resolves at or below it. The key is
  `gauge:<name>` per service. Missing samples, other gauges, sums and
  histograms have no effect. Send one aggregated stream per service and
  gauge. Independent replicas sending separate batches can resolve each
  other's alerts. Batches are processed in arrival order.
* [Alert rules](alert-rules.md) can match source `otlp`. Use a separate
  service for each independent paging destination. Resource attributes
  do not choose the destination.

OpenDuty acknowledges valid exports even when no alert matches. It keeps
incident details only. Keep a telemetry backend for trace searches and metric
history. This endpoint supports HTTP traces and metrics only.
