# Latency baseline preview

A fixed latency limit misses a real slowdown on a fast endpoint (a 40 ms API that becomes 200 ms is still "under
500 ms") and trips every evening on an endpoint that is slow at its daily peak. The **latency baseline** learns what a
check's latency normally looks like and shows which hours fell outside it.

**This is a preview.** It reads history and shows what an adaptive alert would have flagged, next to a fixed limit
you type in. It raises no alert, pages nobody, and changes no check, objective or alert rule. Your existing fixed
limits and [SLOs](slos.md) are untouched. Turning a baseline into a live alert is not built yet; the point of the
preview is to let you judge whether it would be worth it on your own data first.

Open it on a check's page: **Latency baseline (preview) → Show preview**. Or call the API:

```
GET /api/v1/checks/{id}/latency-preview?days=21&sensitivity=3&fixed_ms=300
```

`days` is 8 to 60 (default 21), `sensitivity` 2 to 6 (default 3), `fixed_ms` optional. Any member can read it.

## How it decides

1. **Hourly means.** Latency is averaged per hour across all agents running the check, from raw results and the
   1-minute and hourly rollups. The current, unfinished hour is left out.
2. **Learning period.** The first **7 days** with results are used only for learning and are never judged. Nothing
   is flagged until a check has a week of history.
3. **Expected range.** For each hour, the earlier hours at the same *hour of the week* give a median and a robust
   spread (median absolute deviation, so a few wild hours in the past do not widen it). With fewer than 3 such hours
   it falls back to the *hour of the day* (needs 5). The range is the median plus or minus `sensitivity` spreads, and
   never narrower than 20% of the median or 5 ms, so a very steady endpoint does not flag ordinary jitter.
4. **Regular peaks are normal.** Because the comparison is with the same hour on earlier days or weeks, a peak that
   happens every evening is inside its own expected range.
5. **Only slow is flagged.** An endpoint getting faster is not an incident.
6. **A regression does not become normal while it happens.** A flagged hour is kept out of the hour-of-day profile,
   so the range does not climb to meet it; once the slowdown ends, the old range applies again and the check
   shows as recovered. A flagged hour is still remembered for its own hour of the week, so something that truly
   recurs (a weekend that is always slower) becomes expected after three such weeks. The flip side: a slowdown
   that lasts three weeks becomes the expected range for those hours.
7. **Windows.** Consecutive flagged hours form a window; three or more in a row are called *sustained*, one or two a
   blip. A window still flagged in the newest hour is *ongoing*.

Each flagged hour shows the observed latency, the expected range, what the range was based on, and the reason in
words.

## Sparse and missing data

An hour with **no results is missing** and an hour with **fewer than 3 results is sparse**. Neither is judged, neither
is learned from, and neither extends a window: silence is not evidence that a slowdown went on. They are counted in
the summary so you can see how much of the period was actually judged. A check with a long gap (an agent that was
offline) simply has fewer judged hours.

## Reading the comparison

With a fixed limit given, the summary splits the hours: flagged by both; **only by the baseline** (a slowdown the
fixed limit would have missed); **only by the fixed limit** (over the limit but normal for this endpoint: the
alerts a baseline would remove).

## Limits to know

- Averages include failed results, whose latency is usually zero or a timeout; a check that fails a lot has a muddy
  baseline. Use success-rate [SLOs](slos.md) for failures.
- A check whose latency is genuinely bimodal within an hour is summarised by its mean.
- Hours are UTC. The preview reads history from the tiers OpenDuty keeps, so very old data may be coarser.
- It needs a check that records latency (HTTP, TCP, ping, pushed results that send `latency_ms`).
