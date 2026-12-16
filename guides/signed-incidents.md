# Public incident announcements, draft v1

[Issue #159](https://github.com/openduty/openduty/issues/159) defines the common
payload for [EIP-712](eip712.md) and [ADR-36](adr36.md) signing.
Key management and signature verification do not publish announcements.
Private lifecycle webhooks continue to use their existing HMAC format.

## Organization signing keys

Configure a stable HTTPS origin in `OPENDUTY_BASE_URL` and the same high-entropy
`OPENDUTY_SIGNING_SECRET` on all replicas. Keep both stable. Losing the secret
prevents signing with existing keys. Changing the origin changes issuer URLs
and breaks discovery for old pins. Back up the secret separately from the DB.
Each issuer is the origin followed by `/<organization-uuid>`. This exposes
the organization UUID to subscribers.

Owners use a session and the usual `X-OpenDuty-Org` selection. Each operation
is audited. The server generates dedicated random secp256k1 keys locally,
seals them with AES-256-GCM bound to the issuer and key metadata, and exposes
only public metadata. Never use consensus or treasury keys.

* POST `/api/v1/broadcast-keys` with `{"scheme":"eip712"}` or
  `{"scheme":"adr36","cosmos_prefix":"cosmos"}`. Save the returned
  `issuer`, UUID `key_id`, scheme, prefix and compressed hex `public_key`.
  Each organization can have one active key per scheme.
* POST `/api/v1/broadcast-keys/{id}/rotate` to retire the active key and
  generate its successor atomically. Retired keys can verify history.
* POST `/api/v1/broadcast-keys/{id}/revoke` on suspected compromise, even
  after retirement. Reject all signatures from that key, including backdated
  ones. Create a replacement if needed and redistribute pins independently.
  Retirement and revocation clear the encrypted private key from the live row.

Fetch `GET /.well-known/openduty/keys?issuer=<URL-encoded-issuer>` from the
trusted origin. The response has `issuer` and a chronological `keys` array
including creation and any retirement or revocation timestamps. Authenticate
initial and replacement pins out of band. Offline, match the expected issuer,
network, key ID, scheme and public material against a saved trusted snapshot.
Reject unknown keys and revoked pins. Use retired pins only for archived
history. Offline clients cannot learn new revocations until they refresh.
Keep revocations across refreshes and require current trust data for live use.

Public feed handlers can call `s.broadcastIssuerOrg(issuer) (string, error)`
to validate the exact configured URL and obtain a canonical organization UUID.
Then use `s.Store.InTenant` with that ID and filter by the exact issuer.
The resolver checks syntax and origin only. Return 404 for absent records.
Use `s.broadcastIssuer(tx.OrgID())` when constructing announcements.
Call `s.signBroadcast` inside the authorized publication transaction and
`s.verifyBroadcast` for historical verification. Signing records the event ID
and key ID. The caller owns user approval, freshness and replay checks.

## Public content

Start with a separately reviewed public summary and public identifiers.
Never copy the lifecycle webhook, incident notes, raw alerts or evidence into
a broadcast. Use one issuer per organization. Before signing, call
`PublicationBytes` to reject credential patterns recognized by OpenDuty.
This check cannot detect every secret. Authorization and explicit approval
are required separately. Verifiers use `Parse` so later changes to disclosure
rules do not change the bytes of historical announcements.

## Wire format

The [opening event fixture](../internal/broadcast/testdata/opened.json) is
the exact UTF-8 payload. All fields are required in the following order.

| Field | Constraints |
|---|---|
| `schema` | `openduty.incident.v1` |
| `issuer` | HTTPS URL, up to 255 bytes, lowercase ASCII DNS name with alphabetic suffix, optional single organization slug of 1–63 characters. The slug starts with a lowercase letter or digit and may also contain underscores and hyphens. No port, credentials, trailing slash, query or fragment. |
| `event_id` | Unique lowercase hyphenated UUID per announcement, reused on delivery retries |
| `incident_id` | Distinct lowercase hyphenated UUID for the public incident |
| `sequence` | Positive integer starting at 1 |
| `network` | `eip155:` followed by 1–32 decimal digits without leading zeros, or `cosmos:` followed by 1–32 ASCII letters, digits, underscores or hyphens |
| `service` | Public slug of 1–63 lowercase ASCII letters, digits or hyphens, starting with a letter or digit |
| `event` | `opened`, `updated` or `resolved` |
| `severity` | `info`, `warning`, `error` or `critical` |
| `status` | `operational` on resolution, otherwise `degraded` or `outage` |
| `summary` | 1–1024 UTF-8 bytes, no Unicode control characters or leading or trailing Unicode whitespace |
| `issued_at` | Positive Unix time in seconds |
| `expires_at` | Unix time in seconds, strictly after issuance |
| `previous_event_hash` | Empty string on opening, otherwise lowercase hexadecimal SHA-256 of the previous canonical payload, excluding signatures |

Use JSON numbers for sequence and timestamps, limited to 9007199254740991,
written as decimal integers. All other fields are strings. Encode compact
JSON with no BOM, whitespace between tokens or trailing newline. Escape
double quotes and backslashes with a backslash. Encode &amp;, &lt;, &gt;,
U+2028 and U+2029 as lowercase four-digit JSON Unicode escapes.
Preserve all other Unicode characters without normalization. Reject inputs
over 8192 bytes and any difference after re-encoding, including duplicate,
unknown or missing fields. This is a fixed OpenDuty encoding.

## History and freshness

First verify the signature against an independently trusted key for the
expected issuer and network. A matching hash alone proves no authority.
For live delivery, accept only when `issued_at <= now < expires_at`.
Use `CheckNext` with the last authenticated event. Only an opening can start
a stream. Preserve issuer, incident ID, network and service. Require the next
sequence, a distinct event ID, nondecreasing issuance time and the exact
predecessor hash. An expired predecessor remains valid history. Resolution
ends the stream. A recurrence needs a new incident ID.

Consumers must atomically record the accepted sequence and event IDs per
issuer, deduplicate retries and fetch missing history before acting on a gap.
The in-memory check alone cannot prevent concurrent or historical replays.

## Interoperability check

Run `go test ./internal/broadcast`. The fixture SHA-256 is
`ec12ffc957b3519ecc4c05ebe8b4f70b7ceacdbb56415f92abffa272039b8223`.
Use this for the next event's predecessor field. Each signing format defines
its own signature input separately.
