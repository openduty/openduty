# Monitor AI usage, spend and model availability

Apply migration 0095 and run a [private agent](agents.md) on protocol minor 9 or newer. Give it a label such as `zone=ai`. Each matching agent runs each check independently. For a paid completion, select one agent and choose an interval that fits your budget. Hosted locations refuse all three kinds.

Send one JSON object per check to `POST /api/v1/checks`. Replace the service UUID, selector and placeholder keys. Use the HTTPS base URL for your region or installation, without credentials, query string or fragment. Redirects fail. The check timeout covers all requests together. Each response is limited to 2 MiB.

Core encrypts credentials using the configured check secrets key or a key derived from the signing secret. The list API returns only a credential summary. To rotate a key, send a complete replacement `secrets` object to `PATCH /api/v1/checks/{id}`. Omitting it keeps the key. Clearing it is refused. Protect the private agent's state directory because its cached assignments include decrypted keys.

## Set a rolling budget

This [Langfuse Metrics v2](https://langfuse.com/docs/metrics/features/metrics-api) check fails above $25 of reported observation cost over the trailing 24 hours. Use the project's public key as the username and secret key as the password.

```json
{
  "service_id": "<service-uuid>",
  "name": "Daily inference budget",
  "kind": "langfuse",
  "target": "https://cloud.langfuse.com",
  "agent_selector": {"zone": "ai"},
  "interval_seconds": 300,
  "config": {"metric": "cost_usd", "threshold": 25, "window_minutes": 1440},
  "secrets": {"basic_auth": {"username": "<public-key>", "password": "<secret-key>"}}
}
```

Choose one metric per check. Use a whole window of 1–1440 minutes and a nonnegative numeric maximum. Equality passes.

| Metric | Langfuse observations | Helicone requests |
|---|---|---|
| `cost_usd` | Sum of total cost | Sum of request cost |
| `latency_ms` | Mean latency in milliseconds | Mean delay in milliseconds |
| `tokens` | Sum of total tokens | Unavailable |
| `error_percent` | Unavailable | Percentage with HTTP status 400–599, maximum 100 |
| `spend_ratio` | Current cost divided by previous cost | Same comparison |

## Detect a spending spike

This [Helicone request query](https://docs.helicone.ai/rest/request/post-v1requestquery-clickhouse) uses a read key. It fails when the last hour costs at least $5 and more than twice the preceding hour. For example, $11 after $5 fails, $10 after $5 passes, and $4 after $1 passes.

```json
{
  "service_id": "<service-uuid>",
  "name": "Hourly spend spike",
  "kind": "helicone",
  "target": "https://api.helicone.ai",
  "agent_selector": {"zone": "ai"},
  "interval_seconds": 300,
  "config": {"metric": "spend_ratio", "threshold": 2, "window_minutes": 60, "min_spend_usd": 5},
  "secrets": {"bearer_token": "<read-key>"}
}
```

Only `spend_ratio` takes a positive `min_spend_usd`. Both equal windows use one clock reading. With a measured zero baseline, spend at or above the floor fails. Empty windows, missing values, provider errors and timeouts fail even below the floor. OpenDuty requests no inputs from Helicone, ignores any returned content and uses one bounded query per window. If 1,000 rows are returned, shorten the window. OpenDuty rejects the potentially incomplete total. Reported costs depend on provider pricing and ingestion coverage.

## Check a completion

Use a non-sensitive test prompt and expected substring. Both are readable config. The agent sends one user message to [Chat Completions](https://developers.openai.com/api/reference/python/resources/chat/subresources/completions/methods/create) with streaming disabled and `max_completion_tokens` set to 64. Use a model that supports that parameter. The first message must contain the exact case-sensitive text. Model, prompt and expected text are required and limited to 256, 4096 and 512 bytes respectively. Probe results omit prompt, reply, keys and provider error bodies.

```json
{
  "service_id": "<service-uuid>",
  "name": "Model canary",
  "kind": "llm",
  "target": "https://api.openai.com/v1",
  "agent_selector": {"zone": "ai"},
  "interval_seconds": 600,
  "timeout_seconds": 20,
  "config": {"model": "<model-id>", "prompt": "Reply with PONG", "expect_contains": "PONG"},
  "secrets": {"bearer_token": "<api-key>"}
}
```

Each run can incur charges. A mismatch fails the check. All three kinds use the usual failure and recovery quorums. A successful response within limits counts toward recovery.

The agent appends `/chat/completions` to `target` and sends `secrets.bearer_token` in the Authorization header. Include the API version in the base URL if required. Only `choices[0].message.content` counts toward a match. A match in a later choice cannot rescue the check.

Inspect `GET /api/v1/checks/{id}/history` for `timeout` (including a stalled response body), `completion did not contain expected text` or a provider status such as `AI provider HTTP 429`. Core discards LLM result details and replaces unrecognized failure text with `completion failed`. Use the check list to inspect configuration and incident state to track recovery.
