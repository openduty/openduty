# Import monitors from Uptime Kuma, UptimeRobot or Better Stack

`openduty import-monitors` brings plain HTTP(S) and TCP monitors from another tool in as OpenDuty checks. It plans first, writes nothing until you apply, creates every check **disabled**, and can take them back out. It only ever reads the source. It does not import history, incidents, subscribers, notification settings or escalation rules.

## The steps

Set `OPENDUTY_DATABASE_URL`, then:

1. **Get the monitors.** Use a saved export (nothing is read from the network), or let the command read the source API with a read-only token.
   * Uptime Kuma: save the JSON backup (Settings, Backup, Export in 1.x). Newer major versions removed that export; a file with the same `monitorList` of monitor objects is read the same way. Uptime Kuma has no read API to collect from.
   * UptimeRobot: save each `getMonitors` response (`offset` 0, 50, …), or use `--collect` with a read-only API key.
   * Better Stack: save each page of `/api/v2/monitors` and `/api/v2/heartbeats`, or use `--collect` with a read-only token.
   Pass several saved pages as `--file a.json,b.json`. Put a token only in `OPENDUTY_IMPORT_TOKEN`, never on the command line. It is sent only to the source's own host and never appears in a message or a file.
2. **Choose where the checks go.** Create a service whose escalation policy **pages no one** (a test route) and give it as `--service`. Choose the agents that run the checks with `--agent-selector region=eu`, or say `--all-agents` to run them on every agent. An empty selector matches every agent, so it has to be asked for. The plan shows how many active agents match.
3. **Plan.**
   ```sh
   openduty import-monitors plan --source uptime-kuma --instance kuma.example.org \
     --file backup.json --org "$ORG" --service import-test --agent-selector region=eu
   ```
   `--instance` names the source instance or account. It is part of every monitor's identity, so two instances with the same numeric ids cannot be confused. The plan writes nothing and ends with a **digest**. Add `--json` for a machine-readable plan.
4. **Apply** the plan you reviewed:
   ```sh
   openduty import-monitors apply … same flags … --plan-digest DIGEST --select all --partial
   ```
   If the source, your options or the organization changed since the plan, the digest no longer matches and nothing is written. If the source read was incomplete (a missing page, an interrupted read) apply is blocked. `--select all` is refused while some items would be left out unless you add `--partial`; otherwise list source ids: `--select 2,3`.
5. **Validate a small batch.** Enable a few checks, each by name (there is no enable-all):
   ```sh
   openduty import-monitors enable --org "$ORG" --run RUN --select 2,3
   openduty import-monitors verify --org "$ORG" --run RUN
   ```
   `verify` compares what OpenDuty observes with the source's last status. Keep the source checks running through cutover. When the batch agrees, move routing to the production service by hand.
6. **Roll back** if needed:
   ```sh
   openduty import-monitors rollback --org "$ORG" --run RUN
   ```
   This disables the run's checks that are still exactly as created and lists the ones someone edited since, which are left alone for you to review. It never deletes a check and never writes to the source.

## What each monitor becomes

The plan puts every monitor in one of five states:

| State | Meaning |
| --- | --- |
| `create` | Can be created with the same behaviour. |
| `unchanged` | Already imported with these settings. Applying again creates nothing. |
| `conflict` | A check with the same name exists that this import did not create; two monitors in the export share a name (none is created, and none is renamed); or an imported monitor's source settings changed since. Nothing is updated automatically. |
| `manual` | Needs a person: credentials, headers, a request body, a method other than GET, a feature with no equivalent, an interval or timeout OpenDuty cannot run as given, or an approximation you have not accepted. |
| `unsupported` | Another monitor type (ping, DNS, Docker, …). |

Rules that hold for every source:

* **Nothing is changed silently.** An interval below 10 seconds or above 24 hours, a fraction of a second, a timeout outside 1 to 60 seconds, or a status range OpenDuty cannot express exactly makes the item manual. Intervals are never rounded. Up to 20 explicit status codes are exact.
* **Approximations are named.** Small, understood differences carry a code, and the item stays manual until you accept the code with `--accept`: `status_2xx_vs_200_399` (the source counts 200–299 as up, OpenDuty 200–399 after following redirects), `source_retries` (the source retries before alerting; OpenDuty confirms by quorum), `timeout_not_in_source`, `redirect_handling_unknown`, `private_target`. The accepted codes are stored with the run.
* **Credentials never travel.** A URL with a user name or a secret query parameter, basic or other authentication, custom headers and request bodies all make the item manual. The plan shows only redacted targets, and no plan, report or database row contains a source credential. Heartbeat ping addresses hold a secret and are never read.
* **A paused monitor is created disabled and can never be enabled by the import.**
* **Heartbeats are manual.** An OpenDuty heartbeat gets a new ping URL and starts alerting as soon as it is overdue, so it cannot be created disabled. The plan shows its timing so you can recreate it and repoint the job.
* **Missing monitors are left alone.** A monitor that disappears from a later export never deletes anything here.
* **Capacity.** The plan counts the checks to create against the organization's check limit and blocks the import if it would not fit.

## Honest limits

What has been tested: the parsers, the plan rules, apply, enable, rollback, two organizations with identical source ids, stale and incomplete plans, paging, permission failures, rate limits and interrupted reads, against fixtures and local fake servers, and the whole command against a disposable database.

What has **not** been tested:

* Uptime Kuma: `testdata/uptimekuma-real-monitorlist.json` is a backup captured from a real Uptime Kuma 1.23.17 container with made-up monitors and fake secrets, sanitized (field names and types as the server sent them). It showed that every Uptime Kuma monitor defaults to accepted status codes `200-299`, so expect to pass `--accept status_2xx_vs_200_399` for ordinary monitors. Uptime Kuma 2.x was not tried.
* The UptimeRobot and Better Stack fixtures are written from the documented shapes of those APIs, then reduced and made up (names, hosts and secrets are invented). They are **not** exports from real accounts. Field names or types that differ in a real export will show up as monitors the importer cannot read, not as wrong checks, but this is unproven until someone runs it on a real export. Please open an issue with a sanitized sample if one fails.
* The collectors have not run against the real UptimeRobot or Better Stack services. The Better Stack timeout unit for TCP monitors is not taken because it is not certain; the status code rules of Better Stack keyword monitors are not in its API, so those are manual.
* Whether UptimeRobot follows redirects before judging a status is not in its API: that is the `redirect_handling_unknown` approximation.
* No real source monitor was compared with a check running on a real agent through a controlled failure and recovery. `verify` is the tool for that comparison; it has been exercised only on a disposable database with no agents.
* Only HTTP(S) GET and TCP monitors are imported. Keyword checks are case-sensitive, so a source keyword that ignores case is manual. Checks that need a JSON query, a proxy, mutual TLS or a database are not imported.
