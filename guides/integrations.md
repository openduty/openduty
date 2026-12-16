# Notification channels and integrations

OpenDuty reaches people through **adapters** in `openduty-notify`. A person adds
a *contact method* (a kind plus an address) under **My settings**, and a
*notification rule* says when to use it. Retries, leases, delivery tracking
and the incident timeline are the worker's job; an adapter makes one outbound call.

## Built in

| Kind | Address | Needs on the server | One-tap actions |
|---|---|---|---|
| `email` | address | `OPENDUTY_SMTP_*` | links |
| `telegram` | chat id | `OPENDUTY_TELEGRAM_BOT_TOKEN`, `OPENDUTY_TELEGRAM_WEBHOOK_SECRET` for the buttons ([Telegram buttons](telegram-chatops.md)) | buttons (linked members only) |
| `slack_dm` | https webhook URL | `OPENDUTY_SLACK_SIGNING_SECRET` for the buttons ([Slack chat-ops](slack-chatops.md)) | buttons, `/openduty` |
| `discord` | `https://discord.com/api/webhooks/…` | nothing | links |
| `teams` | Workflows / incoming-webhook https URL | nothing | link buttons |
| `mattermost` | incoming webhook URL, `https://chat.example.com/hooks/<id>` (any self-hosted server) | nothing | link buttons |
| `gchat` | `https://chat.googleapis.com/…` webhook URL | nothing | link buttons |
| `matrix` | room id, `!abc:example.org` | `OPENDUTY_MATRIX_HOMESERVER`, `OPENDUTY_MATRIX_ACCESS_TOKEN` (a bot already in the room) | links |
| `ntfy`, `pushover` | topic URL / user key | pushover: `OPENDUTY_PUSHOVER_APP_TOKEN` | links |
| `sms`, `voice` | E.164 number | `OPENDUTY_TWILIO_*` or `OPENDUTY_VONAGE_*` | reply / keypress |
| `push` | device handle | push relay | buttons |
| `webhook` | https URL | optional `OPENDUTY_WEBHOOK_SECRET` | see below |

Discord, Teams, Google Chat and Mattermost webhooks cannot carry interactive buttons, so those
messages carry links to OpenDuty's confirm pages. Opening a link shows a button and
only that click acts, so a chat app's link preview can never acknowledge an incident.
Alert text cannot trigger `@everyone` in Discord, and Matrix messages escape HTML.
Mattermost is self-hosted, so the webhook URL can be on any https host (including a sub-path such as
`https://example.com/mattermost/hooks/<id>`); create it under Integrations, Incoming Webhooks. Alert text
cannot ping `@channel`, `@all`, `@here` or a person, and only OpenDuty's own links are rendered as markdown.
A Mattermost server on a private address works for a self-hosted OpenDuty; where OpenDuty is run for many
organizations, connections to private addresses are refused.
Matrix aliases (`#room:server`) are refused because an alias can point at a different
room later; use the room id. Matrix sends use the notification id as the transaction
id, so a retry never posts twice.

## The delivery webhook: bring your own channel

For anything else (a Signal bridge, an SMS gateway, an internal chat), write a small
receiver of this request. It is a stable, versioned contract: fields are only ever added.

```
POST <your url>
Content-Type: application/json
X-OpenDuty-Delivery:  <notification id>      same value on every retry
X-OpenDuty-Timestamp: <unix seconds>
X-OpenDuty-Signature: v1=<hex HMAC-SHA256(secret, timestamp + "." + raw body)>   (when a secret is set)

{
  "version": 1,
  "event": "incident.notify",
  "delivery_id": "…",
  "incident": { "id": "…", "title": "…", "urgency": "high|low", "url": "…" },
  "actions":  { "ack_url": "…", "snooze_url": "…", "resolve_url": "…" }
}
```

Your receiver:
1. **Verifies** the signature over the raw body and rejects timestamps more than a few
   minutes old, so a captured request cannot be replayed. Set `OPENDUTY_WEBHOOK_SECRET`
   on `openduty-notify`; without it requests are unsigned and anyone who learns the URL can forge them.
