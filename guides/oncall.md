# On-call: overrides, shift swaps, calendar and reminders

The **On-call** page shows, for every schedule, who is on call now and the next 14 days of shifts.

## Rotation hours

Choose **Add rotation** to create a layer or **Edit hours** to change an existing layer. Leave the hours empty for continuous coverage. **Add window** starts with weekdays from 09:00 to 17:00. Select the days on which the window starts. A Friday window from 22:00 to 06:00 includes Saturday morning. Equal times cover a full local day.

The first handoff uses the time zone of your device. Each rotation can use an IANA zone such as `America/New_York` for subsequent daily or weekly handoffs and coverage windows. A blank zone inherits the schedule zone. During a clock change, skipped minutes have no coverage and repeated minutes are covered on both passes.

The rotation keeps advancing even outside its windows. For example, a two-person daily rotation still changes hands on Saturday and Sunday when only weekdays are selected. Overlapping windows on a layer combine. Later layers win where they overlap earlier layers. Overrides take precedence over all layers.

For follow-the-sun coverage, add one layer per region, each with its local time zone and hours. Review **Next 14 days** after saving. It marks gaps between shifts as uncovered. At those times the schedule has nobody to page. Include another escalation target for coverage gaps. Reminders use the resulting shifts.

### API

Send the following fields with a new layer, or replace its hours with `PUT /api/v1/schedules/{id}/layers/{index}/windows`. Read the zero-based indices and current hours with `GET /api/v1/schedules/{id}/layers`. Use an empty windows array to restore continuous coverage. An omitted or empty timezone on replacement resets the layer to the schedule zone.

```json
{
  "timezone": "Europe/Rome",
  "windows": [
    {"days": [1, 2, 3, 4, 5], "start": "09:00", "end": "17:00"},
    {"days": [6], "start": "10:00", "end": "12:00"}
  ]
}
```

Monday is 1 and Sunday is 7. A layer accepts up to 64 windows with minute precision. The start is inclusive and the end exclusive. Existing layers retain continuous coverage after migration 0066.

## Overrides (administrators)

An override puts one person on call for a window, whatever the rotation says. Use it for cover that
was agreed outside OpenDuty, or to take someone off a shift at short notice.

- **Add override** picks a member and a time range. The person must belong to the organization and
  the window must not lie entirely in the past. (To change time that has already begun, add an
  override that starts now.)
- Upcoming overrides are listed under the shifts, each with a button to remove it. Removing an
  override gives the time back to the rotation straight away.
- Overrides show up in the shift list with an **Override** badge.

API: `POST /api/v1/schedules/{id}/overrides`, `GET /api/v1/schedules/{id}/overrides`,
`DELETE /api/v1/overrides/{id}`, `GET /api/v1/schedules/{id}/shifts?from=&to=` (RFC 3339, at most 92
days, default the next 14).

## Shift swaps (every responder)

**Swap my shift** hands part or all of one of *your own* shifts to a colleague. Nothing changes until
they accept.

1. Pick the shift, the window inside it (part of a shift is fine), the colleague and an optional note.
2. The colleague sees the request at the top of their On-call page and can **Accept** or **Decline**.
   You can **Cancel** while it is still waiting.
3. On accept, OpenDuty checks again that you are still on call for the whole window (rotations and
   overrides can change after a request is made) and then writes an override for the colleague.
   If something changed, the accept is refused and nothing moves.

Rules: you can only swap time you really have, in the future, with a member other than yourself, for
at most 31 days, with at most 10 requests open at once. A request whose start time has passed shows
as **Expired** and can only be dismissed. Other people's requests are invisible to you; asking about
one returns "not found". OpenDuty does not message the colleague: they see the request when they open
the page, so tell them. API: `POST /api/v1/schedules/{id}/swaps`, `GET /api/v1/swaps`,
`POST /api/v1/swaps/{id}/accept|decline|cancel`.

## Calendar feed (everyone)

**My settings → Calendar** makes a secret address you can subscribe to in Google Calendar, Apple
Calendar or Outlook ("add calendar from URL"). It lists your shifts from the last 7 days to the end of
the planned horizon, one entry per continuous block, marked free (they do not make you look busy).

- The address is shown **once**, when you make it. OpenDuty keeps only a hash, so it cannot show it
  again. Lost it? Make a new one; the old address stops working at once. **Revoke** stops sharing.
- Anyone who has the address can read your shifts, so treat it like a password. It carries no login
  and shows nothing else.
- Calendar apps refresh feeds on their own schedule (often hours), so a change can take a while to
  appear there even though the feed is current.
- Someone who leaves the organization stops getting a feed.

## Shift reminders (everyone)

**My settings → Shift reminders** sends you a short message a set time before a shift begins, from
15 minutes to 2 days ahead, over the contact method you choose.

- Channels: email, SMS, ntfy, Pushover, Telegram or Slack. Phone calls and app pushes are kept for
  pages. A reminder is plain text with a link to the On-call page: no acknowledge buttons, never
  high urgency, so nothing rings through or repeats.
- The times in the message use your time zone.
- You are reminded once per shift. A shift that simply continues your previous one on the same
  schedule is not announced again; a handoff from a colleague, or a shift on a different schedule,
  is.
- Choosing a contact method here lets this organization use it for reminders, the same as using it in
  a notification rule. It does not open your other contact methods to the organization.
- Reminders are queued by a timer that runs every minute, so one can arrive up to about a minute
  after the lead time begins. If a shift is swapped away after its reminder was sent, the reminder is
  not recalled.
- Reminders are not counted as pages in [analytics](analytics.md).

API: `GET|PUT|DELETE /api/v1/me/shift-reminder`, `GET|POST|DELETE /api/v1/me/ical`.
