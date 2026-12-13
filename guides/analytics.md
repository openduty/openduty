# Analytics

**Analytics** in the sidebar answers three questions over a period you choose (last 24 hours, 7, 30
or 90 days, or a custom range of dates, up to 366 days):

1. **How fast do we respond?** Mean and median time to acknowledge and to resolve.
2. **Where do alerts come from?** Alerts received and incidents opened, per service and per day.
3. **Who carries the pager?** Per person: incidents that paged them, how many first reached them at
   night, what they acknowledged and resolved, and hours on call.

Everything is computed from data OpenDuty already keeps. Nothing is collected for this page, and any
member can open it (`GET /api/v1/analytics`).

## What is counted

- **Incidents** are counted by when they *started* inside the period.
- **Time to acknowledge** is from the incident starting to its first acknowledgement, over incidents
  that were acknowledged. **Time to resolve** is from starting to resolution, over resolved incidents.
  An incident still open is in neither until it finishes, so a long outage shows up in the averages
  only after it ends. Mean and median are both shown, because one very long incident drags a mean.
- **Only incidents that paged someone when they started are averaged.** Incidents held for planned
  maintenance, and incidents parked as flapping, are counted in the totals but left out of the
  averages: their clock would measure the quiet period, not a response.
- **Alerts** are alerts that asked for attention (new or repeated triggers). Resolve and
  acknowledge messages are not alerts. An alert dropped by an [alert rule](alert-rules.md) still
  counts as received, so the ratio of alerts to incidents shows how much noise your rules remove.
  Alerts routed to another service are counted on that service.
- **Days** in the chart are UTC days.

## Per person

- **Incidents paged** counts each incident once per person, however many channels (SMS, push, email)
  reached them. Only notifications that were actually delivered count.
- **First paged at night** counts incidents whose *first* delivered notification to that person
  arrived between 22:00 and 08:00 **in their own time zone** (set in My settings; an unknown zone is
  treated as UTC).
- **Acknowledged** and **Resolved** count incidents the person did it to; an alert source clearing
  itself is nobody's work.
- **Hours on call** are schedule shifts that have already happened in the period, clipped to it. Time
  covered by several schedules at once counts once. Shifts are only known from when a schedule was
  set up, so earlier periods understate.

This is workload information about colleagues. Everyone in the organization can see it; if that is
not what you want for your team, say so in an issue.

## API

```
GET /api/v1/analytics?days=30
GET /api/v1/analytics?from=2026-06-01T00:00:00Z&to=2026-07-01T00:00:00Z
```

`days` (1 to 366) means "up to now"; otherwise give `from` and `to` as RFC 3339 times (defaults: the
last 30 days). The reply has `summary`, `daily`, `services` and `people`. Durations are in seconds, and
an average with nothing to average is `null` rather than zero.

For a weekly digest that adds repeats, error budgets and after-hours load, see the [weekly reliability report](weekly-reliability-report.md).
