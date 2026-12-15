# Alert rules

Alert rules run on every alert a service receives, **before** an incident opens. Use them to
silence noise, send alerts to the team that owns them, change how urgent they are, or fold a
burst of related alerts into one incident.

Open **Alert rules** in the sidebar, or use the API (`/api/v1/alert-rules`; managers write,
everyone can read).

## How a rule works

A rule belongs to one service (the service whose token or inbound URL received the alert). It has:

- **Conditions**: all must be true. No conditions means "every alert".
- **One outcome**: either *drop the alert*, or *apply* any mix of routing, urgency, severity and grouping.
- **Order**: lower runs first. **The first enabled, unexpired rule that matches decides**; later
  rules are not looked at.
- Optionally a time at which it **stops applying**, for a temporary silence.

### Conditions

A condition tests one field with one operator.

| Field | Meaning |
|---|---|
| `source`, `severity`, `summary`, `urgency`, `dedup_key` | The alert's own fields |
| `$.labels.cluster`, `$.items[0].name` | A path into the alert's payload (same small path syntax as inbound mappings: `.key`, `['key']`, `[index]`; no filters or wildcards) |

| Operator | True when |
|---|---|
| `eq` / `ne` | equal / not equal (ignores case) |
| `contains` / `not_contains` | substring present / absent (ignores case) |
| `regex` | the text matches an RE2 pattern (case sensitive; add `(?i)` to ignore case) |
| `exists` | the field is present and not empty |

A field that is missing counts as empty, so `ne` and `not_contains` are true for it, and `eq`,
`contains` and `regex` are not. Patterns are RE2, so a pattern cannot make evaluation slow.

### Outcomes

- **Drop** (`suppress`): the alert is stored on the alert log but no incident opens and nobody is
  paged. The API answers `status: "filtered"`. A drop rule needs at least one condition, so a
  forgotten rule cannot silence everything. Drop rules apply to *new* alerts only: a resolve or
  acknowledge for an incident that was already open still goes through.
- **Route** (`route_service_id`): the incident opens on that service and uses its escalation
  policy. Rules of the target service are not applied again, so rules cannot loop. A resolve
  that arrives later is routed the same way, so it finds the incident.
- **Set urgency / set severity**: replaces what the sender said.
- **Group** (`group_by`): fields whose values define a group. Alerts with the same values join
  one open incident instead of opening one each. Different rules never share a group.

When a rule changes an incident, its timeline gets a `rule_applied` event naming the rule.

### Grouping: what to know

- Leave the window blank (API `group_window_seconds: 0`) to group until resolution.
  Set 1–604800 whole seconds for fixed intervals counted from the Unix epoch in UTC.
  With 300 seconds, arrivals from 12:00 up to but excluding 12:05 share a window.
  Exactly 12:05 starts a new one, even if the previous incident remains open.
  Late alerts use database receipt time regardless of payload timestamps.
- Acknowledgements and member clears target only the current window and are ignored
  if it has no open incident. Expiry of a window never closes an incident.
  Changing the duration changes the group key. Clearing `group_by` resets the duration.

- The incident is titled by the **first** alert; later ones appear in the timeline as appended alerts.
- **A grouped incident never auto-resolves.** One member clearing says nothing about the others,
  so a resolve from a member is recorded and a person resolves the incident.
  After it is resolved, the next alert in that group opens a new incident.
- Alerts missing a grouping field group together with other alerts missing it.

## Limits

50 rules per service, 10 conditions per rule, 5 group fields, regex up to 256 characters.
Rules are read fresh for every alert, so an edit applies to the next one.

## Example: ignore staging, page the database team for replica alerts

1. Service *API*, rule *Ignore staging*: `$.labels.env` is `staging` → drop.
2. Service *API*, rule *Replica to DBA*: `$.labels.team` is `dba` → route to service *Database*.
3. Service *API*, rule *One incident per cluster*: no conditions → group by `$.labels.cluster`.

Because the first match wins, an alert from staging is dropped even if it also says `team=dba`.

## Declare an incident manually

Responders can choose **New incident** on **Incidents** or open `/incidents/?new=1`.
Choose an active service, enter a title and select an urgency. This can page real people,
even for a test. Use a test service if you want to avoid waking the production rotation.

`POST /api/v1/incidents` accepts `service_id`, `title`, `urgency` (`high` or `low`) and optional
`summary` and `dedup_key`. Rules see source `manual` and the summary (the title by default).
Reuse the key to append to the same open manual incident. A filtered alert returns no
incident ID. An archived service returns HTTP 409.
