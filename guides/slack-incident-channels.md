# Slack incident channels

OpenDuty can open a Slack channel for each qualifying incident, so responders find one shared room without waiting
for someone to create it. The room is a convenience. It never delays or replaces a page.

## What happens

1. An administrator opts a **service** in (Services, *Edit*, *Slack incident channel*) and picks which incidents
   qualify: **High urgency only** (the default) or **Any urgency**.
2. When an incident of that service starts paging, OpenDuty queues the channel in the same moment. The Slack calls are
   made afterwards by the timer worker, so Slack being slow, down or misconfigured cannot hold up escalation.
3. The channel is named `inc-<first 8 characters of the incident id>-<service slug>`. It is public, and the incident
   page links to it.
4. The first message carries the incident, a link back to OpenDuty and the service's runbook link when there is one.
5. When the incident resolves, a *Resolved* message is posted to the same channel. The channel is not archived.

An incident that resolves before its channel was made never gets one. Incidents already open when you opt in are not
given one. A held incident (maintenance or an upstream outage) gets its channel when it starts paging.

## What is shared

The channel gets: the incident title, its urgency, the service name and slug, a link to the incident in OpenDuty, and
the runbook link. It never gets alert payloads, evidence, notes, the resolution note, or who was paged. The title
comes from the alert, so write alerts you are happy to see in a Slack channel. Slack markup in a title is escaped, so
a title cannot mention a whole workspace.

## Set it up

1. Create a Slack app (or use the one from [Slack chat-ops](slack-chatops.md)) and add these **bot token scopes**:
   `channels:manage` (create public channels), `channels:read` (find a channel that already exists) and `chat:write`
   (post). Install it to the workspace.
2. Set `OPENDUTY_SLACK_BOT_TOKEN` to the **Bot User OAuth Token** (`xoxb-...`) on every OpenDuty process that runs the
   API or the timer role. The API refuses to opt a service in without it; the timer worker makes the channels.
3. Opt services in.

`OPENDUTY_SLACK_API_URL` overrides `https://slack.com/api` (for a proxy or a test double).

This works on a single-organization install. With `OPENDUTY_MULTI_TENANT=true` it is off: one workspace token cannot
serve several organizations.

## When Slack does not cooperate

| | What OpenDuty does |
|---|---|
| Slack is down, slow, or rate limits | retries with backoff (15 seconds, doubling, up to 15 minutes; Slack's `Retry-After` is obeyed), six tries |
| The token is refused, or a scope is missing | does not retry, because retrying cannot help: the room is marked **failed** with the reason and what to change |
| The answer to *create* was lost | the next try finds the channel it already made by its name and carries on; there is never a second channel |
| Two workers race | the room's row is locked; one makes the channel and posts once |
| Resolved posts twice | it does not: the room remembers what it has posted |

A failure is visible: the incident page shows a banner with the reason, a **Try again** button for responders, and a
*Slack channel could not be created* entry on the timeline. After you fix the app, press the button: it continues from
where it stopped, reusing a channel that was already made.

## API

- `PATCH /api/v1/services/{id}` takes `incident_room` (true/false) and `incident_room_urgency` (`high` or `any`).
  Administrators only. `GET /api/v1/services` reports both, and `slack_rooms_available`.
- `GET /api/v1/incidents/{id}` includes `room` (`state`, `channel`, `url`, `error`) when the incident has one.
- `POST /api/v1/incidents/{id}/room/retry` tries again for a failed room.

## Not included

Nobody is invited automatically; people join the public channel from the link. Private channels and archiving after
resolution are not supported.
