# SLOs: error budgets and burn-rate alerts

A plain "is it up" check tells you when something is down. An SLO says how reliable it has to be over time, and alerts on how fast you are using up the allowance, so a problem that clients notice pages even when no single threshold was crossed.

## What an objective is

An objective belongs to one check and has:

- a **target**, a percentage from 90 up to (not including) 100, for example `99.9`;
- a **window**: 7, 14, 28 or 30 days, rolling.

Every probe result of the check, from every agent, is one event. A result is *good* when the check passed. The **achieved** level is good events over all events in the window. The **error budget** is what the target allows to fail: at 99.9% over 100,000 events, 100 failures. *Budget left* is how much of that is unspent, and goes negative when overspent.

Latency objectives use the check itself: a response slower than the check's `max_response_ms` (or `max_ttfb_ms`) counts as a failure. "99% of requests under 5 seconds" is a check with `max_response_ms: 5000` and a 99% objective.

## Burn-rate alerts

*Burn rate* is how many times faster than allowed the budget is being spent: 1x uses exactly the whole budget over the whole window, 14.4x uses 2% of a 30-day budget in an hour.

Two alerts, each needing two time spans to agree (so a burn that has already stopped does not page):

| Alert | Spans | Threshold | Incident |
|---|---|---|---|
| Fast burn | last hour and last 5 minutes | 2% of the budget per hour (14.4x for a 30-day window) | high urgency, critical |
| Slow burn | last 6 hours and last 30 minutes | 5% of the budget per 6 hours (6x for a 30-day window) | low urgency, warning |

Thresholds scale with the window: a 7-day objective pages at 3.36x and 1.4x. Either alert also needs at least **3 failed events** in its longer span; without that, one failed probe a minute against a 99.9% objective would look like a 17x burn.

A fast burn replaces an open slow one. The incident is raised once when the level changes and resolved when the burn stops. If someone resolves it by hand while the burn continues, it is not raised again until the burn has stopped and come back. Objectives are evaluated once a minute, and immediately when you change one. Pausing or deleting an objective resolves its incident.

## Using it

Under **SLOs** in the app, or through the API (managers create and change; anyone can read):

```
GET    /api/v1/slos                 (optional ?check_id=)
POST   /api/v1/slos                 {"check_id": "...", "name": "Checkout availability", "target": 99.9, "window_days": 30}
PATCH  /api/v1/slos/{id}            any of name, target, window_days, enabled
DELETE /api/v1/slos/{id}
```

Each objective comes back with its numbers (`sli`, `budget_remaining`, `burn_1h`, `burn_6h`, the thresholds, and the alert currently up). With no data yet, the numbers are `null`, never 100%.

## Limits

- Events are summed over all agents. A region with its own network problem counts against the objective, which is usually what you want; there is no per-region objective yet.
- Planned maintenance windows are **not** excluded: failures during them count.
- Long windows use stored rollups, so an hourly bucket only counts once it lies wholly inside the window; the edge can be off by up to an hour of a 30-day window.
- An objective covers one check. There are no composite objectives across checks and no reports or history of past budget.
- At most 200 objectives per organization. Deleting a check deletes its objectives.

To see whether a learned latency range would beat a fixed limit on your own history, see the [latency baseline preview](latency-baseline-preview.md).
