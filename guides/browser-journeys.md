# Browser journeys

A page can load fine while a broken JavaScript button stops checkout. A **browser journey** drives a real headless
Chrome through the steps a visitor takes (open a page, type, click, expect some text) and tells you which step
failed, how long each took, and what the page looked like.

It reuses [external checks](external-checks.md): the runner posts each result to a *Pushed result* check, so
incidents, silence detection, history and SLOs work as they do for any external check. There is nothing new to learn
on the OpenDuty side except the picture.

```
openduty-browser ──(Chrome, headless)──> your site
       │
       └── POST /api/v1/checks/{id}/result  ──>  OpenDuty
```

## Why it is a separate program

`openduty-browser` is the only OpenDuty program that starts a browser. It is not part of core or the standard agent,
and it cannot be: a build test fails if either links it. It has no database access and shares no code with the
incident, notification or tenancy packages. It needs one thing from OpenDuty, the result token of each check.
Run it on its own machine or container, ideally somewhere that can reach the site the way a visitor does.

## Set it up

1. Install Chrome or Chromium on the machine (or use `Dockerfile.browser`, which carries Chromium). Set
   `OPENDUTY_BROWSER` or `"chrome"` if it is not on the `PATH`.
2. In OpenDuty: **Checks → New check → Pushed result**, set *how often you expect a result* a little above the
   journey's `every`. Keep the token and the check id.
3. Write `browser.json` (a full sample is in [`examples/browser-journey`](../examples/browser-journey/browser.example.json)):

```json
{
  "server": "https://duty.example.com",
  "journeys": [{
    "name": "checkout",
    "check_id": "<check id>",
    "token_env": "ODB_CHECKOUT_TOKEN",
    "every": "5m",
    "mask": ["#email", "#card"],
    "steps": [
      { "name": "Open the shop", "goto": "https://shop.example.com/" },
      { "fill": "#email", "value": "qa@example.com" },
      { "fill": "#password", "value_env": "SHOP_PASSWORD", "secret": true },
      { "name": "Pay", "click": "#pay" },
      { "name": "See the confirmation", "wait_text": "Order confirmed", "timeout": "10s" }
    ]
  }]
}
```

4. Run it:

```sh
export ODB_CHECKOUT_TOKEN=odchk_... SHOP_PASSWORD=...
openduty-browser -config browser.json -validate     # checks the file and finds the browser
openduty-browser -config browser.json -once -dry-run # runs once, prints each step, reports nothing
openduty-browser -config browser.json                # runs forever on the schedules
```

`-once` exits 1 if a journey failed, so it also works in CI.

## Steps

Each step has exactly one action. Waits poll every 100 ms until the step's `timeout` (default 10 seconds).

| Action | Does |
|---|---|
| `goto` | loads an `http(s)` address and waits for it to finish; fails on a network error or an HTTP 4xx/5xx page |
| `fill` | focuses the field and types `value` (or the environment variable named by `value_env`) |
| `click` | waits for the element to be visible and enabled, then clicks its centre with a real mouse event |
| `wait_text` | waits until the visible page text contains this text |
| `assert_text` / `assert_not_text` | checks now that the text is, or is not, on the page |

`click` fails with *is covered by another element* when something sits over the button, as it would for a person.
Up to 30 steps. `name` is optional; without it a step is called after what it does (`click #pay`). A journey has an
overall `timeout` (default 90 seconds, at most 5 minutes) and a `viewport` (default 1280 x 800). `every` is 1 minute
to 24 hours (default 5 minutes). `allow_hosts` fails any step that ends on another host (a redirect, a link).

Every run starts a new browser with an empty profile: no cookies, cache or login from the run before.

## What you see

On the check's page, a failed run lists each step with its timing and the first failure, and responders can open the
**screenshot** taken at the failed step. A failure becomes one incident like any external check's: the same failure
every five minutes is still one incident, and the next passing run resolves it.

If the runner stops, crashes, or cannot start its browser, it reports nothing, and OpenDuty raises *has not reported*
after twice the expected interval. That is on purpose: a broken worker is not a verdict on your site, so it never
raises a false outage.

## Secrets and screenshots

- **What is never sent.** Typed values are never in step names, errors or results. A result carries step names,
  timings, the failure reason and the screenshot.
- **Masked fields.** Before the screenshot is taken, every password field, every field filled by a `secret` step or
  a `value_env`, and every element matching a `mask` selector is blacked out. Anything else on the page is visible in
  the picture: list the selectors of fields that show personal or payment details. Content in iframes is not masked.
- **Only failures.** A screenshot is taken only at a failed step, as PNG of at most 512 KiB.
- **Who can see it.** Responders, administrators and owners, signed in to the organization. Viewers cannot, and
  neither can the check's result token, which only writes. It is served as an image with
  `Cache-Control: private, no-store`, `nosniff` and a locked-down content security policy.
- **How long.** The newest 20 per check are kept, and none longer than the organization's *evidence retention*
  (default 60 days; `PATCH /api/v1/org/retention`). Deleting the check deletes them.
- Put the runner's test account in a staging-like state: whatever the page shows to that account can end up in a
  picture.

## Operating it

- One runner runs its journeys one after another, so allow roughly the sum of their durations within the shortest
  `every`. Use another runner for more.
- The result token of each journey is read from the environment variable named in `token_env`; it is never in the
  file. A journey that reuses a check id, or a variable that is empty, stops the runner at start-up with the reason.
- Chrome's own sandbox needs kernel features that Docker's default profile blocks, so in the provided image set
  `"no_sandbox": true` in the file (tested: without it the browser cannot start and nothing is reported). Do that only
  where the container is the isolation: nothing else on it, no mounted secrets, no access to your internal network
  beyond what the journeys need. On a plain host, leave the sandbox on.
- A misspelt key in the file is an error, not ignored.

## Try it on a test site

```sh
cd examples/browser-journey/site && python3 -m http.server 8000 &
openduty-browser -config browser.json -once -dry-run     # passes
# then edit the first goto to http://127.0.0.1:8000/?broken : the Pay button's script breaks
openduty-browser -config browser.json -once -dry-run     # step 6 fails: "Order confirmed" not found
```

## Not included

No recording of the whole run, no network or console capture, no multi-tab or file-upload steps, and no scheduling
from OpenDuty itself: the runner keeps its own schedule.
