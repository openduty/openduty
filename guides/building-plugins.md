# Building plugins

A **plugin** is anything outside OpenDuty that watches something and tells OpenDuty the result. You write it in
whatever language you like, run it wherever you like, and OpenDuty turns what it reports into state, incidents
and history. OpenDuty never runs your code, never connects into your network for it, and never needs to know
how it works. That is the whole design: **a plugin is a program plus one HTTP call**.

This guide is the full reference. If you only want the five-minute version, read
[External checks](external-checks.md) first.

- [Choosing the right mechanism](#choosing-the-right-mechanism)
- [Quick start](#quick-start)
- [The contract](#the-contract)
- [How OpenDuty interprets results](#how-openduty-interprets-results)
- [Designing a good plugin](#designing-a-good-plugin)
- [Recipes](#recipes): shell, cron wrapper, Nagios plugins, Python, Node, Go, Kubernetes, GitHub Actions, AWS Lambda
- [Testing your plugin](#testing-your-plugin)
- [Security](#security)
- [Troubleshooting](#troubleshooting)
- [Limits](#limits)
- [What is coming](#what-is-coming)

## Choosing the right mechanism

| You want to... | Use | Why |
|---|---|---|
| Know that a scheduled job **ran at all** | [Heartbeat](heartbeats.md) | One URL to ping. No status, just "it happened". |
| Know that a job ran **and whether it succeeded**, or watch a value you compute yourself | **External check** (this guide) | You decide ok, warning or critical and say why. |
| Probe a public or internal service on a schedule (HTTP, TCP, TLS, DNS, ping, SMTP, gRPC, Postgres, Redis, domain expiry, machine usage) | A built-in check on an [agent](agents.md) or a [hosted location](hosted-locations.md) | Already written, with quorum across locations. |
| Send an alert from a system that already alerts | An [integration](integrations.md) | Alerts, not checks. |
| Record that something changed (deploy, config, flag) | [Change events](changes.md) | Context, not an alert. |

Rule of thumb: if you can express the outcome as **ok / warning / critical plus a sentence**, write an external
check. If you cannot decide the outcome in your own code, you want an alert integration instead.

## Quick start

1. In the app, **Checks → New check → Pushed result**. Name it, pick the owning service, and set **how often you
   expect a result** (30 seconds to 24 hours). Copy the token that is shown. It is shown once.
2. Find the check's id (the URL in the dialog contains it, or `GET /api/v1/checks`).
3. From your job:

```sh
curl -fsS -X POST "https://duty.example.com/api/v1/checks/$CHECK_ID/result" \
  -H "Authorization: Bearer $CHECK_TOKEN" \
  -d '{"status":"ok","message":"nightly export finished","latency_ms":734000}'
```

The answer is `{"state":"up"}`. That is a working plugin.

You can create the check from code too, which is how you would ship a plugin that sets itself up:

```sh
curl -fsS -X POST https://duty.example.com/api/v1/checks \
  -H "Authorization: Bearer $USER_TOKEN" \
  -d '{"service_id":"<service id>","name":"nightly export","kind":"external",
       "target":"cron on etl-01","interval_seconds":86400}'
# -> {"id":"…","result_token":"odchk_…","result_url":"https://duty.example.com/api/v1/checks/…/result","stale_after_seconds":172800}
```

`target` is a free-text note (at most 200 characters, one line) saying where results come from. It is shown in the
checks list. `interval_seconds` must be between 30 and 86400 and defaults to 300.

## The contract

### Authentication

Every result is authenticated by the check's own token, sent as `Authorization: Bearer odchk_…` (the
`X-OpenDuty-Token` header also works). The token:

- belongs to exactly one check and can post results to **only** that check;
- cannot read anything, list anything, or change anything;
- is stored only as a hash. If you lose it, rotate it (below). It cannot be shown again.

A user's login token, a service ingest token or another check's token is rejected with `401`.

### Post a result

```
POST /api/v1/checks/{check_id}/result
Authorization: Bearer <check token>
Content-Type: application/json
```

| Field | Required | Type | Rules |
|---|---|---|---|
| `status` | yes | string | `ok`, `warning` or `critical` (case-insensitive) |
| `message` | no | string | at most 500 characters. Truncated for storage and redacted. Shown on failures and in the incident |
| `latency_ms` | no | integer | 0 to 600000. Drawn on the check's history |
| `details` | no | JSON object | at most 4096 bytes. Stored with the result. Secret-looking keys and values are redacted |

The request body may not exceed 1 MiB (`413` otherwise), but a `details` object over 4096 bytes is rejected with
`400` long before that.

Timestamps are **server time** at the moment the result arrives. You cannot back-date or schedule a result.

### Responses

| Status | Meaning | What to do |
|---|---|---|
| `200` | Recorded. Body: `{"state":"up"\|"partial"\|"down"}`, the check's state afterwards | Nothing |
| `400` | The body is invalid. The message says which field | Fix your code; do not retry unchanged |
| `401` | Unknown token, wrong check, or the check is disabled | Check the id and token; rotate if lost |
| `413` | Body larger than 1 MiB | Send less |
| `429` | More than one result in a second for this check. Has `Retry-After: 1` | Wait and retry, or post less often |
| `5xx` / network error | Transient | Retry with backoff (see below) |

`401` deliberately does not say whether the id or the token was wrong.

### Rotate a token

```
POST /api/v1/checks/{check_id}/rotate-token      (user token with the manage role)
-> {"result_token":"odchk_…"}
```

The old token stops working immediately. Update your plugin's secret first if you cannot afford a gap, then
rotate, then redeploy; or rotate and accept a short silence (the check only alerts after twice its interval).

### Read the check

`GET /api/v1/checks` lists checks, including external ones (`"kind":"external"`).
`GET /api/v1/checks/{id}/history?range=24h` returns the series and recent failures. External results appear with
the source name `external`.

## How OpenDuty interprets results

| You post | The check becomes | Incident |
|---|---|---|
| `ok` | `up` | An open incident for this check is resolved |
| `warning` | `partial` | One **low-urgency** incident, "<name> has a warning: <message>" |
| `critical` | `down` | One **high-urgency** incident, "<name> is critical: <message>" |
| nothing for twice the interval | `down` | "<name> has not reported for N minutes" |

Details that matter:

- **One incident per state change, not per result.** Posting `critical` every minute while it is down does not
  create more incidents or more pages.
- **Escalation and de-escalation are handled.** A `warning` that becomes `critical` is resolved into the
  outage. A `critical` that drops to `warning` resolves the outage and leaves the warning open.
- **Silence is a failure.** If your job dies, so does its reporting, and that is exactly when you want to know.
  The threshold is **twice the expected interval**. A check that has never reported counts from the moment it was
  created. A disabled check is never called silent. The next `ok` resolves a silence incident like any other.
  Silence is evaluated once a minute, so expect detection up to about a minute after the threshold.
- **SLOs work on external checks.** Each posted result is one event; a `warning` counts as a failed one.
- **Warnings count as failures in history.** A `warning` is stored as a failed result (with its message); only
  `ok` is a success. Keep that in mind if you chart availability.
- **No quorum.** An external check has one source, so one `critical` is an outage. If you need several vantage
  points to agree, aggregate in your plugin and report the verdict.
- **Routing and maintenance work as for any check.** The incident opens on the check's service and follows that
  service's escalation policy. During a maintenance window it is recorded but held, not paged.

## Designing a good plugin

**Decide the verdict in your code.** OpenDuty has no thresholds for you to tune; it trusts `status`. Put your
thresholds in the plugin, in version control, next to the thing being measured.

**Report every run, not only failures.** A plugin that only speaks when something is wrong cannot be told apart
from a plugin that is dead. Report `ok` every time. Silence detection then protects you from your own plugin
failing.

**Set the interval to what is true.** `interval_seconds` is how often you **expect** a result. A nightly job is
`86400`; a check run by a one-minute cron is `60`. The silence alert fires at twice that, so a job that
occasionally runs a little late does not page anyone, but a missed run does.

**Make the message useful at 3 a.m.** The first thing a responder reads is your message. Say what is wrong and
what it was compared to: `backup older than 26h (limit 24h)`, not `failed`. Put the number in the message and
the structure in `details`.

**Use `details` for facts, `message` for the sentence.** `{"age_hours": 27.4, "limit_hours": 24, "path": "/backups/db"}`
is easy to read in the portal and for any tool that reads results later.

**Avoid flapping.** If a metric hovers around its threshold the check will open and close incidents. Add
hysteresis in the plugin: go `critical` above 90, return to `ok` only below 85. Or require several consecutive
bad readings before reporting `critical`, and report `warning` for the first.

**Report errors in the plugin itself.** If your plugin cannot do its job (a dependency is down, a credential
expired), report `critical` with `plugin error: …` rather than exiting silently. A visible broken plugin is far
better than a silent one.

**Keep it idempotent and cheap.** Posting the same result twice is harmless (it is just another result).
Do not hold locks or state in OpenDuty; keep whatever state you need (the last value, a counter) in your own
storage.

**One check per thing you would page for separately.** If two failures deserve different owners, runbooks or
urgency, they are two checks. Resist one giant check that reports a summary.

**Retry the post, not the work.** If the HTTP call fails, retry the call. Do not re-run an expensive measurement
because of a network blip. Retry only on `429`, `5xx` and network errors, with a short, capped backoff, and give
up after a few tries: the silence alert is your safety net.

## Recipes

All of these assume two values from the check you created:

```sh
export CHECK_URL="https://duty.example.com/api/v1/checks/<check id>/result"
export CHECK_TOKEN="odchk_..."
```

### Shell: report a command's outcome

```sh
#!/bin/sh
# Runs a command and reports whether it succeeded, how long it took, and the last line of output.
start=$(date +%s)
out=$("$@" 2>&1); code=$?
ms=$(( ($(date +%s) - start) * 1000 ))
last=$(printf '%s' "$out" | tail -n 1 | tr -d '"\\' | cut -c1-300)
if [ "$code" -eq 0 ]; then s=ok; m="succeeded"; else s=critical; m="exit $code: $last"; fi
curl -fsS --retry 3 --retry-delay 1 --max-time 10 -X POST "$CHECK_URL" \
  -H "Authorization: Bearer $CHECK_TOKEN" \
  -d "{\"status\":\"$s\",\"message\":\"$m\",\"latency_ms\":$ms}" >/dev/null
exit $code
```

Use it as `report.sh /usr/local/bin/backup.sh` in cron. The job's own exit code is preserved. `--retry` retries
network errors and `5xx` (and `429`). The quoting above strips `"` and `\` from the message so the JSON stays
valid; if your messages are free-form, build the JSON with `jq -n --arg m "$m" '{status:"ok",message:$m}'`
instead of by hand.

### Nagios-style plugins

Thousands of existing plugins follow one convention: exit `0` ok, `1` warning, `2` critical, `3` unknown, with
one line of output. You can use them today with a small adapter:

```sh
#!/bin/sh
# usage: nagios-report.sh /usr/lib/nagios/plugins/check_disk -w 20% -c 10% -p /
out=$("$@" 2>&1); code=$?
case $code in 0) s=ok;; 1) s=warning;; *) s=critical;; esac
line=$(printf '%s' "$out" | head -n 1 | cut -d'|' -f1 | tr -d '"\\' | cut -c1-400)
jq -n --arg s "$s" --arg m "$line" '{status:$s,message:$m}' |
  curl -fsS --retry 3 --max-time 10 -X POST "$CHECK_URL" -H "Authorization: Bearer $CHECK_TOKEN" -d @- >/dev/null
```

Run it from cron or a systemd timer, one line per plugin. (A runner that does this for you is planned: see
[What is coming](#what-is-coming).)

### Python (standard library only)

```python
import json, os, time, urllib.request, urllib.error

URL, TOKEN = os.environ["CHECK_URL"], os.environ["CHECK_TOKEN"]

def report(status, message="", latency_ms=0, **details):
    body = json.dumps({"status": status, "message": message[:500],
                       "latency_ms": int(latency_ms), "details": details}).encode()
    req = urllib.request.Request(URL, data=body, method="POST",
                                 headers={"Authorization": f"Bearer {TOKEN}", "Content-Type": "application/json"})
    for attempt in range(4):
        try:
            with urllib.request.urlopen(req, timeout=10) as r:
                return json.load(r)["state"]
        except urllib.error.HTTPError as e:
            if e.code not in (429, 500, 502, 503, 504):
                raise                      # 400/401: a bug or a bad token, retrying will not help
        except (urllib.error.URLError, TimeoutError):
            pass
        time.sleep(min(2 ** attempt, 8))
    raise RuntimeError("could not reach OpenDuty")  # the silence alert is the safety net

if __name__ == "__main__":
    t = time.time()
    try:
        age_h = backup_age_hours()          # your measurement
    except Exception as e:                  # a broken plugin must be loud
        report("critical", f"plugin error: {e}")
        raise
    ms = (time.time() - t) * 1000
    if age_h > 26:
        report("critical", f"newest backup is {age_h:.0f}h old (limit 26h)", ms, age_hours=age_h, limit_hours=26)
    elif age_h > 24:
        report("warning", f"newest backup is {age_h:.0f}h old (limit 24h)", ms, age_hours=age_h, limit_hours=24)
    else:
        report("ok", f"newest backup is {age_h:.0f}h old", ms, age_hours=age_h)
```

### Node.js (18 or newer)

```js
const { CHECK_URL, CHECK_TOKEN } = process.env;

export async function report(status, message = "", latencyMs = 0, details = {}) {
  const body = JSON.stringify({ status, message: message.slice(0, 500), latency_ms: Math.round(latencyMs), details });
  for (let attempt = 0; attempt < 4; attempt++) {
    try {
      const r = await fetch(CHECK_URL, { method: "POST", body, signal: AbortSignal.timeout(10_000),
        headers: { Authorization: `Bearer ${CHECK_TOKEN}`, "Content-Type": "application/json" } });
      if (r.ok) return (await r.json()).state;
      if (![429, 500, 502, 503, 504].includes(r.status)) throw new Error(`OpenDuty said ${r.status}: ${await r.text()}`);
    } catch (e) {
      if (String(e.message).startsWith("OpenDuty said")) throw e; // not retryable
    }
    await new Promise((res) => setTimeout(res, Math.min(2 ** attempt * 1000, 8000)));
  }
  throw new Error("could not reach OpenDuty");
}
```

### Go

```go
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"
)

func report(ctx context.Context, status, message string, latency time.Duration, details map[string]any) error {
	body, _ := json.Marshal(map[string]any{"status": status, "message": message, "latency_ms": latency.Milliseconds(), "details": details})
	var last error
	for attempt := 0; attempt < 4; attempt++ {
		req, _ := http.NewRequestWithContext(ctx, "POST", os.Getenv("CHECK_URL"), bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+os.Getenv("CHECK_TOKEN"))
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err == nil {
			resp.Body.Close()
			switch {
			case resp.StatusCode == 200:
				return nil
			case resp.StatusCode == 429 || resp.StatusCode >= 500:
				last = fmt.Errorf("status %d", resp.StatusCode)
			default:
				return fmt.Errorf("OpenDuty rejected the result: %d", resp.StatusCode) // not retryable
			}
		} else {
			last = err
		}
		time.Sleep(time.Duration(1<<attempt) * time.Second)
	}
	return last
}
```

### Kubernetes CronJob

Keep the token in a Secret and let the job report its own outcome. A Job's exit code is not visible to OpenDuty
unless the job reports it:

```yaml
apiVersion: batch/v1
kind: CronJob
metadata: { name: reindex }
spec:
  schedule: "*/15 * * * *"
  jobTemplate:
    spec:
      backoffLimit: 0
      template:
        spec:
          restartPolicy: Never
          containers:
            - name: reindex
              image: registry.example.com/reindex:1.4
              command: ["/bin/sh", "-c"]
              args:
                - |
                  if /app/reindex; then s=ok; m="reindex finished"; else s=critical; m="reindex failed"; fi
                  curl -fsS --retry 3 -X POST "$CHECK_URL" -H "Authorization: Bearer $CHECK_TOKEN" \
                    -d "{\"status\":\"$s\",\"message\":\"$m\"}"
              env:
                - { name: CHECK_URL, value: "https://duty.example.com/api/v1/checks/<check id>/result" }
                - name: CHECK_TOKEN
                  valueFrom: { secretKeyRef: { name: reindex-check, key: token } }
```

Set the check's `interval_seconds` to `900` for this schedule. If the cluster is down or the job is never
scheduled, nothing reports and the silence alert fires after 30 minutes, which is what you want.

### GitHub Actions

Report the outcome of a scheduled workflow, including when it fails before your own code runs:

```yaml
- name: Report to OpenDuty
  if: always()
  run: |
    s=ok; [ "${{ job.status }}" = "success" ] || s=critical
    curl -fsS --retry 3 -X POST "${{ vars.CHECK_URL }}" -H "Authorization: Bearer ${{ secrets.CHECK_TOKEN }}" \
      -d "{\"status\":\"$s\",\"message\":\"workflow ${{ github.workflow }} #${{ github.run_number }}: ${{ job.status }}\",\"details\":{\"run\":\"${{ github.server_url }}/${{ github.repository }}/actions/runs/${{ github.run_id }}\"}}"
```

### AWS Lambda on a schedule

```python
import json, os, urllib.request

def handler(event, context):
    status, message = "ok", "queue drained"
    try:
        depth = queue_depth()                       # your measurement
        if depth > 10_000: status, message = "critical", f"queue depth {depth}"
        elif depth > 1_000: status, message = "warning", f"queue depth {depth}"
    except Exception as e:
        status, message = "critical", f"plugin error: {e}"
    req = urllib.request.Request(os.environ["CHECK_URL"], method="POST",
        data=json.dumps({"status": status, "message": message}).encode(),
        headers={"Authorization": "Bearer " + os.environ["CHECK_TOKEN"]})
    urllib.request.urlopen(req, timeout=10).read()
```

Store the token in Secrets Manager or SSM Parameter Store and read it at start-up rather than in a plain
environment variable. Trigger the function from EventBridge at the check's interval.

## Testing your plugin

1. **Create a throwaway check** on a test service with a short interval (30 seconds is the minimum).
2. **Walk it through every state** with `curl` before wiring the plugin, so you know what each looks like:

   ```sh
   for s in ok warning critical ok; do
     curl -fsS -X POST "$CHECK_URL" -H "Authorization: Bearer $CHECK_TOKEN" -d "{\"status\":\"$s\",\"message\":\"test $s\"}"
     echo; sleep 2        # results are limited to one a second
   done
   ```

   You should see `up`, `partial`, `down`, `up`, and one incident opening and resolving along the way.
3. **Test the silence alert.** Stop posting and wait a little over twice the interval (plus up to a minute). The
   check should go `down` with "has not reported". Then post `ok` and watch it resolve.
4. **Test your error paths.** Break a dependency on purpose and confirm the plugin reports `critical` with a
   clear message, rather than crashing silently.
5. **Test the token.** Post with a wrong token and expect `401`. Rotate the token and confirm the old one fails.
6. **Run it for real once, then delete the throwaway check** (or reuse it for production).

Unit-test your plugin's decision logic (thresholds, hysteresis) separately from the HTTP call: it is plain code
that returns a status and a message.

## Security

- **The token is a write-only credential for one check.** Anyone holding it can make that check look healthy
  or failed, so treat it like a password: use your secret store, never commit it, never put it in a URL or
  a log line. If it leaks, rotate it.
- **Always use HTTPS.** The token travels in a header.
- **Do not put secrets in `message` or `details`.** OpenDuty redacts values that look like credentials, but the
  safest secret is one you never send. Messages appear in incidents, pages and the timeline.
- **Least privilege for the plugin itself.** It needs read access to whatever it measures and nothing else.
  OpenDuty needs no inbound access to your network: the plugin calls out.
- **Untrusted output.** If your plugin includes text from a monitored system (a log line, an error string) in
  `message`, remember that text is read by humans and tools. Trim it, and do not assume it is harmless.
- **An attacker who can post to your check can hide an outage** (post `ok`). Protect the host that holds the
  token as you would protect the monitoring itself. A second, independent check on the same service is a cheap
  safeguard for the most critical things.

## Troubleshooting

| Symptom | Likely cause |
|---|---|
| `401` | Wrong check id for this token, the token was rotated, the check is disabled, or you used a user or service token. The response does not say which |
| `400 status must be "ok", "warning" or "critical"` | A typo, or a status such as `fail` or `error` |
| `400 details must be a JSON object…` | `details` is a string, array or larger than 4096 bytes |
| `429` | You posted twice within a second. Post less often, or add a short sleep |
| The check says `down` with "has not reported" | Your plugin did not post within twice the interval: the job did not run, its network is blocked, or the interval is shorter than the schedule |
| The check stays `unknown` | Nothing has been posted yet and the silence threshold (twice the interval from creation) has not passed |
| An incident opened but nobody was paged | The service is in a maintenance window: the incident is held, not paged. Incidents follow the check's service and its escalation policy |
| The same problem opens an incident every day | It resolves in between. Report `critical` for as long as it is true, and `ok` only when it is fixed |
| Results appear but the history looks sparse | History draws what you post. A check expecting a result every hour has one point an hour |
| `curl` works, my code does not | Compare `Content-Type: application/json`, the `Bearer ` prefix, and that the body is valid JSON (a stray quote in `message` is the usual culprit) |

## Limits

| | |
|---|---|
| Results per check | 1 per second |
| Expected interval | 30 seconds to 24 hours |
| `message` | 500 characters |
| `details` | JSON object, 4096 bytes |
| `latency_ms` | 0 to 600000 |
| Request body | 1 MiB |
| Silence threshold | 2 × the expected interval |
| Agents, labels, config, credentials on the check | not used: an external check is never run by an agent and does not run from hosted locations |

## What is coming

External checks are the foundation. Two follow-ups build on the same contract (nothing below exists yet):

- **A plugin runner** ([#79](https://github.com/openduty/openduty/issues/79)): a separate, optional program that
  runs Nagios-style plugins from an allow-listed directory on a schedule and posts their results to external
  checks, so the adapter script above becomes configuration.
- **Custom agents with declared kinds** ([#80](https://github.com/openduty/openduty/issues/80)): your own agent
  declares the kinds of check it can run and a schema for their options, and the portal builds the form.

Both keep the rules on this page: OpenDuty never executes your code, the plugin calls out, and results mean
ok, warning or critical plus a sentence.
