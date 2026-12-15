# Possibly related incidents

Cascading failures raise many incidents. OpenDuty can suggest that some of them belong together, so a responder
sees them side by side. It only **suggests**. A wrong automatic merge can hide a real, separate problem, which is the
worst thing a pager can do, so:

- **Nothing is merged, silenced, delayed or re-routed by a suggestion.** Every incident pages by its own policy
  whether or not it is suggested, linked or dismissed, until a *person* merges it under another (see Merging).
  Acknowledging or resolving one never touches another.
- A person decides. **Link** shows the two incidents together (on both, with a timeline entry); **Not related**
  stops suggesting that pair; **Unlink** undoes either. All three are recorded under the person's name.
- Comparison never crosses organizations.

## What produces a suggestion

Two incidents must have **started within 30 minutes** of each other; nothing counts otherwise, whatever else they
share. Then the signals add up, medium (2) or weak (1), and a pair is suggested at 2 or more:

| Signal | Strength | When |
|---|---|---|
| dependency | medium | one service depends on the other (the dependency map) |
| indirect dependency | weak | one depends on the other through one or two other services |
| host | medium | both alerts name the same host, node or instance (port ignored) |
| namespace | medium | both alerts name the same namespace |
| change | medium | a change to something both depend on (or one is and the other depends on) was recorded up to 2 hours before the first of them |
| cluster | weak | both alerts name the same cluster |
| same service | weak | both are on the same service |

Labels are read from the alert's stored details: an Alertmanager `labels` object, or top-level keys of the details a
sender attached (`host`, `hostname`, `node`, `nodename`, `instance`, `namespace`, `cluster`). Values like `default`,
`localhost` and `kube-system` are ignored because they say nothing about where. Similar wording, by itself, is never a
signal: two unrelated services with the same title are not suggested.

A change to only one of two services says nothing about the other and is not used.

Each suggestion lists its reasons in words. At most ten are shown, strongest first. If you want fewer, link what you
agree with and dismiss the rest.

## Where

The **Possibly related** and **Linked incidents** cards on the incident page; `GET /api/v1/incidents/{id}/related`;
`PUT` and `DELETE /api/v1/incidents/{id}/related/{other}` (responders; automation tokens can read but not decide);
the `related` section of the context pack; and the `related_incidents` MCP tool.

## Merging

Linking shows incidents together. **Merging** goes one step further, and only a person can do it (a responder, from
the incident page, or `PUT /api/v1/incidents/{id}/merge` with `{"into": "<incident id>"}`; automation tokens cannot).
One incident, the *child*, is covered by another, the *primary*, so one page serves both.

What a merge does, and only this: **while the primary is open, the child's further escalation steps wait.** Both
incidents keep their own history, state, resolution and timeline, and each shows the other. A merge never resolves,
acknowledges or edits either incident, and it does not recall a notification already sent or queued.

What keeps it safe:

- **It ends by itself.** The moment the primary resolves, the child's waiting steps run, with a "merge ended"
  entry on its timeline. Undoing a merge (`DELETE /api/v1/incidents/{id}/merge`, the "Undo merge" button) does the
  same. Saying "Not related" about the pair, or unlinking it, also ends the merge. A step that was already being
  processed when the primary resolved is looked at again within a minute at the latest.
- **It never lowers urgency.** A high-urgency incident cannot be merged under a low-urgency one.
- **Only open incidents.** Both must be triggered or acknowledged. Merging into an incident that is not paging would
  silence the child, so it is refused.
- **No chains.** The primary cannot itself be merged, and a child cannot have others merged into it.
- **Each page still reaches the right people only if the primary's policy does.** The child's policy no longer pages
  anyone while the merge holds, so check that the primary's policy reaches the people the child's would have.
- Never across organizations.

## How well are the suggestions doing?

`GET /api/v1/related/report?days=90` summarizes what people decided about suggestions in your organization: how many
suggested pairs were linked (**accepted**) or marked not related (**dismissed**), the acceptance rate, how many pairs
people linked **by hand** that the rules had not suggested (what they miss), a breakdown by signal, and how many
merges were made and how many of those a person undid. Every decision stores the reasons the rules gave at the time, so this is measured on your own
incidents, not a benchmark. A signal that is mostly dismissed is noise and a high by-hand count is a miss: that is
the evidence to tune on.

## Not included

- **Semantic similarity of alert text** (phase 2) is not built. The full-text search used for
  [similar incidents](similar-incidents.md) could feed it, but it has not been evaluated on real data, and the issue
  asks for that before it ships.
- No evaluation on real incident data has been done by the project: the thresholds are chosen to err toward few
  suggestions. The report above is how you measure them on yours; tell us how it behaves.
- Merging holds the child's escalation only. It does not merge timelines, notes or alerts into one incident, and it
  does not move the child's responders onto the primary.

## Escalating or reassigning an incident

Responders can use **Escalate or reassign** on an open incident. The equivalent
API is `POST /api/v1/incidents/{id}/route`. Send a new UUID as `request_id` for
each action, reusing it for retries, and choose one of the following options.

| JSON field `kind` | `target_id` | Effect |
|---|---|---|
| `next` | omit | Run the next policy step immediately. Returns 409 if none remains. |
| `policy` | policy UUID | Switch to that policy and run its first step immediately. |
| `user` | responder UUID | Queue their notification plan. Restart the current policy after five minutes without acknowledgement. |

This clears acknowledgements and replaces pending pages and escalation timers.
A delivery already in progress may still arrive. Merged children must be
unmerged before routing independently.

## Coordinating the response

**Manage response** uses the same endpoint and request IDs. These actions
preserve the current policy step, timers, acknowledgement and pending pages.

| `kind` | Additional field | Effect |
|---|---|---|
| `responder` | `target_id` | Add a responder by UUID and page them using their notification plan, even when the incident is acknowledged. A fresh request ID pages them again. |
| `commander` | `target_id` | Assign command to a responder by UUID without paging them. Send an empty string to clear the assignment. |
| `priority` | `priority` | Set P1 through P5 independently of paging urgency. Send an empty string to clear priority. |

Incident detail includes `responder_ids`, `commander_id` and `priority` when set.

## Bulk acknowledgement and resolution

From **Incidents**, select individual incidents or all open incidents on the
current filtered page.
`POST /api/v1/incidents/bulk` accepts `{"action":"ack","ids":["…","…"]}` or
`resolve` with up to 100 IDs. The `results` object maps IDs to `acknowledged`,
`resolved`, `unchanged`, `not_found` or `invalid`. Repeating an acknowledgement
leaves its original expiry intact. Include a UUID as `request_id` and reuse it
on retries to protect against intervening changes such as reassignment.
For the same actor and incident, a replay returns `unchanged` and reusing the
ID for a different action returns `conflict`. Unexpected database failures roll back the
batch. Each changed incident has its own audit and timeline entry.
