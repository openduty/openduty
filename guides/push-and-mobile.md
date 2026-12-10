# Push notifications and the mobile app contract

## What exists, and what does not

| Piece | State |
|---|---|
| Push relay (`openduty-relay`): signed API, rate limits, fixed payload, APNs and FCM senders | Built and unit-tested against local mocks. **Not run against Apple or Google**: that needs credentials (an APNs key, a Firebase service account) this repository does not have. |
| Core side: `push` delivery adapter, device registration API, `openduty push register` | Built and tested |
| Native iOS and Android apps | **Not built.** This page is the contract an app must follow. |
| Critical alerts on iOS | Requires an Apple entitlement granted to *your* app; the relay sends the critical-alert fields, the OS decides. |

## How push works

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
