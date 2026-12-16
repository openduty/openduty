# Public incident announcements, draft v1

[Issue #159](https://github.com/openduty/openduty/issues/159) defines the common
payload for future EIP-712 and ADR-36 signing. The current Go package validates
bytes and history only. It cannot authenticate an issuer or publish a message.
Private lifecycle webhooks continue to use their existing HMAC format.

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
