# Plugin runner: use the Nagios plugins you already have

If your team already has check plugins (`check_disk`, `check_http`, a script a colleague wrote in 2016), you do not
need to rewrite them. `openduty-plugins` runs them on a schedule and posts each outcome to an
[external check](external-checks.md), so incidents, silence detection, history and SLOs work as for any external
check.

```
openduty-plugins ──runs──> /usr/lib/nagios/plugins/check_disk ...
       │
       └── POST /api/v1/checks/{id}/result  ──>  OpenDuty
```

## Why it is a separate program

`openduty-plugins` is the only OpenDuty program that starts programs other people wrote. It is not the agent, and the
agent cannot gain this ability: a build test fails if the agent or core links it. It has no database access and no
incident, tenancy or notification code. It needs one thing from OpenDuty: the result token of each check.

## Set it up

1. In OpenDuty, create a **Pushed result** check per plugin (Checks → New check). Set *how often you expect a
   result* a little above the plugin's `every`. Keep its id and token.
2. Write `plugins.json` (a full example is in [`examples/plugin-runner`](../examples/plugin-runner/plugins.example.json)):

```json
{
  "server": "https://duty.example.com",
  "plugin_dir": "/usr/lib/nagios/plugins",
  "checks": [{
    "id": "<external check id>",
    "token_env": "ROOT_DISK_TOKEN",
    "run": ["check_disk", "-w", "20%", "-c", "10%", "-p", "/"],
    "every": "1m"
  }]
}
```

3. Run it:

```sh
export ROOT_DISK_TOKEN=odchk_...
openduty-plugins -config plugins.json -validate      # checks the file and finds every plugin
openduty-plugins -config plugins.json -once -dry-run # runs each once, prints the outcome, reports nothing
openduty-plugins -config plugins.json                # runs on the schedules until stopped
```

`-once` exits 1 unless every plugin is ok, so it also works in CI. The config is JSON, read from a file the
operator controls; it is never fetched from the server, so OpenDuty cannot make this program run anything.

## The plugin contract

| | |
|---|---|
| Exit 0 | `ok` |
| Exit 1 | `warning`: a low-urgency incident |
| Exit 2 | `critical` |
| Any other exit | `critical`, reported as "unknown (exit N) ..." |
| First line of standard output | the message, at most 500 characters, control characters removed |
| After a `\|` on that line | performance data, kept in the result's `details.perfdata` (up to 2 KiB) |
| Timeout | 30 seconds by default, at most 5 minutes (`timeout`); the plugin and everything it started are killed |
| Output | at most 64 KiB is read; the rest is thrown away, and the plugin is never held up by it |
| Input | none: standard input is closed |

If the first line of standard output is empty and the plugin failed, the first line of standard error is used. A
plugin that is missing, cannot be started, times out, or is killed is reported as **critical with the reason**, so a
broken plugin is visible and not silent. If the runner itself stops, OpenDuty raises "has not reported" after twice
the check's expected interval.

## What it will and will not run

- **Only files directly inside `plugin_dir`.** `run[0]` must be a plain file name: no `/`, no `..`, not starting
  with `-`. A symbolic link is followed only if its final target is also directly inside `plugin_dir`. The name is
  resolved again on every run, so a file swapped for a link later is still refused.
- **No shell.** `run` is a list: the first element is the plugin, the rest are its arguments, each passed exactly as
  written. `"; rm -rf /"` is just an argument.
- **An empty environment.** The plugin gets only what the entry lists: `env` (fixed values) and `env_from` (names
  copied from the runner's own environment, for a password the plugin needs). It does not get the runner's other
  variables, and in particular never the result tokens.
- **Same user as the runner.** Run it as an unprivileged account that can read only what the plugins must read.
  Treat `plugin_dir` as code: whoever can write to it can run programs as the runner.
- Limits: 200 entries, 64 arguments of up to 1024 characters, `every` from 10 seconds to 24 hours, at most 8
  plugins at once.

## A custom plugin

Any executable that follows the contract works, in any language. This one is in
[`examples/plugin-runner/plugins/check_queue_depth`](../examples/plugin-runner/plugins/check_queue_depth):

```sh
#!/bin/sh
depth=$(curl -fsS "$QUEUE_URL/depth") || { echo "QUEUE CRITICAL - cannot read depth"; exit 2; }
[ "$depth" -ge 2000 ] && { echo "QUEUE CRITICAL - $depth waiting | depth=$depth"; exit 2; }
[ "$depth" -ge 500 ]  && { echo "QUEUE WARNING - $depth waiting | depth=$depth"; exit 1; }
echo "QUEUE OK - $depth waiting | depth=$depth"
```

## Delivery

A result that cannot be delivered is retried a few times with backoff and then dropped; the next run replaces it.
Results are not queued for later, because an external check takes the time a result arrives, not the time the
plugin ran: a result from an hour ago would look current. A long outage between the runner and OpenDuty is
therefore visible as silence, which is the truth.

## Not included

No scheduling from the OpenDuty side, no Windows support for stopping a plugin's helpers, no built-in plugins:
bring your own. The binary is not yet in the release images; build it with `go build ./cmd/openduty-plugins`.
