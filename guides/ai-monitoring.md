# Monitoring investigation model calls

Routing and tracing are independent and off by default. Configure each process separately.
Keep keys in your secret store.

## Route through Helicone

The [Helicone Gateway](https://docs.helicone.ai/getting-started/quick-start) receives the full
model request and response and can log both. Review retention, provider access and billing
before routing incident data, including redacted findings, tool results and RCA timelines.
Langfuse settings do not control gateway logging.

```sh
# openduty
OPENDUTY_LLM_ENDPOINT=https://ai-gateway.helicone.ai
OPENDUTY_LLM_MODEL=gpt-4o-mini
OPENDUTY_LLM_API_KEY=<helicone-api-key>

# openduty-investigator
OPENDUTY_INVESTIGATOR_LLM_ENDPOINT=https://ai-gateway.helicone.ai
OPENDUTY_INVESTIGATOR_LLM_MODEL=gpt-4o-mini
OPENDUTY_INVESTIGATOR_LLM_API_KEY=<helicone-api-key>
```

Use a supported model and a Helicone key. Both clients append `/chat/completions`
directly to this base and send the key as a bearer token. Omit `/v1` for this gateway.
The core endpoint applies to both automatic explanations (`OPENDUTY_LLM_ENABLED=true`)
and drafts (`OPENDUTY_LLM_RCA=true`). Enable each separately. Setting the investigator
endpoint and model enables model planning and summaries. Restore your original endpoint,
model and key together to switch back.

## Trace metadata in Langfuse

Set these variables in each process you want to trace. Choose the [Langfuse project host](https://langfuse.com/docs/opentelemetry/get-started)
for your region or self-hosted instance. This example uses the EU region.

```sh
OPENDUTY_LANGFUSE_ENABLED=true
LANGFUSE_BASE_URL=https://cloud.langfuse.com
LANGFUSE_PUBLIC_KEY=<project-public-key>
LANGFUSE_SECRET_KEY=<project-secret-key>
```

Use HTTPS (HTTP is accepted for loopback IPs). Missing keys or an invalid base disable export.
OpenDuty sends one OTLP JSON span per model call to `/api/public/otel/v1/traces` with
project keys in HTTP Basic auth. Spans contain random IDs, operation, timing, outcome,
configured model and [token counts](https://langfuse.com/docs/opentelemetry/get-started#property-mapping)
when available. Keep model names free of sensitive data. Credentials, prompts, answers,
incident text and error bodies are excluded from spans. Local evidence storage is unchanged.

Export runs asynchronously with a three-second timeout and eight concurrent requests per
process. Failed or excess traces are dropped without retry. Pending traces can be lost at
shutdown. Unset `OPENDUTY_LANGFUSE_ENABLED` to stop tracing.
