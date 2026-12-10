# SMS, voice and LLM explanations

Contact methods and notification rules are per person: `POST /api/v1/me/contact-methods`
(`kind` = email, sms, voice, telegram, slack_dm, pushover, ntfy, push) and
`POST /api/v1/me/notification-rules` (delay, urgency, `scope` = `default` or `org`).
Addresses are validated per kind and are never returned in full. A push rule
cannot exist without a non-push rule in the same plan.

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
Vonage and other providers are not implemented. An SMS sender number can in
principle be spoofed at the carrier level; if that matters for your threat model,
prefer the voice keypress or the signed links.

## LLM explanations (off by default)

```
OPENDUTY_LLM_ENABLED=true            # explicit, per-instance opt-in
OPENDUTY_LLM_ENDPOINT=https://llm.example.com/v1   # any OpenAI-compatible API
OPENDUTY_LLM_MODEL=...   OPENDUTY_LLM_API_KEY=...
```

After the page has gone out, an asynchronous job gives the model only the
evidence the deterministic investigators already collected (history, related
incidents, agent spread, ...), redacted again immediately before the prompt is
built. The answer is stored as evidence labelled **AI generated**, and the exact
prompt is stored and shown next to the response (web incident page and
`GET /api/v1/incidents/{id}`). It explains; it never decides, pages, routes,
acknowledges or resolves anything. If the endpoint is down or slow, the incident
is unaffected and the failure is noted on the timeline.
