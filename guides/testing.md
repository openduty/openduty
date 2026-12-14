# Testing

## Browser tests

`web/e2e` drives the real web app in Chromium, Firefox and WebKit, plus a phone-sized Chromium. Each run builds the
front-end, embeds it in the server binary, creates a fresh database, starts the server, and seeds data through the public
REST API. Nothing is mocked.

```bash
cd web
npm ci
npx playwright install chromium firefox webkit   # one-time browser download; the app itself loads nothing remote
npx playwright test                              # all projects
npx playwright test --project=chromium e2e/auth.spec.ts
```

It needs Go, Node, and a Postgres with the roles from `deploy/bootstrap.sql`. By default it uses the local test
container (`docker exec ... openduty-test-pg`); set `E2E_PG_ADMIN` (a command that runs `psql` as a superuser) and
`E2E_PG_HOSTPORT` to use another one. CI does exactly that in the `browser` job.

What it covers today:

| Area | Spec |
|---|---|
| Sign-in, wrong password, sign-out, deep links kept through sign-in, hostile `next`, old addresses, no remote requests | `auth.spec.ts` |
| Incident list, open, acknowledge, resolve, snooze form, link then merge and undo, filter tabs | `incidents.spec.ts` |
| Dropdown styling and keyboard use | `dropdowns.spec.ts` |
| Registration: closed by default, switched on and off in settings, a visitor gets an isolated organization, taken email refused (Chromium only: it flips an installation-wide switch) | `register.spec.ts` |
| Accessibility (axe, WCAG 2 A/AA and 2.1 AA) on the sign-in screen and eleven pages, light and dark | `a11y.spec.ts` |
| No sideways scrolling at phone width, acknowledging from a phone | `phone.spec.ts` |

What it does not cover yet: roles (viewer, responder, admin; there is no API to create members, so this needs a seeding
step), schedules and overrides, status pages, checks and agents, settings and notification channels, keyboard-only
paths through modals, zoom, and reduced motion. Retries are off on purpose: a test that sometimes fails is a bug.

## Server tests

`go test -race -count=1 -p 1 ./...` against a real Postgres (see `.github/workflows/ci.yml` for the environment
variables). The web helpers have unit tests: `npm --prefix web test`.
