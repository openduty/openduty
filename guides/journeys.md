# Multi-step HTTP journeys

A plain HTTP check can say that `/login` returns 200 while the next, authenticated request is broken. A
**journey** check runs an ordered list of HTTP steps against one site, with one cookie jar, so a login in step 1
is still in effect in step 2. A value from one response (a session token, an id) can be used in a later request.

A journey is a normal check: it runs on your agents (or hosted locations), each location reports one result, and the
usual confirmation quorum, paging and recovery apply. It needs an agent on protocol 4 or newer (the API reports
`agents_needing_upgrade` when matching agents are older).

## Create one

UI: **Checks → New check → Multi-step HTTP journey**. API:

```
POST /api/v1/checks
{"service_id": "<service id>", "name": "shop login journey", "kind": "journey",
 "target": "https://shop.example.com", "interval_seconds": 300,
 "config": {"steps": [
   {"name": "login", "method": "POST", "url": "/api/login",
    "headers": {"Content-Type": "application/json"},
    "body": "{\"user\":\"monitor\",\"password\":\"{{secret.password}}\"}",
    "expect_status": [200], "extract": {"token": "json:$.token"}},
   {"name": "profile", "url": "/api/me", "headers": {"Authorization": "Bearer {{var.token}}"},
    "expect_status": [200], "json_path": "$.plan", "max_ms": 1500}]},
 "secrets": {"vars": {"password": "the monitoring account's password"}}}
```

`target` is the site's base URL (http or https, no credentials in it). The check's `timeout_seconds` (default 10) is
the limit for the **whole** journey.

## A step

| Field | Meaning |
|---|---|
| `url` | Required. A path starting with `/`, or a full URL **on the same host as the target**. |
| `name` | Shown in results (default `step N`). |
| `method`, `headers`, `body` | The request. Up to 20 headers; `Host` cannot be set. |
| `expect_status` | List of accepted codes. Default: any 2xx or 3xx. |
| `keyword`, `keyword_absent` | Text the body must / must not contain. |
| `json_path`, `json_equals` | A `$.a.b[0]` path into a JSON body, and optionally the value it must have. |
| `max_ms` | The step fails if it took longer. |
| `timeout_ms` | Cuts this step off after this long (1 to 60000). |
| `extract` | `{"name": "json:$.token"}` or `{"name": "header:X-Session"}`. The value is available to **later** steps as `{{var.name}}`. A missing value fails the step. |

At most 10 steps. Redirects are followed up to five times **on the same host**; a redirect to another host is not
followed, so the step is judged on the redirect itself. Cookies set by the site are kept for the following steps.

## Variables and secrets

- `{{var.name}}` is a value extracted by an earlier step. A step can only use variables an earlier step extracts
  (saving a journey that does otherwise is refused). Extracted values are at most 4096 bytes and are inserted
  URL-escaped in a URL and JSON-escaped in a JSON body.
- `{{secret.name}}` is one of the check's **secret variables** (`secrets.vars`: up to 10, names of letters, digits and
  underscores). They are stored encrypted, never returned by the API (only their names are), and sent to the agents
  that run the check. Like other check credentials they need `OPENDUTY_SECRETS_KEY` or `OPENDUTY_SIGNING_SECRET`.
- A header whose name looks like a credential (Authorization, X-Api-Key, Cookie, ...) must take its value from a
  `{{secret.x}}` or `{{var.x}}`; a literal is refused so a password is never saved in the readable configuration.
  A journey does not take `basic_auth`, `bearer_token` or `secrets.headers`: use variables.

## What a result shows, and what it never shows

A passing result lists every step with its status and time in milliseconds. A failing result stops at the first
failing step and says which: `step 2 (profile): unexpected status 401`, with each step's name, status and timing
(visible under **Recent failures** on the check's page and in the check history API as `steps`).

Extracted values and secrets are **never** put in a result, an error message, an alert or a notification. The probe
reports names, statuses and timings only: a failed `json_equals` says the value is not the expected one, not what it
was. As a second line of defence every secret and extracted value is masked (`***`) in whatever text is left, and
the request URL is left out of connection errors because it can carry a secret in its query string.

## Limits to know about

- The journey is judged on the status, body and timing you asked for. It does not run JavaScript or load a page's
  images and scripts.
- Steps run on one host. A login that bounces through an identity provider on another host is not supported.
- Secrets reach every agent that runs the check, so scope a journey with credentials to agents you trust. Hosted
  locations only run journeys against public addresses of domains you verified, like other hosted checks.
- A monitoring account should be a dedicated, low-privilege one. The password is stored encrypted, but whoever can
  edit the check can send it to a URL they choose on the check's host.
