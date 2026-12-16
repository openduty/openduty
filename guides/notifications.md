# SMS, voice and LLM explanations

Contact methods and notification rules are per person: `POST /api/v1/me/contact-methods`
(`kind` = email, sms, voice, telegram, slack_dm, pushover, ntfy, push, discord, teams, gchat, matrix, mattermost, webhook) and
`POST /api/v1/me/notification-rules` (delay, urgency, `scope` = `default` or `org`).
Addresses are validated per kind and are never returned in full. A push rule
cannot exist without a non-push rule in the same plan.

## Getting started

On **Incidents**, follow **Getting started** to add a contact method and a
notification rule, create an escalation policy and add an active service.
Dismissal applies to your account and organization in this browser.

**My settings** shows the adapters loaded by `openduty-notify`. Configure
provider credentials on every worker. URL-only contacts need no provider
credentials on the server. Workers report every 30 seconds. Reports expire
after 90 seconds, and without a recent report provider availability is unknown.
During upgrades, only workers running the reporting version are counted.
A configured adapter can still have invalid credentials. Send a test to check.

## Test a contact

Select **Send test** beside your own contact method in **My settings**.
This sends one real notification through `openduty-notify`, including a real
call or text for phone contacts. Provider charges may apply. It creates no
incident. A sent result means the adapter accepted the message. Check the
device for receipt. A queued result means the worker has yet to finish.
Webhook tests use the `contact.test` event with a `message` field and no
incident or action links.

`POST /api/v1/me/contact-methods/{id}/test` returns HTTP 202 and a delivery
`id`. Poll `GET /api/v1/me/contact-methods/{id}/test/{delivery}` for the
state and any redacted adapter error. Tests are limited to ten per user per hour.

## SMS and voice (Twilio-compatible providers, bring your own credentials)

Set on `openduty`, `openduty-notify`:

```
OPENDUTY_TWILIO_ACCOUNT_SID, OPENDUTY_TWILIO_AUTH_TOKEN, OPENDUTY_TWILIO_FROM
OPENDUTY_TWILIO_API_BASE      # optional: your SignalWire space URL to use SignalWire
```

In the provider's console, point the number's inbound-SMS webhook at
`<base url>/webhooks/sms`. Voice calls need no console setup: the call carries
its own instructions and posts the keypress to `/webhooks/voice`.

* **SMS**: the text ends with `Reply ACK <code>, SNZ <code> (1h) or RES <code>`.
  Replying `ACK`, `SNZ` or `RES` (optionally with the 4-character code) acts.
  Without a code it works only when exactly one incident is open for that
  number; otherwise it asks for the code. Free text is never treated as a command.
* **Voice**: the call reads the incident title and takes `1` acknowledge,
  `2` snooze one hour, `3` resolve. The keypress carries the same signed,
  expiring tokens as the links in other channels.
* Both webhooks verify the provider's request signature first; unsigned or
  wrongly signed requests get 403 and change nothing. The actor on the timeline
  is recorded with the number masked (`sms:…4567`). The sender must be a number
  that was actually notified about that open incident in the last 24 hours, and
  the user's role must allow responding.

Honest limits: this is tested against a mock provider and a regression vector
for the signature algorithm, not against a live Twilio or SignalWire account.
An SMS sender number can in principle be spoofed at the carrier level; if that
matters for your threat model, prefer the voice keypress or the signed links.

### Vonage

Vonage can be used instead of a Twilio-compatible provider. One provider owns the
`sms` and `voice` kinds: **if Twilio credentials are set, Twilio is used.**

```
OPENDUTY_VONAGE_API_KEY, OPENDUTY_VONAGE_API_SECRET, OPENDUTY_VONAGE_FROM   # openduty-notify: SMS
OPENDUTY_VONAGE_APPLICATION_ID, OPENDUTY_VONAGE_PRIVATE_KEY_FILE           # openduty-notify: voice (both required)
OPENDUTY_VONAGE_SIGNATURE_SECRET                                           # openduty: verifies inbound webhooks
OPENDUTY_VONAGE_SIGNATURE_METHOD   # md5hash (default), md5, sha1, sha256 or sha512
```

