# Public incident announcements, draft v1

[Issue #159](https://github.com/openduty/openduty/issues/159) defines the common
payload for [EIP-712](eip712.md) and [ADR-36](adr36.md) signing.
The API handles authorization, signing and publication.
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

## Publishing and reading

On the configured HTTPS origin, open **Status pages → Signed announcements**.
Owners manage keys under **Manage signing keys**. Owners and administrators
can preview the public text and explicitly approve publication.

Choose **Open public feed** to copy the shareable address
`/app/announcements/?org=<organization-uuid>`. This feed covers the whole
organization, including announcements about services outside any one status
page. Existing public and private status pages do not automatically link to it.
The server reports signature validity and freshness. Readers still need an
independently trusted key to verify the announcement offline.

Use a stable HTTPS origin as the server base URL. The issuer is that origin
plus `/` and the lowercase, hyphenated organization UUID. For example, an
organization with UUID `854502f4-7a41-42ac-87d1-d7be679cf343` on
`https://status.example.org` publishes as
`https://status.example.org/854502f4-7a41-42ac-87d1-d7be679cf343`.
The public path selects that UUID directly under tenant row-level security.
Neither the request host nor a session header selects the public organization.
Changing the origin breaks issuer continuity. The UUID is public.

An owner or administrator uses a session to POST `/api/v1/broadcasts` with
`reviewed` set to true, a signing key UUID in `key_id` and the canonical JSON
object in `payload`. Review the exact public content before submitting.
Approval is the publisher's attestation. Use independent public incident
and event UUIDs. The API never fills fields from private incidents.
A new publication returns 201. Retrying the same event ID with identical
bytes and key returns 200 with the stored envelope, even after expiry.
Conflicting reuse or an invalid history transition returns 409.

The following GET routes are public under `/api/v1/public/{org}/broadcasts`.

- The collection returns `events` in commit order and `next_after`. Poll with
  `?after=0&limit=50` and pass the returned cursor as the next `after`.
  Limits range from 1 to 100. An empty page keeps the cursor unchanged.
- `/{event_id}` returns one envelope with the canonical object in `payload`,
  the UUID in `key_id` and the raw signature encoded as standard base64 in
  `signature`. Preserve the exact payload bytes for independent verification.
- `/{event_id}/verify` reports `valid` for issuer and signature verification
  and `fresh` for the time window. Consumers must still check history and
  independently pin trust. Expired events remain readable.

## Webhook delivery

An administrator registers a public-only destination with
`POST /api/v1/broadcast-webhooks` and a JSON `url` field. Save the returned
secret. Use the existing `/api/v1/incident-webhooks` list, delivery history,
replay and deletion routes. Public destinations have `broadcast_only: true`
and receive all new announcements in the organization. Register private
lifecycle hooks separately.

Publication, audit and queued envelope copies commit together. Delivery
reuses the lifecycle HTTP transport and HMAC headers. Retries and replays
send identical envelope bytes, even after key rotation. The transport
timestamp and HMAC can change. Deduplicate using the signed event ID.

## Subscribing to a signed feed

An organization owner can POST to `/api/v1/broadcast-subscriptions` with
the independently authenticated `issuer`, `key_id`, `scheme`, compressed hex
`public_key` and ADR-36 `cosmos_prefix` from an active key. Include the exact
`network` and a local `service_id`. GET the same path to list pins. Each
organization can have one active subscription per issuer and network.
Self-subscriptions are rejected.

Configure the publisher's broadcast webhook or a relay to POST each signed
envelope to the subscriber's
`/api/v1/public/{subscriber-org-uuid}/broadcast-subscriptions/{id}` using
the returned subscription ID. The receiver verifies the announcement
signature against the local pin. It never contacts the issuer. A publisher
with several networks should use a relay to select matching envelopes.
Accepted deliveries and exact retries return 204. Live events enter service
alert rules as source `broadcast`. Resolution follows service auto-resolution
settings. Ingestion never publishes an announcement.

A missing predecessor returns 503 so the webhook worker retries. Deliver
missing events in order, then retry. To bridge expired history, include a
`history` array alongside the fresh envelope's fields with up to 50 contiguous
preceding envelopes in ascending sequence, all signed by the active key.
The request limit is 512 KiB. Only the final event enters the incident engine.
Invalid transitions and conflicting event IDs return 409.

Revocation is local. Monitor key status independently and POST to
`/api/v1/broadcast-subscriptions/{id}/revoke` for each affected subscription.
Revocation blocks even backdated deliveries and retains replay history.
To rotate, catch up first, revoke the old pin, create a subscription with a
new key ID and public key, and switch delivery to its new URL. Keep the same
local service for ongoing incidents.

## Offline verification

Use an independently authenticated local copy of the key discovery response
and an expected network from your own configuration. Never take either from
the event sender. Supply one incident's original envelope files in order,
starting at sequence 1. Keep the payload bytes intact, including JSON escapes.
The verifiers perform no discovery or other network requests.

These repository-root examples use disposable test pins, the CosmJS opening
and a Go-signed EIP-712 update with the shared test key. The fixed time is
exactly when the opening expires and the update becomes valid. Omit
`-at` for the system clock. Only `ok` exits zero for verification.

```sh
d=incidentverify/testdata
go run ./cmd/openduty verify-incident -trust "$d/trust.json" \
  -network cosmos:cosmoshub-4 -at 1797411600 "$d/open.json" "$d/update.json"
```

For Go, import `github.com/openduty/openduty/incidentverify`. To try the
public API from a separate local module, run the following from the repo root.

```sh
root=$PWD
(
  cd "$(mktemp -d)" || exit 1
  go mod init example.org/consumer
  go mod edit -replace github.com/openduty/openduty="$root"
  cat > main.go <<'GO'
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/openduty/openduty/incidentverify"
)

func read(name string) []byte {
	b, err := os.ReadFile(os.Args[1] + "/" + name + ".json")
	if err != nil {
		panic(err)
	}
	return b
}

func main() {
	var trust incidentverify.Snapshot
	if err := json.Unmarshal(read("trust"), &trust); err != nil {
		panic(err)
	}
	result := incidentverify.Verify(trust, "cosmos:cosmoshub-4", 1797411600, read("open"), read("update"))
	if result.Code != "ok" {
		panic(result.Code)
	}
	var a *incidentverify.Announcement = result.Latest
	fmt.Println(result.Code, a.Sequence)
}
GO
  go mod tidy && go run . "$root/incidentverify/testdata"
)
```

The standalone TypeScript package accepts raw UTF-8 bytes. Use Node 22.13+
and run the shared vector checks before trying the same example.

```sh
(
  cd incidentverify/typescript || exit 1
  npm ci && npm test || exit 1
  node --input-type=module <<'JS'
import { readFileSync } from "node:fs";
import { verify } from "@openduty/incidentverify";

const read = name => readFileSync("../testdata/" + name + ".json");
const result = verify(JSON.parse(read("trust")), "cosmos:cosmoshub-4",
  1797411600, read("open"), read("update"));
if (result.code !== "ok") throw Error(result.code);
console.log(result.code, result.latest.sequence);
JS
)
```

All three return `code`, `authentic`, `fresh` and, on authenticated histories,
`latest`. The two library examples print `ok 2`. Removing the update from the
CLI example returns `expired` with `authentic: true` and `fresh: false`.

| Code | Meaning |
|---|---|
| `ok` | Authenticated continuous history with a fresh tip signed by an active pin |
| `expired`, `not_yet_valid` | Authenticated history outside the tip's time window |
| `retired_key` | Historical use only, even when the tip is fresh |
| `invalid_trust`, `unknown_key`, `revoked_key` | Invalid snapshot, absent pin or revoked signer |
| `wrong_issuer`, `wrong_network` | Event outside the trusted scope |
| `invalid_envelope`, `invalid_signature` | Invalid wire data or signature, including incompatible key material |
| `missing_history`, `invalid_history` | No events or a broken stream |
| `invalid_arguments`, `read_error`, `invalid_time` | CLI argument or file error, or unsafe TypeScript timestamp |

Require `code == "ok"` before live use. Freshness describes only the signed
time window. A sender can withhold later events or replay a valid prefix.
Persist accepted IDs and sequence atomically and refresh pins independently.
