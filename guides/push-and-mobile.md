# Push notifications and the mobile app contract

## What exists, and what does not

| Piece | State |
|---|---|
| Push relay (`openduty-relay`): signed API, rate limits, fixed payload, APNs and FCM senders | Built and unit-tested against local mocks. **Not run against Apple or Google**: that needs credentials (an APNs key, a Firebase service account) this repository does not have. |
| Core side: `push` delivery adapter, device registration API, `openduty push register` | Built and tested |
| Web app on a phone: installable, with Web Push (no app store, no relay, no vendor account) | Built and tested. **Verified only against desktop Chrome and Google's push service**; not on Android, iOS, Firefox, Safari or Edge. See [Web Push](#web-push-the-web-app-on-a-phone). |
| Native iOS and Android apps | **Not built.** This page is the contract an app must follow. |
| Critical alerts on iOS | Requires an Apple entitlement granted to *your* app; the relay sends the critical-alert fields, the OS decides. |

## Web Push: the web app on a phone

OpenDuty's web app can be installed to a phone's Home Screen (or a desktop) and can receive pages as
notifications, with nothing to publish in an app store. The instance talks straight to the browser vendor's
push service (Google's for Chrome, Mozilla's for Firefox, Apple's for Safari). There is no relay and no
account with anyone: the only thing you create is a key pair of your own.

### Turn it on

```sh
openduty webpush keygen --out /secrets/webpush.pem     # prints the public key; never overwrites an existing file
```

Set on **both** `openduty` (it serves the public key and sends the "test" notification) and `openduty-notify`
(it sends the pages):

| Variable | |
|---|---|
| `OPENDUTY_WEBPUSH_KEY_FILE` | path to that PEM file, **or** |
| `OPENDUTY_WEBPUSH_KEY` | the PEM itself (inline, for platforms that only hand out environment variables); set one, not both |
| `OPENDUTY_WEBPUSH_SUBJECT` | `mailto:you@example.com` or an `https://` URL. Push services use it to contact you if your server misbehaves. |
| `OPENDUTY_WEBPUSH_EXTRA_HOSTS` | optional: more push services, as host names or `.suffix` entries (a self-hosted autopush, for example) |

### On Kubernetes (Helm chart)

Store the key as a Secret and name it in the values. The chart mounts it read-only on core, timer and notify and sets
the variables for you:

```sh
openduty webpush keygen --out webpush.pem
kubectl create secret generic od-webpush --from-file=webpush.pem=./webpush.pem
helm upgrade --install od deploy/helm/openduty --set existingSecret=od-secrets \
  --set webpush.existingSecret=od-webpush --set webpush.subject=mailto:ops@example.com
```

`webpush.secretKey` (default `webpush.pem`) names the key inside the Secret and `webpush.extraHosts` sets
`OPENDUTY_WEBPUSH_EXTRA_HOSTS`. Setting the key both ways (the Secret and `OPENDUTY_WEBPUSH_KEY` in `extraEnv`), or a
Secret without `webpush.subject`, fails at `helm template` rather than when the pods start. `deploy/helm/test.sh`
renders each case and is part of CI.

A half-configured setup (a bad key, a missing subject) stops the process at start-up instead of quietly
turning the channel off. Keep the key: if you replace it, every subscribed browser has to enable
notifications again, because a subscription is bound to the key it was made with.

A subscription is only accepted for a real push service: `fcm.googleapis.com`, `*.push.services.mozilla.com`,
`web.push.apple.com` and `*.push.apple.com`, `*.notify.windows.com`, on port 443, over https (plus your
`EXTRA_HOSTS`). Anything else, including internal addresses, is refused when it is registered and again
when it is used. With `OPENDUTY_BLOCK_PRIVATE_NETS=true` the sender also refuses private addresses when it
connects.

### Use it

1. **Install the app** (recommended). Android and desktop Chrome or Edge: the browser menu, *Install app*.
   iPhone and iPad (iOS 16.4 or later): Share, *Add to Home Screen*, then open OpenDuty **from the Home
   Screen**. iOS only offers push to an installed app, and the settings page says so if you are in a plain tab.
2. Open **My settings**, find **Notifications on this device**, and choose **Enable on this device**.
   The browser asks for permission. It appears in your contact methods as, for example, *Chrome on Android
   via fcm.googleapis.com*. Up to 10 devices per person.
3. Add a **notification rule** that uses it. As with every push channel, you need a rule for a phone number,
   email or chat first: the API refuses a push rule otherwise, and refuses to delete your last non-push
   contact method while push rules remain.
4. **Send a test** from the same card to see it arrive.

### What arrives

A notification with the incident title (cut to 140 characters), "High urgency" or "Low urgency", and, on
browsers that show action buttons, **Acknowledge** and **Snooze 1h**. Tapping the notification opens the
incident. A page for the same incident replaces its earlier notification and rings again. A high-urgency
page stays on screen until you deal with it and vibrates; a low-urgency one is quiet.

The buttons post to the same signed, expiring links that chat messages carry, because a service worker cannot
hold your login. **Resolve is deliberately not offered**: a stray tap on a lock screen should not close an
incident. If acknowledging fails (the link expired, no connection) the notification says so and tapping it
opens the incident.

The message is encrypted for your browser alone (RFC 8291) and signed as coming from your instance (VAPID,
RFC 8292). The push service sees that a message was sent, its size and its timing, and your `OPENDUTY_WEBPUSH_SUBJECT`
contact; it cannot read the title or the links. High-urgency pages ask the push service to deliver at once and
to drop the message after an hour; low-urgency pages may wait up to six.

### Expired subscriptions

When a push service answers 404 or 410, the browser has unsubscribed or the subscription has expired. The
contact method and its rules are removed, and the incident timeline says so. **A new subscription is given 10
minutes first**: against Google's service a subscription made a fraction of a second earlier was reported
gone in roughly one attempt in three, and later worked, so an early "gone" is retried with the usual
backoff and never deletes anything. The test button answers "try again in a minute" in that case.

### Limits, stated plainly

- **No critical alerts.** A web page cannot override Do Not Disturb, silent mode or a Focus. A push can be
  missed. Only a native app with the right platform entitlement can ring through (see #48). This is why push is
  never your only method.
- **Delivery is the vendor's and the phone's.** Power saving, a closed browser on some devices, and the push
  service itself can delay or drop a message. What was measured, against Google's service from a desktop
  Chrome: on a subscription that had been up for a minute, 12 of 12 pushes arrived within seconds, whatever
  the urgency. A page sent within seconds of *creating* the subscription, in a brand-new browser profile,
  did not show within 40 seconds in about 5 of 18 attempts although the push service had accepted it, and 3
  more took 8 to 20 seconds. The cause was not found. Real use rarely pages a device moments after it was
  enabled, but use **Send a test** after enabling, and do not count on a page in the first minute.
- **iOS shows no action buttons**, only the notification; tapping it opens the incident.
- **A browser that replaces its subscription** (rare; it fires `pushsubscriptionchange`) is handled: the service
  worker subscribes again with the same key and swaps the new subscription in for the old one, so the device keeps
  receiving pages and keeps its rules. The worker holds no login, so enabling notifications leaves it a renewal token
  in the browser's own storage. The token works for that one device only, and only while its endpoint is the one in
  use; each renewal gives a new token and kills the old one. If a renewal cannot be completed (the browser was
  offline), opening **My settings** repairs it, and enabling notifications again always works. Devices enabled before
  this was added get their token the next time you open **My settings**. Not tested in a real browser: a
  `pushsubscriptionchange` event cannot be provoked on demand, so the worker is tested against a simulated one.
- **The app is not an offline app.** The service worker caches nothing and intercepts no request, so the app
  always loads fresh from your instance.
- Tested against **desktop Chrome and Google's push service only**. Android, iOS, Firefox, Safari and Edge
  follow the same standards but have not been tried here.

### API

| | |
|---|---|
| `GET /api/v1/webpush/key` | `{"enabled": bool, "public_key": "..."}`: the key a browser subscribes with |
| `POST /api/v1/me/webpush` | the browser's `PushSubscription` (`endpoint`, `keys.p256dh`, `keys.auth`) and an optional `label`; subscribing again from the same browser refreshes it. The answer carries `renew_token` |
| `POST /api/v1/webpush/renew` | used by the service worker, no login: `contact_method_id`, `old_endpoint`, `token` (the `renew_token` the last subscribe or renewal returned) and the new `endpoint`/`keys`. Replaces that one subscription; refused for a token that is wrong, already used, or for a device that was removed |
| `POST /api/v1/me/webpush/{id}/test` | send a test to one of your own devices (one per 10 s) |
| `DELETE /api/v1/me/contact-methods/{id}` | remove a device |

## How push works (native apps through the relay)

```
phone app ──token──▶ your OpenDuty ──token──▶ relay (stores token, returns opaque handle)
                          │ stores only the handle as a "push" contact method
incident ──▶ your OpenDuty ──signed {handle, incident_id, urgency}──▶ relay ──▶ APNs/FCM ──▶ phone
```

The relay knows an opaque instance id, your instance's Ed25519 **public** key,
an org id, and device tokens. Every request to it is signed with your
instance's private key (timestamp and a random nonce are part of the signature,
so a captured request cannot be replayed). It sends a **fixed title**
("OpenDuty alert"), the urgency, and the incident id. It is never sent incident
text, service names or alert content; it rejects anything that is not a UUID
and `high`/`low`. The app then fetches the details **from your own instance**
with its own credentials.

Rate limits: per instance (10 requests/s, burst 50) and per device (burst 5,
then one per 10 s). Devices per instance are capped.

Push is **never a user's only contact method**. The API refuses to create a push
rule in a plan that has no non-push rule, and refuses to delete the last
non-push rule while push rules remain. A failed or rate-limited push is an
ordinary delivery failure, and the plan's next rule fires on its own timer.

## Run a relay

```sh
openduty-relay --listen :8090 --state /data/relay.json     # put TLS in front
# environment:
#   OPENDUTY_RELAY_FCM_SERVICE_ACCOUNT_FILE   Firebase service account JSON
#   OPENDUTY_RELAY_APNS_KEY_FILE / _KEY_ID / _TEAM_ID / _TOPIC   Apple .p8 key
```

`docker compose --profile push up relay` runs one. You may use a relay run by
someone else; it only ever sees what is listed above.

## Connect your instance

```sh
openduty push register --relay https://relay.example.com --org-id <your org uuid> --key-file /secrets/push.key
# prints OPENDUTY_PUSH_RELAY_URL / OPENDUTY_PUSH_INSTANCE_ID / OPENDUTY_PUSH_KEY_FILE:
# set them on openduty and openduty-notify.
```

## What a mobile app must do

1. **Sign in** to the user's own instance (`POST /api/v1/auth/login`) and keep the session token.
2. **Register**: after getting a device token, `POST /api/v1/me/devices {"platform":"apns"|"fcm","token":"..."}`.
   Then the user adds a notification rule that uses the returned `contact_method_id`
   (`POST /api/v1/me/notification-rules`). Unregister with `DELETE /api/v1/me/devices/{id}`.
3. **On a push** (`incident_id`, `urgency`), call `GET /api/v1/incidents/{id}` with the session token to show details.
4. **Act**: `POST /api/v1/incidents/{id}/ack|snooze|resolve`.
5. If the push is `high` urgency, raise a loud local alarm (an Android alarm channel, an iOS critical alert).
   Do not rely on the push alone: users also have a non-push method in their plan.

Anything the app needs beyond that (a list view, org switching) uses the same REST API
(`X-OpenDuty-Org` selects the org for users in several).
