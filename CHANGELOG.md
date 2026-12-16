# Changelog

All notable changes to OpenDuty. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

Database changes are numbered migrations (`internal/db/migrations`); they apply by themselves when the server
starts and only move forward, so **take a backup before every upgrade**: see
[Backup, restore and upgrade](guides/backup-restore-upgrade.md).

Entries that need you to do something are marked **Action**.

## Unreleased

## 0.1.1 - 2026-12-16

- Review and publish [signed incident announcements](guides/signed-incidents.md) with EIP-712 or Cosmos ADR-36. Organization owners can rotate and revoke signing keys.
- Subscribe to trusted announcements with replay protection, or verify an ordered history offline with Go, TypeScript or `openduty verify-incident`.
- Migrations 0089–0091 add signing keys, announcements and subscriptions. The public feed covers the whole organization.

## 0.1.0 - 2026-12-15

- Manage ingest tokens, webhook integrations and escalation policies from the web app.
- Declare, search, assign and escalate incidents. Add responders, designate a commander and set priority independently of urgency.
- Route alerts from inbound email, group them in optional time windows and page Slack channels alongside responders.
- Find similar incidents using PostgreSQL full-text search. Search results may be incomplete while the index rebuilds.
- Configure retention for completed deliveries. The default is 90 days.
- Single-use team invitations, password change and recovery, and a local
  `openduty auth reset-password EMAIL` command. See [authentication](guides/authentication.md).
- Persistent web and PWA sessions. Sign in once after upgrading. Use HTTPS
  outside local development.
- **Send test** in contact settings uses the delivery worker and shows its result.
- [Schedule windows](guides/oncall.md) restrict rotation layers by local day and time.

### Upgrading from v0.0.1

- **Action:** none are needed for the database: migrations 0032 onwards apply at start.
- The Terraform provider moved to its own repository, `openduty/terraform-provider-openduty` (the in-repo copy is gone).
  The first compatible server and agent release is `v0.1.0`. See the [Terraform guide](guides/terraform.md).
- `/` and the old plain-page addresses now open the styled web app. The old pages remain behind
  `OPENDUTY_CLASSIC_UI=true`.
- Registration is **closed** by default. Opening it, and the email confirmation and limits that go with it, are in
  [authentication](guides/authentication.md#registration-letting-people-sign-themselves-up).

### Added

- **Export:** download an organization's data as JSON or CSV (zip), owners and administrators only, one consistent
  snapshot, recorded in the audit log, credentials never included. [guide](guides/export.md)
- **Email through Cloudflare Email Service**, over its HTTPS API (for hosts that block SMTP ports) or SMTP on port 465
  (implicit TLS). `OPENDUTY_CLOUDFLARE_EMAIL_*`, see [notifications](guides/notifications.md).
- **Telegram:** connect from settings with one tap and use the linked account for pages, with no chat id to look up
  (`OPENDUTY_TELEGRAM_BOT_USERNAME`). Migration 0061.
- **Registration for hosted use:** visitors create an account and an organization of their own; hardening with email
  confirmation, per-address and per-client limits kept in the database, default quotas for new organizations, blocked
  email domains and an optional captcha. Migration 0058.
- **Automation agents and MCP:** named, scoped, audited tokens; an MCP server (`POST /mcp`) so an editor or coding agent
  can read and act on incidents (tried with Claude Code over HTTP and the stdio shim); approvals for held actions; an
  escalation step that lets an agent try first and never pages anyone. Migration 0060.
- **Custom agents:** declare check kinds and an options schema; the portal generates the forms. Migration 0059.
- **Regional probes:** `openduty-probe` for authenticated website checks from other regions, and native Linux packages
  for it.
- **Incident intelligence:** similar incidents and full-text search; related incidents (timing, dependencies, changes)
  that a person links or merges; a context pack; post-incident reviews; optional AI root-cause drafts on request.
- **Checks:** ICMP, SMTP, gRPC health, PostgreSQL, Redis, domain expiry, host metrics (CPU, memory, disk, swap), libp2p
  peers, multi-step HTTP journeys, browser journeys, external checks any script can report, and Nagios-style plugins;
  richer assertions; encrypted credentials; pause, resume and delete.
- **SLOs** with error budgets and burn-rate alerts; a latency baseline preview; a weekly reliability report;
  analytics.
- **Status pages:** private pages for signed-in members, email and SMS subscribers, 90-day component bars, custom
  domains, maintenance windows.
- **On-call:** shift list, override list and removal, swap requests, calendar feed and reminders.
- **Chat and push:** Slack chat-ops and per-incident channels, Telegram buttons, Mattermost, Web Push and an
  installable web app.
- **Services:** dependencies that hold downstream pages during an upstream outage, archive, runbook links, change
  events beside incidents.
- **Packaging:** `.deb`, `.rpm`, signed apt and dnf repositories, a Homebrew formula, Arch and Nix packages, and a
  NixOS module (not yet published to AUR or nixpkgs).
- **Sign-in:** OIDC single sign-on, TOTP two-factor with recovery codes.
- **OpenAPI description** built from the route table.

### Changed

- The web app is the default entry point, in a flat near-black console style with sortable, paged tables.
- A new organization's **escalation policy form starts on "Person"** when there are no schedules, and says so when a
  step has no one to notify. Before, creating the first policy failed with "target_id is not a valid id".

### Fixed

- The latency baseline preview page crashed for a check with no slowdowns.
- Contrast and sideways scrolling on phones, found by the browser tests.
- Web Push subscriptions survive the browser replacing them.

### Security

- Release builds are gated on `govulncheck`; 21 known vulnerabilities were fixed before the first release.
- Credentials on checks are encrypted and never follow redirects; the check agent cannot run commands: an architecture test forbids it from importing `os/exec`.
- Every route is tested for the right refusal with no credentials, as a responder, and as an automation token. Isolation
  between organizations is enforced in the database and tested for every table.

## 0.0.1 - 2026-12-10

First release. Postgres-only, self-hosted on-call and incident paging.

- Schedules with materialized shifts, escalation policies and the incident engine; notifications through email, SMS,
  voice, push, ntfy, Pushover, Telegram, Slack, Discord, Teams, Google Chat, Matrix and signed webhooks.
- Row-level-security tenancy, an audit log, and a timer queue that several replicas can share.
- HTTP ingest, GitHub paging, heartbeats and check agents (HTTP, TCP, TLS, DNS) with quorum, an on-disk buffer and a
  gRPC protocol.
- Public status pages, importers for Grafana OnCall and Opsgenie, Helm chart, systemd units and Docker Compose.