* **Inbound SMS.** Ask Vonage to **sign inbound SMS** (it is off by default and is
  enabled through Vonage support/dashboard), set the method to match
  `OPENDUTY_VONAGE_SIGNATURE_METHOD`, and point the number's inbound webhook at
  `<base url>/webhooks/vonage/sms`. GET, form and JSON delivery all work. Unsigned
  messages are refused, as are messages with a missing or stale (over 5 minutes)
  `timestamp`: OpenDuty never acts on an unauthenticated SMS.
* **Voice.** The Voice application must have **signed webhooks** on. The call
  carries its own instructions; the keypress is posted to
  `<base url>/webhooks/vonage/voice` with the same signed action tokens as the
  other channels. The webhook's JWT is checked (HS256, your signature secret,
  issued within 5 minutes). The call-status events Vonage sends to the
  application's own event URL are not handled by OpenDuty.
* **No reply text.** Vonage cannot be answered with markup, and core makes no
  outbound call to reply, so a texter gets no confirmation message: the action
  appears on the incident timeline and stops further pages. Unrecognised or
  ambiguous replies are ignored, never guessed.

What has and has not been verified: the SMS signature algorithm was checked
against reference values computed independently from Vonage's documentation, and
the send, webhook and keypress paths against a mock. **Nothing has been run
against a live Vonage account.** Three details come from documentation that is
ambiguous or silent, and need confirming on first use: the claims Vonage expects
in the Voice API JWT (we send `application_id`, `iat`, `exp`, `jti`, RS256), the
exact NCCO `input` shape for DTMF (we use `type: ["dtmf"]` with a nested `dtmf`
object), and whether a signed Voice webhook's `payload_hash` covers the raw body
(we do not enforce it; the signed action tokens authorise the action).

## LLM explanations (off by default)

```
OPENDUTY_LLM_ENABLED=true            # explicit, per-instance opt-in
OPENDUTY_LLM_ENDPOINT=https://llm.example.com/v1   # any OpenAI-compatible API
OPENDUTY_LLM_MODEL=...   OPENDUTY_LLM_API_KEY=...
```

See [Helicone routing and Langfuse tracing](ai-monitoring.md) for optional monitoring and privacy considerations.

After the page has gone out, an asynchronous job gives the model only the
evidence the deterministic investigators already collected (history, related
incidents, agent spread, ...), redacted again immediately before the prompt is
built. The answer is stored as evidence labelled **AI generated**, and the exact
prompt is stored and shown next to the response (web incident page and
`GET /api/v1/incidents/{id}`). It explains; it never decides, pages, routes,
acknowledges or resolves anything. If the endpoint is down or slow, the incident
is unaffected and the failure is noted on the timeline.

For an on-request root-cause analysis draft, see [Root-cause drafts](root-cause-drafts.md).

## Email (SMTP)

Set `OPENDUTY_SMTP_ADDR` (`host:port`), `OPENDUTY_SMTP_FROM`, and, if the server needs a login, `OPENDUTY_SMTP_USER` and
`OPENDUTY_SMTP_PASSWORD`. Port 465 is treated as TLS from the first byte (SMTPS); any other port uses STARTTLS when the
server offers it. The server certificate is always checked against the host name. The same settings send page emails,
sign-up confirmation links and status page notices.

Cloudflare Email Service (beta) can be used two ways.

- **HTTPS API (works where SMTP ports are blocked, which many clouds do by default).** Set
  `OPENDUTY_CLOUDFLARE_EMAIL_ACCOUNT_ID`, `OPENDUTY_CLOUDFLARE_EMAIL_API_TOKEN` (a token with the Email Sending
  permission) and `OPENDUTY_EMAIL_FROM` (an address on a domain you have onboarded under Email Service in the dashboard).
  It uses outbound HTTPS only. If `OPENDUTY_SMTP_ADDR` is also set, SMTP is used instead: one provider owns email.
- **SMTP.** `OPENDUTY_SMTP_ADDR=smtp.mx.cloudflare.net:465`, user `api_token`, password the same kind of token.

Set the variables on both the core and `openduty-notify`. A `200` from the API means Cloudflare accepted the message,
not that it arrived: a message can still be rejected as spam afterwards, which shows only in Cloudflare's activity log.
Tested here against a fake server for each; see the testing guide for what has been run against Cloudflare itself.
