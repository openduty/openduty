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

`SCREENSHOTS=1 npx playwright test screenshots --project=chromium` rewrites the pictures in `guides/img` that the README
shows, from made-up services in the throwaway database. It does nothing without `SCREENSHOTS=1`.

What it covers today:

| Area | Spec |
|---|---|
| Sign-in, wrong password, sign-out, deep links kept through sign-in, hostile `next`, old addresses, no remote requests | `auth.spec.ts` |
| Incident list, open, acknowledge, resolve, snooze form, link then merge and undo, filter tabs | `incidents.spec.ts` |
| Dropdown styling and keyboard use | `dropdowns.spec.ts` |
| Registration: closed by default, switched on and off in settings, a visitor gets an isolated organization, taken email refused; with email confirmation on, "check your email", the refused sign-in with a resend, the confirmation page and a bad link; the blocklist, default limits and administrators settings (Chromium only: it flips installation-wide switches) | `register.spec.ts` |
| Roles: a viewer and a responder are not offered administration, an admin is, a viewer cannot act on an incident, a responder can, an admin changes a member's role | `roles.spec.ts` |
| Sign-in polish (#118): the form fits at 360 and 320 px (the width 200% zoom leaves), keyboard-only sign-in with focus on arrival and a visible focus ring, one fixed-text alert for a refusal, all seven single sign-on return notices and a hostile one echoing nothing, the "took too long" end of a failed return, contrast with each notice showing in both themes, no looping animation under reduced motion. In all three engines (Safari leaves buttons out of the Tab order, so there Enter is used) | `signin.spec.ts` |
| The two-factor step of sign-in (#118): a right password leads to a focused, named code field (`one-time-code`), a wrong code is refused with an alert and the step stays, the next step's code signs in from the keyboard alone, a recovery code works once and is refused the second time, "Start again" returns to the email field, 320 px layout and accessibility checks in both themes. Each browser has its own seeded member whose second factor the test resets and enrols (a TOTP made in the test), so the projects run in parallel | `signin2fa.spec.ts` |
| The single sign-on button (#118): a link after the password form in the Tab order carrying the same-site `next`, a hostile `next` not passed on, 320 px, focus ring and contrast in both themes, and following it on a server with no provider returns to the form with the real "not set up" notice. **The harness has no identity provider**: the one made-up thing is the answer of `/auth/config`, so the button is drawn; the round trip through a provider is covered by the Go tests of `internal/oidcauth` only | `signin.spec.ts` |
| Schedules: create, add a rotation, add an override, remove it, a backwards override is refused | `schedules.spec.ts` |
| Status pages: a draft is invisible to visitors, publishing shows its components to anyone | `statuspages.spec.ts` |
| Status badges and the widget (#136): the snippets on the Status pages screen, a page that includes the widget gets a frame showing the state, a badge renders as an image | `status-embed.spec.ts` |
| Checks: create, pause, resume, delete, incomplete form refused; the enrol-agent dialog | `checks.spec.ts` |
| Notification channels: contact methods, notification rules, a malformed address refused, two-factor setup refuses a wrong code | `settings.spec.ts` |
| Keyboard only: a dialog opens, starts on its first field, names itself, keeps focus off the page behind, closes with Escape; links show a focus ring | `keyboard.spec.ts` |
| Zoom: every main page reflows at 320px wide (400% zoom) with no sideways scrolling | `zoom.spec.ts` |
| Reduced motion: transitions off, spinner slowed | `motion.spec.ts` |
| Accessibility (axe, WCAG 2 A/AA and 2.1 AA) on the sign-in screen and eleven pages, light and dark | `a11y.spec.ts` |
| No sideways scrolling at phone width, acknowledging from a phone | `phone.spec.ts` |

Members for the role tests (one each of viewer, responder, admin, plus a target per browser whose role the tests change)
are inserted by `e2e/serve.sh` straight into the database, because there is no API to create members; the harness
waits for that before tests start.

What it does not cover yet: agents' own screens beyond the enrol dialog, and drag or touch gestures. Retries are off on purpose: a test that sometimes fails is a bug.

**Flake record.** The whole browser suite (273 tests: three engines, a phone, and the seeded roles) was run 20 times
in a row on a developer machine. The first 20 runs had two failures, both the same test: the two-factor test clicked
a "Turn on" button that a parallel test could make ambiguous (the shift-reminder card has one too). It was scoped to
its own card, the settings tests now take turns within a browser, and the next 20 runs were clean: 5,460 test
executions, no failures. Retries stay off, so a new flake shows up as a red build, not a quiet retry.

## Server tests

`go test -race -count=1 -p 1 ./...` against a real Postgres (see `.github/workflows/ci.yml` for the environment
variables). The web helpers and the REST client have unit tests: `npm --prefix web test`.

**Component tests** (`web/test/components`, Vitest and Testing Library in a simulated DOM): the shared pieces in
`src/components/ui` driven the way a person would: buttons that cannot be pressed twice, fields tied to their labels,
table sorting and paging, dialogs that name themselves and start on their first field, toasts in a live region.
`npm --prefix web run test:components`.

**Authorization matrix** (`internal/api/authz_matrix_test.go`). It walks the route table the server really registers.
Every operation is called with no credentials and must be refused; the few that are open on purpose (sign-in,
registration, heartbeat pings, event intake, single sign-on, push renewal, sign-out) are listed in the test with the
reason, and a stale entry fails too. Then every write is sent as a viewer and must never succeed. Routes under `/me`
act on the caller's own account and are excluded. A third test picks out every route registered as admin-only and calls it as a responder: each must answer 403. A fourth gives an automation token every scope and calls every route outside its list: all must be refused. A new route that forgets its check fails this test.

**Load.** `TestAlertIntakeUnderConcurrentLoad` sends every alert twice from 24 concurrent senders through the real
handlers into Postgres: each distinct alert must become exactly one incident, none may fail, and the 99th percentile
must stay under five seconds. The default (400 alerts) runs in every CI build; `OPENDUTY_LOAD_EVENTS=20000 go test -run
TestAlertIntakeUnder ./internal/api` is the manual soak. On a laptop with one local Postgres, 40,000 requests took 33
seconds (about 1,200 a second), p50 18 ms, p99 41 ms. That is one machine, the application and the database sharing
it, so treat it as a floor and a regression alarm, not a capacity promise.

**Coverage.** CI measures statements across every package from every test (`-coverpkg`, so the incident engine is
credited for what the API tests exercise) and fails below the floors in the workflow. See where it is thin:

    go test -p 1 -coverpkg=./internal/...,./cmd/... -coverprofile=cover.out ./...
    python3 scripts/coverage.py cover.out --all

Overall coverage is about 81%. The program entry points under `cmd/` and the generated protocol code show as
near zero; the real binary is exercised end to end by the browser tests and the packaging tests instead.

**Fuzzing.** Parsers that read input from outside (payload paths, alert labels, inbound text replies, `/proc`
files, import files, check configuration, role lists, the hosted catalog) have Go fuzz tests whose seeds run in every
`go test`. `scripts/fuzz.sh [seconds]` fuzzes all of them; CI runs it for ten seconds each. A crash leaves its input
under `testdata/fuzz`, which then runs forever as a regression test. So far no input has made any of them panic.
