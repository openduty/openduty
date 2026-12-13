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

## What the message looks like afterwards

When a button press goes through, OpenDuty replaces the message you pressed it on. The buttons are gone, only
**Open** remains, and a line under the headline says what happened, who pressed it and when:

> 🚨 **HIGH** — checkout is down
> ✅ **Acknowledged**, pressed by @alex at 14:03

It reads *Acknowledged*, *Snoozed for 1 hour* or *Resolved*. If the incident was already resolved when someone
pressed a button on an old message, the message says **Already resolved** (or **Already handled**) instead of
claiming the press did it. Nothing is replaced when nothing was done: an unlinked person, a viewer, or an expired
button gets a private reply and the message keeps its buttons.

This uses the `response_url` that Slack sends with every button press, so it needs no bot token or extra scope. It
is best effort and never decides the outcome: if Slack does not accept the update within two seconds, the action
has still happened and you get the result as a private reply.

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

- Slack's **incoming webhooks** (what `slack_dm` uses) cannot be edited later, so the message is only replaced when
  the action is taken **with its own buttons**. If the incident is acknowledged or resolved somewhere else (the
  OpenDuty web app, a phone, another channel, an automatic resolve), the message keeps its buttons. Pressing one
  then says the incident is already handled, and replaces the message with that state.
- Only the message you pressed is replaced. If the same alert was sent to several channels or people, the other
  copies are not touched.
- Slack lets a response URL be used for 30 minutes and up to five times; after that the press still works but the
  message is not updated.
- One instance serves one Slack app (one signing secret), though that app may be installed in several
  workspaces; a link is per workspace.
- `/openduty list` shows at most 25 open incidents per organization and 15 lines.
- Commands act on incidents; they cannot create, reassign or edit them.
- A Slack account links to one OpenDuty account at a time: linking again moves it.
- Tested against signed requests built the way Slack builds them, and the message update against a mock of Slack's `response_url` endpoint (replace flag, no buttons, escaping, failures, redirects, non-Slack URLs). **Not yet against a live Slack workspace**, so the exact rendering of the status line there is unverified.

To have OpenDuty open a channel for each incident, see [Slack incident channels](slack-incident-channels.md).
