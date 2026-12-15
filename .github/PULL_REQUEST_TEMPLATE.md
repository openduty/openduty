## What changes for a user

<!-- One or two sentences. What can someone do now, or what stops going wrong? -->

## Why

<!-- The problem, and the issue it belongs to: "Closes #123" if this finishes it, "refs #123" if it is a step. -->

## How it was tested

<!-- Tests you added, and what you ran by hand. Say what you could NOT test (a provider, a platform, a real device). -->

## Checklist

- [ ] The tests I added fail without the change
- [ ] `go vet ./...` and `go test -race ./...` pass with the database variables set (see CONTRIBUTING.md)
- [ ] If I touched `web/`: `npx tsc --noEmit`, `npx eslint src e2e playwright.config.ts`, `npm test`, `npx vitest run` pass
- [ ] New tables have row-level security and are in the isolation harness; new migrations use the next free number
- [ ] Nothing here can stop a page reaching a person if the new code fails or is slow
- [ ] The guide or README says what this does, and does not claim more than I ran
- [ ] No secrets, customer data or private logs in the diff, the description or the screenshots
