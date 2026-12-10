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
- The session token is kept in `sessionStorage` (cleared when the tab closes) and
  sent as a Bearer header; it is never put in a URL. A 401 sends you to sign-in.
- Static export cannot have dynamic routes for ids, so detail pages use a query
  string (`/app/incidents/detail/?id=…`).
- `GET /api/v1/me` reports the role; the UI hides what the role cannot do, and the
  server still enforces every action.
- Pages poll (5–10 s) rather than hold a stream open, so a restart of core is invisible.