2. **Deduplicates** on `delivery_id`. OpenDuty retries on timeouts, so you may see one twice.
3. **Answers**: `2xx` = delivered. Optional body `{"ref": "your-message-id"}` is recorded on
   the incident timeline. `429`/`5xx` = retry later. Any other `4xx` = permanent failure, not retried.
4. Includes `actions.ack_url` in what people see, so they can respond.

`examples/webhook-receiver` is a complete, stdlib-only reference (`go run ./examples/webhook-receiver`)
whose tests check the wire format against the real sender. Signature in Python:

```python
import hmac, hashlib, time
def ok(secret, ts, sig, body: bytes):
    return abs(time.time() - int(ts)) < 300 and hmac.compare_digest(
        "v1=" + hmac.new(secret.encode(), ts.encode() + b"." + body, hashlib.sha256).hexdigest(), sig)
```

### Signal and WhatsApp

Signal has no official API; the usual route is a self-hosted
[`signal-cli-rest-api`](https://github.com/bbernhard/signal-cli-rest-api). Point a webhook
receiver at it: verify, then POST to its `/v2/send`. This stays your service, outside OpenDuty,
because OpenDuty will not link an unofficial client into the core. WhatsApp can be done the
same way against Meta's Cloud API or Twilio, or later as a built-in adapter.

## Writing a built-in adapter

1. Add a file in `internal/notify` implementing `Kind() string` and
   `Send(ctx, Delivery) (providerRef string, err error)`. `chat.go` is the template; use
   `Permanent{...}` for errors a retry cannot fix.
2. Register it in `FromEnv` (`env.go`), enabled only when its credential exists.
3. Allow the kind in `internal/api/contacts.go` (`contactOK`, `validateAddress`) and in the
   `contact_method_kind_check` constraint (a new migration), and add it to the UI's list in
   `web/src/app/settings/page.tsx`.
4. Test against a mock server. Validate the address strictly: the address is user-supplied
   and the worker will connect to it (`BlockPrivate` stops private-network targets in hosted installs).

Vendor SDKs must not be linked into core; plain HTTP adapters are fine. An adapter that
needs an SDK goes under `internal/notify/vendor` and is built into `openduty-notify` only.

## Inbound: any JSON source, no code

Point a system's webhook at `POST /api/v1/inbound/<name>` (token in `Authorization: Bearer …`, or
`?token=…` for senders that can only set a URL) and describe its payload once:

```json
POST /api/v1/inbound-mappings
{ "service_id": "…", "name": "uptime",
  "config": {
    "summary":  "{{$.monitor.name}} is {{$.monitor.status}}",
    "dedup_key": "$.monitor.id",
    "severity": "$.monitor.priority", "severity_map": {"P1": "critical", "P4": "info"},
    "action": "$.event", "resolve_when": ["recovered", "up"], "ignore_when": ["test"] } }
```

- **Paths** are a small JSONPath subset: `$`, `.key`, `['odd key']`, `[0]`. No filters or wildcards, so
  a mapping is data and cannot loop or run anything. A missing field is empty, not an error.
- **`dedup_key`** is what makes repeats merge and a later "recovered" payload find its incident.
  Without it every payload opens a new incident, so set it.
- A payload that does not fit (empty summary, a resolve with no dedup key, invalid JSON) gets
  **422 with the reason**, which is what you will see in the sender's webhook delivery log.
- **Dry run first:** `POST /api/v1/inbound-mappings/test` with `{config, payload}` shows the title,
  severity and action a sample would produce, and creates nothing.

Each source's payload is its own: check the field names against a real delivery from that system
before relying on a mapping.

## Inbound email for legacy senders

Use a dedicated mail domain with a provider that can transform inbound mail into an HTTPS webhook,
or run a trusted adapter that verifies the provider signature first. OpenDuty does not run an SMTP
server. This contract was tested with local HTTP fixtures only.

1. Set `OPENDUTY_INBOUND_EMAIL_DOMAIN` (lowercase, e.g. `alerts.example.org`) and
   `OPENDUTY_INBOUND_EMAIL_SECRET` (a separate random bearer secret of at least 32 bytes)
   on every API replica. Without both, the bridge is disabled.
