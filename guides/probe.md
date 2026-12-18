# OpenDuty regional probe

`openduty-probe` measures an HTTPS homepage, certificate or public DNS answer from the machine where it runs. It is an independent service for one-off checks. It holds no database credentials, enrolls no customer agents, schedules no checks and sends no pages. For scheduled monitoring, see [hosted locations](hosted-locations.md).

## Build and install

Run these commands from the repository root with the Go toolchain specified in `go.mod`. The build uses the same pinned nFPM version as the agent. Set `NFPM` to an existing executable to avoid downloading it.

```sh
deploy/packaging/probe-packages.sh
cd dist/probe
sha256sum -c SHA256SUMS
```

The default build creates unsigned development packages for Linux amd64 and arm64. For a versioned build, pass a version and an output directory, for example `deploy/packaging/probe-packages.sh v1.2.3 dist/probe/1.2.3`. Use a fresh directory per build. Release tags use the repository's signed release workflow. The local checksum file verifies file integrity only.

Install the package matching the machine. For example, on an arm64 Debian or Ubuntu machine use `sudo apt install ./openduty-probe_0.0.0~dev_arm64.deb`. On an x86-64 Fedora machine use `sudo dnf install ./openduty-probe-0.0.0~dev-1.x86_64.rpm`. The machine needs a system CA trust store for certificate verification.

The package installs a dedicated system user, a systemd unit and a root-only configuration file. It leaves the service disabled until you configure it. Edit `/etc/openduty/probe.env` as root. Set both variables and use a unique random token for each installation, generated with `openssl rand -hex 32`.

```ini
OPENDUTY_PROBE_LOCATION=fra-1
OPENDUTY_PROBE_TOKEN=replace-with-a-random-token
```

```sh
sudo systemctl enable --now openduty-probe
sudo systemctl status openduty-probe
```

To rotate or revoke the token, change it in the file and restart the service. Upgrades keep local settings and restart an already running probe.

## Run a check

The listener binds to `127.0.0.1:9187`. Keep the token on the coordinator and probe only. Use an authenticated, encrypted tunnel or reverse proxy for remote access. The service does not register with a coordinator automatically. Location IDs are operator-supplied labels. Verify the egress network separately before advertising a region.

With the matching token available to your local shell as `OPENDUTY_PROBE_TOKEN`, run:

```sh
curl -fsS -H "Authorization: Bearer $OPENDUTY_PROBE_TOKEN" http://127.0.0.1:9187/healthz
curl -fsS -H "Authorization: Bearer $OPENDUTY_PROBE_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"site":"example.com","tool":"http"}' http://127.0.0.1:9187/v1/check
```

The site is a bare public DNS name. Check the authenticated health response for available tools.

| Tool | Measurement |
| --- | --- |
| `http` | HTTPS GET on the root path, first response only. Reports status, bytes read (up to 1 MiB), DNS, TCP, TLS and time to first byte in milliseconds. TTFB includes connection setup. |
| `tls` | Certificate verification on port 443, issuer, covered names, validity dates in UTC and TLS version when a certificate is presented. |
| `dns` | Public IPv4 and IPv6 answers from the machine's resolver. With `record` or `resolver`, a typed query to a named public resolver (see below). |
| `tcp` | One TCP connection to port 443, with `details.tcp_ms` and `details.port` on success. |
| `icmp` | One unprivileged echo, with `details.sent`, `received`, `loss_percent` and, on reply, `avg_rtt_ms`. |

### Verified regional latency

TCP and ICMP are disabled by default. After confirming the owner authorizes checks of the specific public IP, configure each region with a JSON map of exact lowercase hostnames to canonical public addresses, for example in the systemd environment file (replace both example values).

```ini
OPENDUTY_PROBE_DESTINATIONS='{"example.com":"93.184.216.34"}'
```

The owner generates a private key with `openssl rand -hex 32`. Publish a TXT record at `_openduty-probe.example.com` with value `openduty-probe=` followed by the lowercase SHA-256 hex digest of the following bytes, with single spaces and no newline.

