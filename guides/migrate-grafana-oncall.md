# Migrating from Grafana OnCall

`openduty import` reads a JSON bundle of your Grafana OnCall API responses and
creates the matching users, schedules, escalation policies and services. It
never contacts Grafana itself, and it can prove the imported on-call matches
what Grafana has *before* you switch alerts over.

> **Status:** the parser follows the OnCall HTTP API's documented field names.
> It has been tested against hand-written fixtures, not a live Grafana
> instance. Run `--dry-run` first and read the warnings.

## 1. Assemble the bundle

Fetch each collection with your OnCall API token and put them under these keys:

| Key | OnCall endpoint |
|---|---|
| `users` | `GET /api/v1/users/` |
| `schedules` | `GET /api/v1/schedules/` — add a `final_shifts` array to each (below) |
| `on_call_shifts` | `GET /api/v1/on_call_shifts/` |
| `escalation_chains` | `GET /api/v1/escalation_chains/` |
| `escalation_policies` | `GET /api/v1/escalation_policies/` — each needs its `escalation_chain` id |
| `integrations` | `GET /api/v1/integrations/` — add `escalation_chain`: the chain on the integration's default route |

For each schedule, `GET /api/v1/schedules/<id>/final_shifts/?start_date=YYYY-MM-DD&end_date=YYYY-MM-DD`
for the next 14 days and store the results as `final_shifts`
(`{user_email, shift_start, shift_end}`). That timeline is what the dry run
compares against.

## 2. Dry run

```sh
openduty import --source grafana-oncall --file bundle.json --dry-run
```

You get the counts, a list of warnings (things with no equivalent), and the
**on-call diff**: every stretch in the next 14 days where OpenDuty would have a
different person on call than Grafana. The comparison runs OpenDuty's own
schedule generator in memory; nothing is written.

## 3. Read the warnings

- A rotation whose shift covers only part of each period (for example 8 hours
  of every day) or that is restricted to certain weekdays is imported as a
  whole-period rotation. The diff shows the difference. Model it with layers
  and overrides, or accept it.
- Escalation step types with no equivalent are skipped and named.
- A rotation slot with several simultaneous people is not supported.

## 4. Apply

```sh
OPENDUTY_DATABASE_URL=... openduty import --source grafana-oncall \
    --file bundle.json --org <org-id> --require-clean-diff
```

`--require-clean-diff` refuses to import while the diff is non-empty. Existing
schedules, policies and services with the same names are left untouched and
reported, so a failed run can be repeated. The command prints an ingest token
for each imported integration **once**; point your alert sources at the new
token (`POST /v2/enqueue` or `POST /api/v1/alerts`). Imported people have no
password: they join as responders and are invited by an owner.

## 5. Cut over

Run both systems side by side for a rotation. Compare `GET /api/v1/oncall?schedule=<id>`
with Grafana's answer, send a test alert through each integration, then move
the real alert sources.