2. With a manager session, `POST /api/v1/services/{id}/email-address` with no body.
   Save the returned `address` once and configure the legacy sender. Only its hash is stored.
   Repeating the POST replaces the service's one active address immediately. DELETE on the same
   path revokes it. Neither operation changes service tokens.
3. At the provider, restrict senders, filter spam and automatic replies, and use the actual SMTP
   envelope recipient, never To or Cc headers. Anyone able to deliver to this address can page
   the service. Keep addresses and authorization headers out of logs. For each envelope recipient,
   send `POST /api/v1/inbound-email` with `Authorization: Bearer <bridge secret>` and JSON like

   ```json
   {"recipient":"<issued address>","delivery_id":"provider-event-482","subject":"Disk full on db1"}
   ```

Use a provider-assigned ID stable across retries and unique per message, never a sender-controlled
Message-ID. Send only these fields. The request limit is 16 KiB or the server limit if smaller.
ID and subject must be nonblank single lines of at most 256 and 1024 bytes respectively.
The address alone selects the organization and initial service. An email triggers a high-urgency
critical alert with source `email` through normal alert rules. Resolve it in OpenDuty.

Only the subject becomes visible in incidents and notifications. OpenDuty masks address aliases and
common credential patterns, but personal data and unrecognized secrets can survive. Sanitize the
subject upstream. Bodies, headers, attachments and extra fields are discarded. The alert stores a
hash of service ID and delivery ID. While that alert exists, retries return 202 without another
alert, even after resolution or rule changes. Distinct deliveries can still group via alert rules.

Expect 202 for acceptance. Retry 429 and 5xx with backoff and honor Retry-After. Check credentials
on 401, the recipient and fields on 400, message size on 413 and archived services on 409.

## Maintenance windows

Schedule planned work under **Maintenance** (or `POST /api/v1/maintenance-windows`) so expected alerts do not page anyone.

- A window applies to one service or to every service, and can repeat daily or weekly. Repeats keep the same clock time in the window's time zone, including across daylight saving changes.
- An alert that opens an incident **during** a window is recorded, deduplicated and visible in the incident list (state *held*), but nobody is notified.
- When the window ends, any held incident that is still open becomes a normal incident and starts its escalation policy. One that was resolved during the window never pages.
- Ending or shortening a window pages held incidents straight away. Extending a window keeps them held until the new end.
- An incident that was already open and paging when a window starts is not touched.
- If windows overlap, incidents stay held until the last one ends.
- The public status page shows the component as *Under maintenance* with the time range and the optional public note. The window's name and anything about held incidents are never shown publicly.

## Status pages

Manage pages under **Status pages** in the UI (everything the API offers: pages, components, updates, custom domains, publish/unpublish).

- A component's status is **derived** from open incidents on its service: a high-urgency incident means *Major outage*, any other means *Degraded*, planned maintenance shows *Under maintenance*. Incident titles and evidence never appear publicly.
- The 90-day bars show, for each UTC day, the worst derived status. An incident counts from when it started paging, so one that was held for maintenance and resolved without paging does not appear. "Incident-free" is the share of those days with no incident, not a measured uptime percentage.
- Updates are the only free text on the page. They go through the credential redaction pass before being stored, but treat everything you write there as public.
- Single-org installs serve pages at `/status/<slug>` (and `/status/<slug>/json`). In multi-tenant mode only custom hostnames resolve; point the hostname at OpenDuty and terminate TLS in front of it.

## Signed incident lifecycle webhooks

Owners and admins can subscribe an issue tracker or another automation service
to incident events. Apply migrations through 0071, upgrade core and all notify
workers and set the same stable `OPENDUTY_SIGNING_SECRET` on both. Changing it
requires recreating subscriptions. The URL and signing key are encrypted at rest.

```sh
curl -fsS "$OPENDUTY_BASE_URL/api/v1/incident-webhooks" \
  -H "Authorization: Bearer $TOKEN" -H "X-OpenDuty-Org: $ORG_ID" \
  -H 'Content-Type: application/json' \
  -d '{"url":"https://automation.example.org/openduty","service_id":"11111111-2222-3333-4444-555555555555"}'
```