```sh
printf '%s %s %s' example.com 93.184.216.34 "$OWNER_KEY" | openssl dgst -sha256
```

The public JSON and MCP coordinator only offers HTTP, TLS and DNS. For TCP and ICMP, the authenticated owner’s backend sends `X-OpenDuty-Owner: <64-character private key>` alongside the regional bearer token on `POST /v1/check` with `{"site":"example.com","tool":"tcp"}` or `{"site":"example.com","tool":"icmp"}`. Keep both secrets server-side and out of logs. Never attach the owner key to anonymous requests. No port or IP input is accepted. Each request checks the TXT proof and current address membership through the system resolver, then uses only the pinned address. Missing approval, DNS failure or mismatch returns 403 `verification_required`. Removing the TXT takes effect after DNS caches expire. Remove the mapping and restart to revoke immediately. Both tools share ten attempts per IP per minute including failed DNS verification.

For website #28, check `/healthz.tools` at each location before dispatch. Preserve the existing single-location HTTP path without a region selection. Compare the same `tool` across regions, retaining successful rows when another region fails. Label `http` as HTTPS with `total_ms` and connection phases, `tcp` as TCP connect and `icmp` as echo RTT. Verification time is excluded. Treat missing responses, unsupported tools, non-200 responses and `probe_unavailable` (including missing ping socket permissions) as unavailable measurements. Show `no_reply` separately since networks can filter ICMP. TCP reports `check_failed` or `timeout` on connection failure. Never infer website downtime from a failed ping.

### Certificate details

The `tls` tool reports, in `details`: `endpoint_ip` (the address actually connected to), `handshake_ms`, `tls_version`, `subject`, `subject_dn`, `issuer`, `issuer_dn`, `san` (DNS names), `san_ips`, `sha256` (of the leaf certificate, hex), `not_before` and `not_after` (UTC, RFC 3339), `days_left`, `expires_in_secs` (negative once expired), `chain_len` and `self_signed`. Three separate verdicts say what is wrong: `chain_ok` (the chain builds to a trusted root), `hostname_ok` (the name is covered) and `expired`. `trusted` is true only when the whole verification passed, and `verify_error` holds the reason when it did not. A certificate that is presented but not trusted is still shown, with `trusted: false`: retrieving a certificate says nothing about whether to trust it. If the handshake fails, only `endpoint_ip` is reported.

```json
{"location":"fra-1","site":"example.com","tool":"tls","ok":true,"total_ms":61,"details":{"endpoint_ip":"93.184.216.34","handshake_ms":48,"tls_version":"1.3","subject":"example.com","issuer":"Example CA","sha256":"9f2c…","san":["example.com","www.example.com"],"not_before":"2026-11-01T00:00:00Z","not_after":"2027-02-01T23:59:59Z","expires_in_secs":4579200,"expired":false,"hostname_ok":true,"chain_ok":true,"trusted":true}}
```

### Typed DNS queries

Add `record` (`A`, `AAAA`, `CNAME`, `TXT`, `MX`, `NS` or `CAA`) and/or `resolver` (`cloudflare` or `google`) to a `dns` job to ask that resolver for that record. The other field defaults to `A` and `cloudflare`. Without either field the job is the original address lookup, unchanged. Pick one resolver per run and send it to every location, so the answers are comparable.

The resolvers are public recursive resolvers, and results say so in `resolver_kind: "recursive"`. A recursive answer is that resolver's view, possibly cached, and is not the authoritative answer. The `authoritative` flag is reported as the resolver sent it. Custom nameservers are not available on this path; they stay on the existing lookup.

```json
{"location":"sin-1","site":"example.com","tool":"dns","record":"MX","resolver":"google","ok":true,"total_ms":23,"details":{"resolver":"google","resolver_kind":"recursive","resolver_address":"8.8.8.8:53","record":"MX","rcode":"NOERROR","authoritative":false,"recursion_available":true,"elapsed_ms":22,"answers":[{"name":"example.com.","type":"MX","ttl":3600,"data":"10 mail.example.com."}]}}
```

