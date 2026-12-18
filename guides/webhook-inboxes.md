# Temporary webhook inboxes

Use synthetic JSON alerts to inspect a sender without creating incidents or paging anyone. Set OPENDUTY_BASE_URL to the public HTTPS API origin. The website can use fetch with `credentials: "omit"` across origins. Keep the read token in memory, render captured data as untrusted text and stop polling on deletion or expiry. Never put the read token in a URL. Exclude capture paths and authorization headers from proxy logs.

1. Send an empty `POST /api/v1/webhook-inboxes` without login. The 201 response returns the read token once.

   ```json
   {
     "inbox_url": "https://api.example/api/v1/webhook-inboxes/ID",
     "capture_url": "https://api.example/api/v1/webhook-inboxes/ID/odwrite_WRITE",
     "read_token": "odread_READ",
     "expires_at": "2026-12-18T12:15:00Z"
   }
   ```

2. Give the sender only the capture URL. POST one JSON object per request. Success returns 204. Headers, query parameters and source addresses are excluded from events. The server masks common credentials, including nested routing keys, passwords and bearer tokens, before retention. Arbitrary free text can still contain secrets. Provider payloads are displayed without schema validation or delivery simulation.
3. GET the inbox URL with `Authorization: Bearer odread_READ` every few seconds. A 200 response contains events oldest first, initially an empty array.

   ```json
   {"expires_at":"2026-12-18T12:15:00Z","events":[{"received_at":"2026-12-18T12:01:00Z","body":{"routing_key":"[REDACTED]","event_action":"trigger"}}]}
   ```

4. DELETE the inbox URL with the same bearer token. A 204 immediately revokes both credentials and drops the inbox, even when polling is throttled. Missing, invalid, expired and deleted credentials return 404.

Each inbox lasts 15 minutes from creation and holds 10 events. The input and redacted JSON each have a 32 KiB ceiling. A smaller server body limit also applies to input. Invalid objects return 400 and oversized requests return 413. Errors use `{"error":"message"}`.

Limits per minute are 5 creations per client address, 120 creation attempts per process, 20 authenticated uploads and 60 polls per inbox. A 429 means back off for a minute or create a fresh inbox if full. The process holds up to 128 live inboxes in memory. Restarting clears them. Route all inbox paths to one instance in a replicated deployment.

Run locally with `go test ./internal/api -run WebhookInbox -count=1`. The tests use an HTTP recorder with no database or delivery backend.