Omit `service_id` for the whole organization. Use a public HTTPS endpoint.
Redirects are rejected. Store the returned `id` and `secret` immediately.
Listing subscriptions with GET on the same path hides both URL and secret.
Only subscribe endpoints trusted with incident titles and note contents.

Each POST has `version: 1`, a stable `event_id`, `occurred_at`, `incident_id`,
`service_id`, `title`, `state`, `urgency`, nullable `step` and `note`, and an
`event` of `triggered`, `acknowledged`, `escalated`, `note_added` or `resolved`.
Use the full secret including its prefix and the exact body bytes before parsing.
For example, the following Python handler verifies a request with case-insensitive
HTTP headers and a five-minute clock tolerance.

```python
import hashlib, hmac, json, time

def verify(headers, body, secret):
    ts = headers.get("X-OpenDuty-Timestamp", "")
    if not ts.isascii() or not ts.isdigit() or len(ts) > 12 or abs(time.time() - int(ts)) > 300:
        raise ValueError("invalid timestamp")
    digest = hmac.new(secret.encode(), ts.encode() + b"." + body, hashlib.sha256)
    signature = headers.get("X-OpenDuty-Signature", "")
    if not hmac.compare_digest(signature, "v1=" + digest.hexdigest()):
        raise ValueError("invalid signature")
    return json.loads(body)
```

For a GitHub Issues bridge, save each verified event to a durable inbox with a
unique key on `event_id`, then return 204. Process one incident at a time.
On trigger, create the issue with the incident title and store its number
against `incident_id`. Add comments for acknowledgement, escalation and notes.
Close the issue on resolution. Escape untrusted text and suppress mentions.
Buffer events that arrive before the trigger and keep the closed state on late
updates. Reconcile uncertain create responses by looking up the incident ID
before trying again. A receiver must tolerate duplicates and out-of-order events.

Delivery runs in the background queue. Network errors, 408, 429 and 5xx retry
with backoff. Other non-2xx responses fail immediately. Inspect the latest 100
deliveries with their attempt counts and last errors at
`GET /api/v1/incident-webhooks/{id}/deliveries`. The delivery ID matches
`X-OpenDuty-Delivery`. Use `POST /api/v1/incident-webhooks/{id}/deliveries/{delivery}/replay`
to requeue a completed or exhausted delivery with the same body and a fresh
signature. `DELETE /api/v1/incident-webhooks/{id}` cancels pending deliveries.
An in-flight request may still arrive.

## Receive Langfuse alerts

1. Apply migration 0094 and keep a stable, private `OPENDUTY_SIGNING_SECRET` on all API replicas. It protects stored webhook secrets. Use HTTPS and synchronized clocks.
2. As an OpenDuty manager, open **Integrations → Langfuse alerts**, choose the receiving service and enter the project ID from the Langfuse project URL. Copy the displayed URL.
3. In that project, create a [Langfuse alert automation](https://langfuse.com/docs/observability/features/alerts) with a Webhook action targeting the copied URL. Copy the full generated signing secret into OpenDuty and select **Connect Langfuse**. Use a separate automation and secret for each destination. No service token is needed.
4. Attach the automation to the desired alerts. Enable service auto-resolve for automatic recovery. Test with a non-paging service first. To rotate credentials, delete the connection and reconnect with a fresh secret. Monitor timestamps survive rotation.

Managers can also POST `service_id`, `project_id` and `secret` as JSON to
`/api/v1/langfuse-hooks`, GET that collection for IDs and DELETE
`/api/v1/langfuse-hooks/{id}`. The receiver is
`POST /api/v1/langfuse/{org_uuid}/{service_uuid}/{project_id}`.
It verifies the [Langfuse signature](https://langfuse.com/docs/prompt-management/features/webhooks-slack-integrations)
over the timestamp and unmodified body within five minutes. A 401 indicates a
missing binding or invalid signature. A 400 indicates an invalid signed event.

For v1 `monitor-alert` events, `WARNING` and `NO_DATA` trigger low urgency,
`ALERT` triggers high urgency and `OK` requests resolution. Standard service
rules apply. Later triggers append to an open incident without changing its
original urgency. Each service tracks `payload.timestamp` per project and
monitor. Older or repeated observations return 202 ignored. Recovery wins ties.