`rcode` is the resolver's response code. A name that does not exist, an empty answer and a resolver that refuses are measurements, each with its own `error`:

| `error` | Meaning |
| --- | --- |
| `nxdomain` | The resolver says the name does not exist. |
| `no_answer` | The name exists but has no records of that type. |
| `resolver_servfail`, `resolver_refused`, … | The resolver answered with that response code. |
| `resolver_unreachable` | No address of the resolver answered correctly. This is the probe's trouble, not an answer about the site. |
| `timeout` | The deadline passed. |

A reply is accepted only when its ID, question name, type and class match the query. Answers are capped at 64 per reply and 500 characters each, and control characters are replaced.

### Versions and refusals

`GET /healthz` lists what this version supports under `features`: `tls_details`, `dns_records` and `dns_resolvers`. A probe from before these features has no `features` key and answers a request with `record` or `resolver` with 400, so ask each probe only for what it lists. Every refusal has a stable `code` next to the sentence in `error`: `invalid_request` (400), `unauthorized` (401), `unknown_route` (404), `method_not_allowed` (405) and `busy` (429). A request with `record` or `resolver` on another tool, an unknown record or resolver, or a non-public site is `invalid_request`.

HTTP 200 means the job ran. Read `ok`, `error`, `details`, `location`, `started_at` and `total_ms` in the response. A timeout or failed check is a measurement. HTTP 400, 401 and 429 indicate invalid input, bad credentials or an overloaded probe. A missing probe response does not imply a target outage.

Each process accepts four simultaneous checks, up to 60 checks per minute and 10 per hostname per minute. Requests are limited to 1 KiB and each check has an eight-second deadline. The coordinator must apply caller quotas and authorize jobs before forwarding them. There is no open proxy, browser runner, custom nameserver or arbitrary port option.

## Test

```sh
go test -race ./cmd/openduty-probe ./internal/probe ./internal/publicnet ./internal/archtest
deploy/packaging/test-probe.sh
```

The packaging test uses Docker with Debian and Fedora to exercise installation, an upgrade with edited configuration, authenticated health checks, coordinator discovery and removal.

Run `go test -race ./cmd/openduty-probe -run TestRegional -count=1` for the local coordinator fixtures. Three authenticated workers use a fixture runner to contact a local TLS endpoint. On Linux the endpoint checks three distinct loopback source addresses. Other platforms check loopback only. These fixtures exercise dispatch without disabling public address checks in production.

## Regional pilot

The [Terraform example](../examples/regional-probes/main.tf) describes three Vultr hosts in Frankfurt, New Jersey and Singapore. It creates billable VMs if applied. For a syntax and provider check, run `terraform -chdir=examples/regional-probes init -backend=false` and `terraform -chdir=examples/regional-probes validate`. Supply the provider credential through the environment and select a Debian amd64 image, plan, existing SSH key and firewall group. Allow inbound SSH only from the operator and coordinator. Allow public HTTPS and DNS egress, block private destinations and metadata access from the service, and keep port 9187 closed externally. Keep worker credentials out of Terraform state.

On each host install the matching deb as above, set its location to the corresponding output key, generate a unique token and start the service. Verify SSH host keys independently. From the coordinator keep one supervised tunnel per worker, with a different local port for each. For example, for Frankfurt run

```sh
ssh -N -o ExitOnForwardFailure=yes -o ServerAliveInterval=30 \
  -L 127.0.0.1:19187:127.0.0.1:9187 operator@FRANKFURT_HOST
```

Check authenticated health through each tunnel. Run the worker HTTP example against a public HTTPS hostname you operate, one location at a time. Compare the direct server's peer IP, timestamp and source network with the expected provider and region. Avoid a CDN or forwarded client headers. Record that observed public IP as `outbound_ip`, then repeat after network changes. Discovery reports this operator observation. A heartbeat alone cannot confirm geography.

