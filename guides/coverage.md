# Schedule coverage windows

In **On call**, add a rotation and enable **Limit coverage by day and time**.
Select the days on which coverage starts and set the start and end times in
the schedule's time zone. Leave the option off for continuous coverage.

For example, use a lower layer for overnight responders and add a higher
weekday layer for daytime responders. Outside the weekday window the lower
layer takes over. Without a lower layer, there is a gap. Overrides still take
precedence. Rotation handoffs keep advancing while a layer is inactive.

`POST /api/v1/schedules/{id}/layers` accepts up to 14 windows. The following
example covers Monday through Friday from 09:00 inclusive to 17:00 exclusive.
Replace the user IDs and handoff instant for your schedule.

```json
{
  "rotation_kind": "weekly",
  "handoff_at": "2026-01-05T08:00:00Z",
  "users": ["<first-user-id>", "<second-user-id>"],
  "windows": [{"days": [1, 2, 3, 4, 5], "start": "09:00", "end": "17:00"}]
}
```

Sunday is 0 and Saturday is 6. A Friday 22:00–06:00 window ends on Saturday.
Equal start and end times cover one local day. Windows combine by union.
During clock changes, repeated local minutes are covered twice and skipped
minutes have no duration. An omitted or empty array preserves 24/7 coverage.
