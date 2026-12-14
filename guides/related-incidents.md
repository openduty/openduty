# Possibly related incidents

Cascading failures raise many incidents. OpenDuty can suggest that some of them belong together, so a responder
sees them side by side. It only **suggests**. A wrong automatic merge can hide a real, separate problem, which is the
worst thing a pager can do, so:

- **Nothing is merged, silenced, delayed or re-routed.** Every incident pages by its own policy whether or not it is
  suggested, linked or dismissed. Acknowledging or resolving one never touches another.
- A person decides. **Link** shows the two incidents together (on both, with a timeline entry); **Not related**
  stops suggesting that pair; **Unlink** undoes either. All three are recorded under the person's name.
- Comparison never crosses organizations.

## What produces a suggestion

Two incidents must have **started within 30 minutes** of each other; nothing counts otherwise, whatever else they
share. Then the signals add up, medium (2) or weak (1), and a pair is suggested at 2 or more:

| Signal | Strength | When |
|---|---|---|
| dependency | medium | one service depends on the other (the dependency map; direct only) |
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

## Not included

- **Merging** (one page for several incidents) is not built. Linking is the safe half; merging needs its own care
  about history and urgency and should wait until linking shows it is wanted.
- **Semantic similarity of alert text** (phase 2) is not built. The full-text search used for
  [similar incidents](similar-incidents.md) could feed it, but it has not been evaluated on real data, and the issue
  asks for that before it ships.
- No evaluation on real incident data has been done: the thresholds are chosen to err toward few suggestions, and are
  untested against anyone's real history. Tell us how it behaves.
