# Check agents

`openduty-agent` runs checks (HTTP, TCP, TLS, DNS, ping, SMTP, gRPC health, PostgreSQL,
Redis, UDP, MQTT, Docker containers and domain expiry) from wherever you put it and
reports to core. Several agents in different places give you independent
vantage points, so one network's bad day does not page you.

What it does **not** do: listen on a port, hold database credentials, or use raw
sockets or any Linux capability. Ping uses the kernel's unprivileged ICMP sockets
only. On Linux, the agent's group must be inside `net.ipv4.ping_group_range`
(`sysctl net.ipv4.ping_group_range`); if it is not, a ping check fails with a message
saying so, and a TCP check against a port you care about is the alternative.

### The other check kinds

| Kind | Target | What it proves |
|---|---|---|
| `status_feed` | HTTPS RSS or Atom URL | Detects [active vendor incidents](#vendor-status-feeds) and supports upstream dependency holds. |
| `udp` | `host:port` | Sends `payload` (1–1400 bytes of text) and waits for a datagram from that peer. Optional `expect` requires an exact text reply (up to 4096 bytes). Silence fails. |
| `mqtt` | `host:port` | Sends an anonymous MQTT 3.1.1 CONNECT with a fresh client ID and requires an accepted CONNACK. Set `tls: true` for TLS and optionally override `server_name`. A broker requiring credentials will fail this check. |
| `docker` | container name or ID | Requires one agent selected by labels. The container must be running, neither paused nor restarting, and healthy if a health check exists. |
| `icmp` | `host` or IP, no port | Echo replies. Options: `count` (1-10, default 3), `max_loss_percent` (default 50), `max_rtt_ms`. |
| `smtp` | `host:port` | The server greets and answers `EHLO`. Options: `starttls` (require an upgrade), `tls` (implicit TLS). It never sends mail. |
| `grpc` | `host:port` | `grpc.health.v1` reports `SERVING`. Options: `service`, `tls`. |
| `postgres` | `host:port` | The process speaks the PostgreSQL protocol. No login or credentials. Option: `require_tls`. |
| `redis` | `host:port` | Answers `PING`. A password-protected server still counts as up. Option: `tls`. |
| `domain` | bare domain | Registration expiry, read from RDAP. Option: `warn_days` (default 30). Runs at most hourly. |
| `host` | `cpu`, `memory`, `swap`, `disk:/path`, `inodes:/path`, `load`, `load5` or `load15` | Usage of the machine the agent runs on. CPU, memory, swap, disk and inodes are compared with `max_percent` (default 90); CPU is sampled over `sample_ms` (default 1000). Load averages are compared per CPU with `max_per_cpu` (default 1). See below. |

UDP, MQTT and Docker checks require a self-hosted agent on protocol 7.
See the [YAML examples](apply.md). For Docker, set
`OPENDUTY_DOCKER_SOCKET` on the agent to a local Unix socket.
The agent requests only `GET /v1.44/containers/<name-or-id>/json` and
discards the inspect body. Prefer a socket proxy restricted to this route.
[Full daemon access](https://docs.docker.com/engine/security/protect-access/)
can give the agent root privileges on the host. Leave the variable unset
to disable inspection.

### Host checks

**Monitor a whole machine in one step**: on the Agents page, **Monitor this machine** creates CPU, memory, disk (`/`)
and load checks for that agent (each alerting above 90%, load above 1.5 per CPU), in the service you pick. The API
is `POST /api/v1/agents/<agent id>/monitor` with `{"service_id": "..."}`; it answers with `created` and `skipped`.
Running it again creates nothing that already exists (a check on the same target for that machine counts, even if
renamed). It needs the agent to carry a label only it has (it refuses otherwise, saying why), and an agent too old
to read load gets the other three and is told `load` was left out. Swap and inodes are not in the preset: add them
yourself below.

A host check reads the agent's own machine, so it must name that machine. Enrol the
agent on each host with a label of its own (`host=db1`), then create the check with
`agent_selector: {"host": "db1"}`. The selector is required and must select exactly
one agent; core refuses anything else, because with several agents one healthy
machine's OK result could resolve another's breach. The quorum is always 1.

```sh
curl -X POST $OPENDUTY/api/v1/checks -H "Authorization: Bearer $TOKEN" -d '{
  "service_id": "...", "name": "db1 disk", "kind": "host", "target": "disk:/var/lib/postgresql",
  "agent_selector": {"host": "db1"}, "config": {"max_percent": 85}}'
```

- There is no metrics store. Each probe is one reading, compared with the limit and
  recorded in the check's normal history. This is a threshold alert, not a graph.
- `cpu`, `memory`, `swap`, `load`, `disk` and `inodes` work on **Linux and macOS**. On other systems the check reports that it is unsupported.
- `swap` is the percent of swap in use. A machine with no swap reads 0% and the result says so. macOS creates swap
  files on demand, so its total is what exists now: the percent there is of a size that can grow, and is a weak signal
  next to Linux's fixed swap.
- `inodes:/path` is the percent of a filesystem's inodes in use. A disk can be out of inodes with space to spare
  (many small files). A filesystem with no fixed inode count (btrfs, for one) fails the check with a message saying
  so rather than quietly passing. macOS's APFS reports a very large inode count, so this check is mostly useful on Linux.
- `load`, `load5` and `load15` are the 1, 5 and 15 minute load averages divided by the number of logical CPUs, so
  one limit suits machines of any size. 1.0 per CPU means every CPU always has work waiting; for paging, a
  `load5` above 1.5 or 2 is a common starting point. The result lists all three averages and the CPU count.
- On macOS, `memory` counts free, purgeable and file-cache pages as available, so file cache is not "used" (the
  "used" figure of `top` includes it). It sits within a few points of Activity Monitor's "memory used". macOS CPU
  comes from Mach's `host_statistics`, called through libSystem without cgo.
- An agent too old for a target reports "unknown host metric" for it. `load`, `load5` and `load15` need protocol 4,
  `swap` and `inodes` need protocol 5. Core refuses to create such a check for an agent that is too old (saying which
  protocol it needs), the check form warns as soon as you type labels that select one, and core never assigns the check
  to an agent that cannot read it.
  Anywhere else the check fails with a message saying it is unsupported.
- Memory is "used" as total minus `MemAvailable`, so cache does not count. Disk matches
  `df`: used divided by used plus the space available to ordinary users.
- Inside a container, `/proc` describes the host, not the container's own limits.
- To page only on sustained load, lengthen the check's confirm window rather than the
  interval.

### Agent versions

Kinds added after the first release (everything except `http`, `tcp`, `tls` and `dns`)
need an agent that speaks protocol minor 2 or newer. Core assigns such a check only
to agents that do, so an older agent never reports a kind it does not know as failing.
The create response includes `agents_needing_upgrade` when a matching agent is too old,
and the Agents page shows how far behind each agent is.

## 1. Mint an enrolment token

```sh
curl -X POST $OPENDUTY/api/v1/agents/enrolments \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"labels":{"region":"eu"},"ttl_minutes":60}'
```

The token is shown once, is single use, and expires. The **labels come from the
enrolment**, never from the agent, so an agent cannot opt itself into checks it
was not meant to run.

## 2. Run the agent

```sh
OPENDUTY_ENROL_TOKEN=odenr_... openduty-agent --server core.example.com:9090
```

or `docker compose --profile agent up agent` in this repository's compose file.

**On a Linux host, from a package** ([install](install.md#installing-the-agent-from-a-package) has the repository
setup and how to verify it):

```sh
sudo apt install openduty-agent        # or: sudo dnf install openduty-agent
sudoedit /etc/openduty/agent.env       # set OPENDUTY_SERVER=core.example.com:9090 and OPENDUTY_ENROL_TOKEN=odenr_...
sudo systemctl enable --now openduty-agent
```

The package does not start the service for you: it cannot work without those two values. After the first start the
agent keeps its identity in `/var/lib/openduty-agent`, and you can remove the token from the file. Upgrade it with the
package manager when you choose; it never updates itself. On macOS use the Homebrew formula (see the install guide).
Core's agent port (default `:9090`, `OPENDUTY_GRPC_LISTEN`) should be reached
over TLS; `--insecure` exists for local development only. After the first run
the identity lives in `--state-dir` (default `/var/lib/openduty-agent`) and the
token is no longer needed. The session token rotates on every connection.

Revoke an agent with `POST /api/v1/agents/{id}/revoke`. It takes effect on open
connections within seconds.

## 3. Define checks

```sh
curl -X POST $OPENDUTY/api/v1/checks -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{
    "service_id": "...", "name": "api", "kind": "http",
    "target": "https://api.example.com/health",
    "interval_seconds": 30, "timeout_seconds": 10,
    "agent_selector": {"region": "eu"},
    "config": {"keyword": "ok", "json_path": "$.status", "json_equals": "green"}
  }'
```

| kind | target | config |
|---|---|---|
| `http` | URL | `method`, `headers`, `body`, `expect_status` (list), `keyword`, `keyword_absent`, `json_path` + `json_equals`, `max_response_ms`, `max_ttfb_ms`, `min_body_bytes`, `min_kbps`, `follow_redirects`, `insecure_skip_verify` |
| `tcp` | `host:port` | none |
| `tls` | `host:port` | `server_name`, `warn_days`, `ca_pem` (private CA), `pin_txt`, `resolvers`. Checks chain, SAN, expiry, stapled OCSP |
| `dns` | hostname | `resolvers` (list), `record` (A, AAAA, CNAME, MX, TXT, NS), `baseline` |
| `libp2p` | hostname with a `_dnsaddr` record, or a multiaddr | `min_up`, `min_peers`, `resolvers`. Needs an agent on protocol 3 or newer |

The JSON path support is deliberately small (`$.a.b[0].c`): an assertion should
be unambiguous. DNS has no SOA support. For DNS drift, run the check, then
`POST /api/v1/checks/{id}/baseline` to accept the answer set it currently sees;
a later change in the (order-independent) answer set fails the check.

## Quorum

`confirm_quorum` is an explicit number: that many agents must fail within
`confirm_window_seconds` before the check is **down** and pages. If only some
fail (and at least two agents are assigned) a **low-urgency** "partial" incident
is raised instead, which is how a regional problem shows up. When you create a
check and omit it, it defaults to 2 if two or more agents match, else 1. It is
never changed behind your back; if a check later runs on two or more agents with
a quorum of 1, the API shows a `quorum_suggestion`.

An agent that has gone quiet counts as neither failing nor passing, and a stale
agent raises its **own** incident (it is a monitoring problem, not a service
outage).

## Offline behaviour and clocks

Agents keep running from their cached assignments when core is unreachable and
buffer results on disk (bounded; if it overflows the oldest are dropped and the
hole is reported to core as an explicit gap). On reconnect, buffered results are
stored but **never evaluated as live**: core corrects timestamps by the clock
skew it measures at connect, and it independently treats anything older than the
live window (and anything flagged as a replay) as history. A reconnecting agent
with a wrong clock and a stale buffer therefore cannot page you.

## Versions

The protocol only ever grows (a test fails if a field is removed, renumbered or
retyped). Core accepts agents up to two minor versions old, tells older ones to
upgrade, and refuses ones older than that. The agents page in the web UI
(`/agents`) shows liveness, protocol lag and clock skew per agent.

See also [capacity](check-capacity.md).

## Check options and credentials

HTTP checks take assertions and credentials (create or edit a check in the UI, or `POST`/`PATCH /api/v1/checks`).

- **Assertions** (`config`): `method`, `expect_status` (list), `keyword`, `keyword_absent`, `json_path` with
  `json_equals`, `follow_redirects`, plain `headers`. Unknown keys are rejected rather than ignored, so a typo
  cannot leave a check passing without the assertion you meant.
- **Credentials** (`secrets`): `basic_auth`, `bearer_token` and `headers` for anything that looks like a
  credential (`Authorization`, `X-Api-Key`, `Cookie`…). Putting those under `config.headers`, or a
  `user:pass@` in the URL, is refused.

How credentials are handled:
- Stored **encrypted** (AES-256-GCM, bound to the check) with `OPENDUTY_SECRETS_KEY` (32 bytes, base64), or a key
  derived from `OPENDUTY_SIGNING_SECRET` if that is not set. With neither, credentials are refused. **Changing that
  key makes existing credentials unreadable**; those checks are then sent without them and fail visibly until re-entered.
- **Never returned** by the API or shown in the UI: only which kinds are set, and header names.
- Sent to the agents that run the check, because an agent needs them to probe. Scope the check's `agent_selector`
  to agents you trust. An agent keeps its assignments, credentials included, in its state directory (mode 0600) so it
  can keep checking while core is unreachable.
- Never followed to another host: on a redirect to a different host, `Authorization` and every secret header are dropped.
- Not written to audit logs, results or evidence.


## Slow or truncated responses, and pinned certificates

Plain "is it up" checks miss problems that only hit big responses or one region. These options help; pair them with agents in several regions (a check can be pinned to one with `{"region":"eu"}`).

HTTP checks:

- `max_ttfb_ms`: fail when the first byte takes longer than this. Separate from `max_response_ms` (total time), so a slow edge in front of a quick origin, or the reverse, shows up as its own message.
- `min_body_bytes`: fail unless at least this many bytes arrive (up to 64 MiB). The body is counted and discarded beyond the first 1 MiB, which is all that keyword and JSON assertions see. A download that is cut off before reaching the minimum fails with "cut off".
- `min_kbps`: fail when the body arrives slower than this many kilobits per second, measured from the first byte to the last. It needs `min_body_bytes` of at least 65536, because a rate over a few bytes only measures connection setup.

Example, a 1 MiB file that must start within half a second and arrive at 2 Mbit/s or better:

```json
{"max_ttfb_ms": 500, "min_body_bytes": 1048576, "min_kbps": 2000}
```

TLS checks:

- `pin_txt`: name of a DNS TXT record holding the certificate's SHA-256 (hex, with or without colons, or base64; may follow `sha256=` or `sha256:`). The check fails if the live certificate's hash is not in the record, if the record cannot be read, or if it holds no hash. Publish both the old and new hash while rotating. `resolvers` picks the DNS servers; the system's are used otherwise. The hash is of the leaf certificate as sent, so the pin changes on every renewal unless the key and certificate are reused.

## libp2p peer reachability

A `libp2p` check takes a hostname (turned into `/dnsaddr/<hostname>`), a `/dnsaddr/...` multiaddr, or one peer's full address (`/ip4/203.0.113.7/tcp/2121/p2p/<id>`). It follows the `_dnsaddr` TXT records (lists may point at other lists, up to four levels), then dials every peer found over TCP with Noise and yamux, and asks each for its identify record. Because the handshake proves the peer holds the key for the id in the address, an address answered by a different node counts as down.

- By default every dialable peer must answer. `min_up` accepts fewer, for lists that include community nodes you tolerate losing.
- `min_peers` fails the check when the list names fewer peers than that, which catches a record that was emptied or truncated even though the remaining peers are fine.
- The result lists each peer with its latency, agent version and error, so the incident shows which ones are down.
- At most 50 peers, 40 DNS lookups and 500 addresses are followed per run.

Limits: only TCP (with Noise and yamux) is dialled. A peer that publishes only QUIC, WebTransport or websocket addresses is shown as *unsupported*, not down, and does not count for or against `min_up`; if no peer in the list can be dialled, the check fails rather than passing vacuously. There is no baseline comparison of the peer count over time: use `min_peers`. Run the check from agents in more than one region to separate a peer that is down from a path that is broken.

The current agent protocol is minor 10. Core accepts agents up to two minors behind and warns at 8. Upgrade agents on minor 7 or earlier before upgrading core. Docker, UDP and MQTT need minor 7, Celestia needs 8 and [AI checks](ai-checks.md) need 9. Vendor feeds need 10. Minor 6 introduced [custom agents](custom-agents.md).


## Vendor status feeds

1. Create a dedicated upstream service such as GitHub Actions. Enable automatic resolution and choose who should receive the vendor incident.
2. In Checks, select **Vendor status (RSS / Atom)** and assign it to that service. Use an agent on protocol 10 or later. If hosted locations require domain verification, use a private agent for third-party feeds.
3. In Services, edit each affected application and select the vendor under **Depends on**. Set the longest hold you can tolerate. An open upstream incident holds new downstream failures. OpenDuty pages for persistent failures on release or when the hold expires. Existing pages stay active.

Try `https://www.githubstatus.com/history.atom`, `https://www.cloudflarestatus.com/history.rss` or a regional feed such as `https://status.aws.amazon.com/rss/ec2-us-east-1.rss`. Poll every 300 seconds to start (minimum 60). Use a direct HTTPS URL without credentials, query parameters or redirects. Responses are limited to 2 MiB.

The optional `config.title_contains` filter matches a case-insensitive substring in the incident title. A filter such as `Actions` misses generic titles like “Incident with GitHub Services”. Prefer a dedicated feed where available.

Statuspage feeds use the first bold status in each item's latest update. Investigating, identified and monitoring count as active. Resolutions and scheduled maintenance do not. RPC feeds can also use title prefixes such as `[Investigating]` and `[Resolved]`. Use feeds that update each entry in place. Separate updates in new entries cannot cancel older active entries. AWS disruption, degradation and impact notices count for 24 hours from publication, so long incidents may age out and earlier recovery may take time to appear.

The check aggregates all matching entries. A valid empty feed or no matching entries counts as healthy. A failed poll, malformed feed or unrecognized matching status without a known active incident records a failure in history without voting on incident state. Monitor feed reachability separately if you need alerts for polling failures.
