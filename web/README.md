# OpenDuty web UI

Next.js (App Router, React, TypeScript, Tailwind), built as a **static export**
and embedded into the `openduty` binary, which serves it at `/app/`. There is no
Node process in production. All data comes from the REST API under `/api/v1`.

```sh
make ui                  # from the repo root: build and embed, then `go build ./cmd/openduty`
cd web && npm run dev    # hot reload; proxy /api to a running core, see below
```

For `npm run dev`, run a core on :8080 and start Next with a rewrite, or simply
rebuild with `make ui`; the production path is the one that is tested.

Design notes
- A persistent HttpOnly cookie carries the session. The API requires the same-origin
  browser header for cookie authentication. A 401 sends you to sign-in.
- Static export cannot have dynamic routes for ids, so detail pages use a query
  string (`/app/incidents/detail/?id=…`).
- `GET /api/v1/me` reports the role; the UI hides what the role cannot do, and the
  server still enforces every action.
- Pages poll (5–10 s) rather than hold a stream open, so a restart of core is invisible.

## AI monitoring

In Checks, choose a type under **AI monitoring** and select trusted private agents with labels. Enter the HTTPS base URL without credentials or query parameters. Use Langfuse public and secret keys, or a Helicone or LLM API key. Editing keeps saved credentials unless you select **Replace saved credentials**. Create a new check to change the type or URL.

Langfuse and Helicone support maximum spend (USD) and latency (ms) over 1–1440 minutes. Langfuse also supports token counts and Helicone supports error rate (%). For a spike alert, choose spend ratio. A maximum of 2 over 60 minutes compares the last hour with the preceding hour. Set a positive minimum spend in USD.

Synthetic LLM checks use an OpenAI-compatible base URL (include /v1 for OpenAI), a model, a test prompt and a required response substring. Each run may incur charges. Use non-sensitive test content because the prompt and substring are stored in check configuration.
