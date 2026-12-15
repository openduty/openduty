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

- Daily and weekly [rolling shifts](https://grafana.com/docs/grafana-cloud/observe-and-act/respond-to-incidents/on-call-schedules/schedules-as-code/)
  with weekday filters or partial periods of up to 24 hours become local
  [rotation windows](oncall.md#rotation-hours). The rotation continues on
  excluded days. Compare multi-person schedules to the source timeline.
  Unsupported restricted custom intervals and longer partial periods are skipped
  with a warning. Review these before cutover.
- A `notify_persons` group becomes one [simultaneous escalation step](apply.md#page-several-responders-together).
  `notify_person_next_each_time` preserves the group and rotates one eligible responder per turn.
- To map an otherwise unsupported channel step, register a [Slack destination](apply.md#slack-channel-destinations)
  first and add `"openduty_channel_id": "<destination UUID>"` to that step in the bundle.
  The importer checks the destination in the current organization and rejects policies
  that end on a channel after unmapped users and schedules have been removed.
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
