# Export everything

You can take all of an organization's data out of OpenDuty as one file, at any time, with no support request. The point
is that you are never locked in: the export is plain JSON (or CSV files), documented here, and the import guides
([Grafana OnCall](migrate-grafana-oncall.md), [Opsgenie](migrate-opsgenie.md)) go the other way.

## Download it

In the portal, open **Team** and use **Export your data** (owners and administrators). Or with the API:

```sh
curl -H "Authorization: Bearer $SESSION_TOKEN" -o export.json https://duty.example.com/api/v1/export
curl -H "Authorization: Bearer $SESSION_TOKEN" -o export.zip  "https://duty.example.com/api/v1/export?format=csv"
```

- **Who:** owners and administrators of the organization. Responders, viewers and **automation tokens** are refused
  (an export holds every member's address and everything said on every incident).
- **One at a time** per organization: a second request while one is running answers `429` with `Retry-After`.
- **Recorded:** every export writes `export.create` to the audit log, with who and which format. It is written before
  the data is read, so an export that fails half way still leaves its record.
- **Consistent:** everything is read in one read-only transaction, so the file is a single moment, not tables copied
  at slightly different times. It is written as it is read, so a large export does not fill memory. If the server fails
  part way, the connection is cut so the download fails: a half file never looks whole.

## What is in it

JSON: one object. `format`, `version`, `exported_at`, `notes` and `counts` describe the file, and each section is an
array of rows named after what it holds. CSV: a zip with one `<section>.csv` per section and a `manifest.json`.

| Section | What |
|---|---|
| `organization`, `members` | name, slug and settings; each person's id, email, name, time zone and role |
| `services`, `service_dependencies` | including runbook, auto-resolve and archive state |
| `escalation_policies`, `escalation_steps`, `escalation_channels` (IDs and names only), `schedules`, `schedule_layers`, `schedule_overrides` | who gets paged, and when |
| `alert_rules`, `inbound_mappings`, `github_routes` | routing |
| `maintenance_windows` | |
| `checks`, `check_hourly_rollups`, `slos`, `heartbeats`, `agents`, `agent_check_kinds` | monitoring (hourly rollups, not raw results) |
| `status_pages`, `status_page_components`, `status_posts`, `custom_domains` | |
| `incidents`, `incident_events`, `incident_links`, `incident_reviews`, `alerts`, `evidence`, `changes` | the history, including each incident's full timeline and notes |
| `audit_log` | the organization's audit trail |
| `automation_agents`, `automation_policy` | machine identities (never their tokens) |

Ids are the same ids the API uses, so rows join to each other (`incidents.service_id` is `services.id`). Times are
UTC, ISO 8601. Columns holding structured data (`conditions_json`, `detail_json` and so on) are nested JSON in the JSON
export and JSON text in a CSV cell.

## What is never in it

- **Credentials.** The stored form of every token and sign-in credential, sealed secrets and session data. So heartbeat
  ping URLs, service ingest tokens, automation tokens, enrolment tokens and calendar feed links are **issued again
  after you import**; update the senders.
- **People's contact methods and personal notification rules.** They belong to each person, not the organization.
- **Status page subscribers.** They are other people's addresses, held for your status page.
- **Raw check results** and per-minute rollups, and screenshots or recordings. Hourly rollups are included.
- **Queues and derived data:** the notification and timer queues, search indexes, generated reports.

Which tables are exported, and why each other table is not, is written in the code (`internal/api/export.go`), and a
test fails if a table or column is added that nobody has decided about. A new column is **not** exported until someone
lists it, so a secret added later cannot leak by default.

## CSV and spreadsheets

A cell that starts with `=`, `+`, `-`, `@` or a control character is written with a leading `'` (unless it is a plain
number), so a spreadsheet will not run an incident title as a formula. That means the CSV is not byte-for-byte your
data: **the JSON export is the faithful copy.** An empty CSV cell can mean an empty value or no value.

## Limits and what is not tested

- The export has been run against the project's test database and the browser tests, not against a large production
  database. The cost is a read of every row in the sections above; for a big audit log or incident history expect it to
  take time and to hold one database connection for the duration.
- There is no importer for this format yet. The export is meant to be readable and complete; turning it back into a
  running OpenDuty is a restore from a database backup (see the backup guide, when it lands) or the import guides.
