# Slack chat-ops

Acknowledge, snooze and resolve incidents from Slack, and list what is open, without opening
OpenDuty. Everything runs as **you**: your OpenDuty account, with your role.

## What you get

- The **Acknowledge**, **Snooze 1h** and **Resolve** buttons on an incident message (the `slack_dm`
  contact method; see [integrations](integrations.md)).
- A slash command, `/openduty`:

| | |
|---|---|
| `/openduty list` | open incidents in every organization you belong to, most urgent first, each with a short id |
| `/openduty ack <id>` | acknowledge |
| `/openduty snooze <id>` | snooze for an hour |
| `/openduty resolve <id>` | resolve |
| `/openduty link` / `unlink` | connect or disconnect your Slack account |
| `/openduty help` | this list |

`<id>` is the 8-character id `list` shows, or any longer start of the incident id. A reference
that matches more than one incident is refused rather than guessed. Replies are visible only to you.

## Set it up

1. Create a Slack app and give it **Interactivity** and a **slash command** `/openduty`. Point both
   *Request URL*s at `https://<your instance>/webhooks/slack`. It is one endpoint for both.
2. Copy the app's **Signing Secret** into `OPENDUTY_SLACK_SIGNING_SECRET` on the `openduty` service.
   Without it every Slack request is refused, and Settings shows no Slack card.
3. Each person links their account once: type `/openduty link` in Slack, then enter the code it
   shows (`ABCD-EFGH`, valid 10 minutes, usable once) under **Settings, Slack** in OpenDuty. Needing
   both ends is the proof that the Slack account and the OpenDuty account are the same person.

Until someone has linked, a button press or command answers with how to link, and does nothing else.

## What is checked

- **Signature.** Every request carries Slack's HMAC signature of its body and a timestamp. A wrong
  signature, or a timestamp more than five minutes off, is refused with 401.
- **Replay.** A request that verifies is accepted **once**: its signature is remembered, so a captured
  copy sent again inside the five minutes is refused with 401 too. The memory is in Postgres, so it holds
  across several `openduty` instances, and is cleared after 15 minutes.
- **Who is acting.** Never taken from the request. Slack's workspace id and member id are only the key
  to the link you made; the action then runs with that account's role in the incident's own
  organization. A viewer's button press is refused even on a message sent to somebody else, and a person
  in two organizations acts in the right one.
- **Alert text** is escaped before it is shown, so an alert titled `<!channel>` cannot ping a channel.
- **Timeline.** Each action appears on the incident as done by `slack:<your Slack name>`, and the
  incident records you as the one who acknowledged or resolved it.

The buttons' signed tokens say *which incident and which action* and expire; who they were issued to is
ignored, because a message in a channel is pressed by whoever is there.

## Limits

- Slack's **incoming webhooks** (what `slack_dm` uses) post into a fixed channel or DM; OpenDuty
  does not edit the message afterwards, so it still shows its buttons after someone acted. A second
  press says the incident is already handled.
- One instance serves one Slack app (one signing secret), though that app may be installed in several
  workspaces; a link is per workspace.
- `/openduty list` shows at most 25 open incidents per organization and 15 lines.
- Commands act on incidents; they cannot create, reassign or edit them.
- A Slack account links to one OpenDuty account at a time: linking again moves it.
- Tested against signed requests built the way Slack builds them, not yet against a live Slack workspace.