Budget for three monthly VM charges plus coordinator capacity, IPs, traffic overages and logging. For example, at an assumed $6 per host the workers cost $18/month before extras. Check regional pricing before deployment. At the global limit of 60 jobs/minute a 30-day month allows 2,592,000 worker jobs, up to about 2.47 TiB of HTTP body reads before protocol overhead. Track busy responses, unavailable results, latency and bandwidth before adding regions.

## Coordinator installation

Install the same package on a separate machine. In the root-only `/etc/openduty/probe.env`, leave the worker location and token unset and set this single line. Substitute the observed IPs and actual tokens. Repeat the worker object for each tunnel.

```ini
OPENDUTY_PROBE_COORDINATOR='{"max_locations":3,"trust_proxy":true,"workers":[{"id":"fra-1","city":"Frankfurt","provider":"Vultr","outbound_ip":"OBSERVED_IP","url":"http://127.0.0.1:19187","token":"WORKER_TOKEN"}]}'
```

Run `sudo systemctl enable --now openduty-probe`. Restart after registry edits. Rotate a credential on the worker first, restart it, then replace the coordinator copy and restart the coordinator. Revoke by stopping the worker or replacing its token and removing its registry entry. Discovery never returns URLs or tokens. Worker URLs must be HTTPS origins or HTTP on literal loopback. Redirects are refused.

Expose only the coordinator routes below through a local HTTPS proxy. With `trust_proxy` enabled the proxy must **overwrite** `X-Real-IP` with the verified client address on every request. Reject foreign browser origins at the proxy, restrict Host, and rate-limit discovery and MCP metadata. For direct local use omit `trust_proxy` to key quotas on the socket peer and ignore forwarded headers. Use one coordinator per quota domain. Limits are in memory and reset on restart.

## Public API and MCP

Website backends can proxy these routes without a customer session. Keep existing single-site tools on their original path when locations are omitted. The coordinator requires explicit selection. It has no scheduled monitoring routes or customer database.

```sh
base=http://127.0.0.1:9187
curl -fsS -H 'X-Real-IP: 127.0.0.1' "$base/v1/locations"
curl -fsS -H 'X-Real-IP: 127.0.0.1' -H 'Content-Type: application/json' \
  -d '{"site":"example.com","tool":"http","locations":["fra-1","ewr-1","sin-1"]}' "$base/v1/check"
```

* `GET /v1/locations` returns `max_locations` and `locations`. Each has `id`, `city`, `provider`, `outbound_ip`, `tools`, `healthy` and UTC `last_heartbeat` (null until first success). Authenticated health polling runs at startup and every 30 seconds with a two-second deadline. Check both the returned ID and health before routing traffic.
* `POST /v1/check` accepts the worker fields above plus one or more distinct IDs, or `["all"]` for healthy compatible probes in registry order up to the configured limit (1–10, up to 32 registered). Named probes are attempted even after a missed heartbeat. Invalid requests return 400, capacity or quota refusals 429 and an empty healthy selection 503. Requests are capped at 4 KiB.
* HTTP 200 returns `site`, `tool` and ordered `results`. Each contains `location`, UTC `started_at` and `state`. Measurements have `ok`, `total_ms`, optional `error` and worker `details` as above. States are `ok`, `error` and `timeout` for measurements. A missing, busy, invalid or unreachable worker yields `unavailable` with the dispatch timestamp and no target verdict. Never count that as an outage. Worker replies are limited to 128 KiB.
* `POST /mcp` accepts JSON-RPC over HTTP. Use `tools/list`, then `tools/call` with `list_locations` or `regional_check`. Pass the same JSON object as `params.arguments`. Parse `result.content[0].text` as the same API JSON. Check `result.isError` for request failures. Treat returned DNS and certificate strings as untrusted data. This public endpoint is separate from the authenticated incident MCP server.
* Each selected location costs one job, including failures. Both protocols share a fixed one-minute window of 15 jobs per client IP, 10 per normalized hostname and 60 overall. The coordinator admits up to 16 concurrent jobs without waiting and gives each batch nine seconds. Worker limits still apply.
