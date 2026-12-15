# Contributing to OpenDuty

Thanks for helping. OpenDuty pages people, so a mistake here wakes someone up for no reason or fails to wake
anyone. That is why the rules below are strict about tests and about what may depend on what.

By taking part you agree to the [code of conduct](CODE_OF_CONDUCT.md). Security problems go through
[SECURITY.md](SECURITY.md), never a public issue.

## Before you start

- **Look for an issue first.** For anything beyond a small fix, open or comment on an issue so we can agree on the
  approach before you write it. Say what problem you are solving, not only what you want to add.
- **Small changes** (a typo, a clearer error message, a missing test) can go straight to a pull request.
- Your contribution is licensed under the project's [MIT license](LICENSE). There is no contributor agreement to sign.

## Set up

You need Go (the version in `go.mod`), Node (for `web/`), and Docker or any Postgres 17 for the integration tests.

```sh
git clone https://github.com/openduty/openduty && cd openduty

# A throwaway Postgres with the roles OpenDuty expects (see deploy/bootstrap.sql).
docker run -d --name openduty-test-pg -p 54329:5432 -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=openduty postgres:17
# once it is up:
PGPASSWORD=postgres psql -h 127.0.0.1 -p 54329 -U postgres -d openduty -v ON_ERROR_STOP=1 \
  -v owner_pw=ownerpw -v app_pw=apppw -v claim_pw=claimpw -f deploy/bootstrap.sql

make test    # unit tests, no database
make itest   # everything, against that Postgres (set OPENDUTY_TEST_{OWNER,APP,CLAIM}_URL for another one)
```

Without the `OPENDUTY_TEST_*_URL` variables the database tests **skip silently**. If a test you expected to run was
skipped, check the variables are exported in the same shell.

The web app lives in `web/`:

```sh
cd web
npm ci
npx tsc --noEmit && npx eslint src e2e playwright.config.ts   # types and lint
npm test                                                      # unit tests
npx vitest run                                                # component tests
npx playwright install chromium firefox webkit                # once
npx playwright test                                           # browser tests; see guides/testing.md
```

`make ui` builds the web app and embeds it in the server binary. Plain `go build ./...` works without it.

## What a good change looks like

1. **It has tests, and they can fail.** A bug fix starts with a test that fails without the fix. Test against the real
   database rather than mocking it. If you can, break your change on purpose and check a test notices.
2. **It keeps the rules the code enforces.** `internal/archtest` fails the build if a package imports what it must not:
   - the agent binary (`cmd/openduty-agent`) must not link the database, the incident engine, notifications or
     anything that can run other programs;
   - `internal/checks` must not import the incident engine;
   - no telemetry or analytics dependencies, anywhere;
   - the web app loads nothing remote: no CDN, no remote fonts, no trackers.
3. **Tenant data stays tenant data.** Every new table gets row-level security and a line in the isolation harness
   (`internal/tenancy/harness_test.go`); a test fails until you add it. Migrations are numbered files in
   `internal/db/migrations`: take the next free number, and never edit one that has been released.
4. **The agent protocol only grows.** `proto/agent/v1/agent.proto` may only gain fields. A golden test
   (`internal/agentpb`) fails on anything else. After an additive change, regenerate `agent.pb.go` with `protoc` and
   `protoc-gen-go`, then record the new schema with `go test ./internal/agentpb -update-proto-golden` and bump the
   protocol minor version.
5. **Nothing silences a page by accident.** Changes near escalation, acknowledgement, snoozing or notification
   delivery need a test for the case where the new code fails or is slow: a person must still be paged.
6. **User-facing text is true.** If a guide says a feature was tried against a real service, it was. If it was not,
   the guide says so. Do not claim more than you ran.
7. **The guide moves with the code.** New behaviour gets a section in `guides/`, and the README or `llms.txt` list if
   it is a new guide.

Before you push, run what CI runs: `go vet ./...`, `go test -race ./...` with the database variables set, and the web
checks above if you touched `web/`.

## Commits and pull requests

- One logical change per pull request. A short imperative subject that says what changes for a user, for example
  `Status page: badges for a README`, then a paragraph on why if it is not obvious.
- Mention the issue: `Closes #123` if the pull request finishes it, `refs #123` if it is a step.
- Describe how you tested it, including what you could **not** test (a provider you have no account with, a platform
  you do not have).
- Expect review comments; they are about the change, not about you. Push fixes as new commits; the maintainers decide how
  to merge.

## Where things are

| | |
|---|---|
| `cmd/` | the programs: `openduty` (API, UI, timers), `openduty-notify`, `openduty-agent`, and the optional ones |
| `internal/incident`, `internal/schedule`, `internal/notify` | the pager: incidents, on-call, delivery |
| `internal/api`, `internal/tenancy` | the REST API and the per-organization database access |
| `internal/checks`, `internal/agentsrv`, `internal/agent` | checks and the agent protocol |
| `web/` | the Next.js web app (static export, embedded in the binary) |
| `guides/` | user documentation, one topic per file |
| `deploy/` | Helm chart, systemd units, packaging |

Questions that are not bugs are welcome as issues too; we would rather answer once and improve the guide.
