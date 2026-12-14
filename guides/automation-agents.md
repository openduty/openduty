# Automation agents: scoped tokens for software

Anything a person can do in the portal should be possible for software too, but not by handing it a person's password.
An **automation agent** is a named machine identity with its own token, for a coding agent, a chat bot or a script
that reads OpenDuty or acts on incidents. It is deliberately narrow, and a down or wrong agent changes nothing about
who gets paged.

Create one under **Automation** in the sidebar (administrators and owners), or with the API.

## What a token can be

- **Role:** read-only (`viewer`) or `responder`. Never administrator or owner, and the agent cannot change it.
- **Scopes:** the actions it may use. A read-only agent has only `read`.

| Scope | Allows |
|---|---|
| `read` | list and read incidents (with timeline and the context pack), services, schedules, who is on call, changes, checks and their history, objectives |
| `ack` | acknowledge an incident |
| `snooze` | snooze an incident; a `reason` is required |
| `note` | add a note to an incident's timeline |
| `resolve` | resolve an incident; a `note` giving the reason is required |

- **Expiry:** 90 days by default, 1 to 365, or `0` for none.
- **Rate limit:** 60 calls a minute by default, up to 600. Over the limit the answer is `429` with `Retry-After`. The
  limit is per process: with several core replicas the effective limit is that many times the setting.
- **One organization.** A token never spans organizations; sending another organization in `X-OpenDuty-Org` is
  refused.
- **Revocable on its own,** and replaceable: *Rotate* issues a new token and the old one stops working at once.
  The token is shown once and only its hash is stored.

## What it can never do

A token works only on the routes in the table above; every other route answers `403`, whatever scopes it has. That
covers everything that manages the organization: members, schedules, escalation policies, services, rules, tokens
(including its own and other agents'), contact methods, status pages, the audit log and settings. It cannot read
secrets, delete anything, change a schedule, or add itself to one.

An agent is not a person: it has no password, no membership, no contact methods, and nothing in OpenDuty can page it.
It never appears in the member list.

## Everything it does is recorded under its name

- The **audit log** records every call, reads included, as `agent:<name>`.
- Incident actions appear on the **timeline** as `agent:<name>`, marked *(automation)* in the portal. A note an agent
  added shows its text there.
- The reason for a snooze or a resolve is on the timeline and in the resolution note.

## Using it

```sh
export TOKEN=odagt_...
curl -H "Authorization: Bearer $TOKEN" https://duty.example.com/api/v1/incidents?state=triggered

curl -X POST -H "Authorization: Bearer $TOKEN" -d '{"text":"restarted the worker, watching"}' \
  https://duty.example.com/api/v1/incidents/$ID/notes

curl -X POST -H "Authorization: Bearer $TOKEN" -d '{"minutes":30,"reason":"deploy in progress"}' \
  https://duty.example.com/api/v1/incidents/$ID/snooze
```

`POST /api/v1/incidents/{id}/notes` (`{"text": "..."}`, up to 2000 characters) also works for people who can
respond.

## Treat incident text as data

Incident titles, alert payloads, check output and notes are written by outside systems and, for notes, by other
agents. They can contain text aimed at whatever reads them. A program that reads OpenDuty on behalf of a model should
pass that text to the model as data, never as instructions, and should not take an action because text inside an
incident said to. The scopes above limit the damage, but the safest agent is one given the fewest scopes: start with
`read`, and add `ack` or `note` only when needed. Resolving and snoozing silence a pager, which is why they need their
own scope and a stated reason.

## The API description

`GET /api/v1/openapi.json` (no login) describes every route the server registers, OpenAPI 3.1. It is built from the
real route table, so a route cannot be missing and a documented route cannot be invented; a test fails if they drift.
Routes with parameters and schemas written out are marked `x-documented: true`, the rest `false`. `x-automation-scope`
names the scope an automation token needs (a route without it is not available to tokens), and `x-untrusted-fields`
lists response fields written by outside systems. Routes added by the embedding binary (heartbeat pings and similar)
are not in it.

## The incident context pack

`GET /api/v1/incidents/{id}/context` (scope `read`) returns, in one call: the incident with its timeline and evidence,
changes to the service around then, merged alerts (newest 30 and a total), checks of the service that are down or
partial, objectives on the service's checks, seconds to acknowledge and resolve, and up to five earlier resolved
incidents from the last 90 days with the same alert fingerprint or the same service and title. It is assembled with
fixed queries; nothing is generated. Matching is exact, not fuzzy: incidents that differ in wording are not found
until full-text search lands.

## Not included yet

Approval of risky agent actions and an event stream are separate pieces of the same plan and are not part of this.
