# External checks: bring your own monitor

Sometimes the thing you want to watch is not something an agent can probe: a nightly backup, a data pipeline,
a certificate renewal job, a queue depth, a business metric. An **external check** lets any script, cron job
or function report the result itself. OpenDuty never runs your code; it only receives the answer.
Writing a plugin? The full reference, with recipes and testing, is in [Building plugins](building-plugins.md).

1. **Checks → New check → Pushed result.** Give it a name, the service that owns it, and **how often you expect
   a result** (30 seconds to 24 hours).
2. Copy the token shown. It is shown once, belongs to that check, and can only post results to it.
3. Post results from wherever your code runs.

```sh
curl -X POST https://duty.example.com/api/v1/checks/$CHECK_ID/result \
  -H "Authorization: Bearer $CHECK_TOKEN" \
  -d '{"status":"ok","message":"backup finished","latency_ms":734000,"details":{"bytes":18203311}}'
```

| Field | | |
|---|---|---|
| `status` | required | `ok`, `warning` or `critical` |
| `message` | optional | at most 500 characters. Shown on failures and in the incident |
| `latency_ms` | optional | 0 to 600000, drawn on the check's history |
| `details` | optional | a JSON object of at most 4096 bytes, stored with the result. Secret-looking keys and values are redacted |

## What each status does

- **`ok`**: the check is up. Any open incident for it is resolved.
- **`warning`**: a low-urgency incident ("has a warning"). A later `ok` resolves it.
- **`critical`**: a high-urgency incident ("is critical"). If it was a warning, the warning is resolved into it.
- **Silence**: if no result arrives for **twice the expected interval**, the check goes down with "has not
  reported for …". A check that has never reported counts from when it was created. The next `ok` resolves it.
  A disabled check is never called silent.

Results can be posted at most once a second per check (`429` with `Retry-After: 1` otherwise).
The answer is `{"state": "up" | "partial" | "down"}`.

## Examples

A cron job that reports its own exit code:

```sh
#!/bin/sh
if /usr/local/bin/backup.sh; then s=ok; m="backup finished"; else s=critical; m="backup failed (exit $?)"; fi
curl -fsS -X POST "$URL" -H "Authorization: Bearer $TOKEN" -d "{\"status\":\"$s\",\"message\":\"$m\"}"
```

A script that adapts a Nagios-style plugin (exit 0 ok, 1 warning, anything else critical):

```sh
out=$(/usr/lib/nagios/plugins/check_disk -w 20% -c 10% -p /); code=$?
case $code in 0) s=ok;; 1) s=warning;; *) s=critical;; esac
curl -fsS -X POST "$URL" -H "Authorization: Bearer $TOKEN" -d "$(printf '{"status":"%s","message":"%s"}' "$s" "$(echo "$out" | head -1 | tr -d '"')")"
```

## Pause or delete

Pause a check you do not want to run for a while with `PATCH /api/v1/checks/{id}` and `{"enabled": false}`: it
stops taking results, any open incident for it is resolved, and it will not alert on silence. Resume with
`{"enabled": true}`; the silence clock starts again from that moment. `DELETE /api/v1/checks/{id}` removes the
check and all of its results for good (refused while an SLO still uses it). Both need the manage role and are
in the audit log.

## Tokens

Rotate a token with `POST /api/v1/checks/{id}/rotate-token` (needs the manage role). The old token stops working
at once. Only a hash is stored, so a lost token cannot be shown again, only replaced.

## Limits

- An external check takes no agents, labels, config or credentials, and does not run from hosted locations.
- It has one source, so there is no quorum: one `critical` is an outage.
- Anything that can reach your OpenDuty over HTTPS can post: put the token in your secret store.

To watch a page the way a visitor uses it, with a real browser and a screenshot of the failed step, see [browser journeys](browser-journeys.md).

To run Nagios-style plugins you already have without writing glue, see the [plugin runner](plugin-runner.md).
