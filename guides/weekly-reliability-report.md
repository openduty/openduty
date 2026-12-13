# Weekly reliability report

A short, evidence-based answer to *where should we spend our limited reliability time this week?* It is built from
data OpenDuty already keeps, with plain arithmetic: the same data gives the same report, and **no AI model is
involved anywhere**. Open it any time under **Weekly report** in the sidebar, or have it emailed every week.

It extends [Analytics](analytics.md): analytics answers "how are we doing over a period I pick"; the report adds
what repeats, what burns your error budgets, and how much of the load landed outside working hours, with the
denominators and the gaps spelled out.

## What it says

1. **The period in numbers.** Alerts, incidents and pages sent, each compared with the period of the same length
   before it, plus the median time to acknowledge and to resolve with the number of incidents they cover.
2. **Where the pages came from.** Per service: pages, alerts, incidents, and its share of *all pages*, shown as
   "N pages (X% of M)". A short note appears only when the numbers support it.
3. **What keeps coming back.** The same title on the same service at least three times in the period, with how
   often it happened the period before and links to the five newest incidents.
4. **Error budgets.** Each enabled [SLO](slos.md) read at the end of the period: success rate against target, budget
   left, failures out of events. Least budget left first. An objective with no results says so; it is never shown as
   a perfect score.
5. **After hours.** Pages that started between 22:00 and 08:00, or on a weekend, in the report's time zone.
6. **What this does not cover** and **how the numbers are made**, in the report itself.

## High volume is not noise

A service that pages 40 times because it is failing 40 times is a reliability problem, not a noisy one, and
treating it as noise would hide the thing most worth fixing. So the report keeps them apart:

- *Volume* is shown as a share of all pages.
- *Cleared on their own* counts pages that resolved within 10 minutes, were never acknowledged, and had no person
  acknowledge or resolve them. When at least half of a service's pages (and at least five) did that, the report
  says "likely noise (not confirmed)". **OpenDuty cannot confirm that a page was noise**: nobody marks it, so the
  wording stays a hint.

## Who gets it

- **An administrator turns it on** (day, hour and time zone, for the whole organization). Off by default.
  Switching it on starts from now: the first report is the next one that comes due, not a catch-up.
- **Each member chooses** whether to receive it and at which email address (My settings has your addresses). Only
  email: the report is long.
- **The report holds counts only.** No person is named anywhere in it. Per-person load is on the page for
  administrators and owners who tick *Show load per person* (the API asks for `include_people=true`), and is never
  in the emailed report.
- **Send me one now** emails you the last seven days, so you can see what the weekly one looks like.

Teams are not a concept in OpenDuty yet, so the report is per organization.

## When it is sent

The timer looks at the clock every 10 minutes, so the report goes out within about 10 minutes after the chosen
hour. The period is the seven days ending at that moment, **measured on the wall clock in the chosen time zone**:
a week that contains a daylight-saving change is 167 or 169 hours long and still starts and ends at the same
local time. Periods are half-open, so an incident that starts at the exact end belongs to the next report.

If OpenDuty was down when a report was due, it sends one report, for the latest week, when it comes back; it does
not send one for every missed week. The same person and period never get two emails. Delivery uses the normal
notification queue: a failing mail server is retried with backoff, and a permanent refusal is recorded. Someone
who has left the organization receives nothing.

## API

```
GET  /api/v1/reports/reliability                         # the last 7 days up to now, any member
GET  /api/v1/reports/reliability?from=2026-06-01T00:00:00Z&to=2026-06-08T00:00:00Z&tz=Europe/Berlin
GET  /api/v1/reports/reliability?include_people=true     # administrators and owners
GET  /api/v1/reports/reliability/settings                # schedule, and whether you are subscribed
PUT  /api/v1/reports/reliability/settings                # administrators: enabled, weekday (0 is Sunday), hour, time_zone
PUT  /api/v1/me/reliability-report                       # {"contact_method_id": "..."}: an email address of yours
DELETE /api/v1/me/reliability-report
POST /api/v1/reports/reliability/send-to-me
```

A period is at most 92 days. The reply has `report` (structured), `text` (the email body) and, when asked and
allowed, `people`.

## Not included yet

- **Corrective actions and recurrence reviews.** Overdue actions and reviewed recurrence links need features
  OpenDuty does not have yet; the report says so instead of leaving a gap.
- **Per check.** Pages are counted per service; an incident raised by a check counts on the service the check
  belongs to.
- **Model-written recommendations.** None. If they are ever added they will be optional, off by default, cite the
  numbers above, and never change schedules, thresholds or assignments.
