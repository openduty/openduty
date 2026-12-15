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

The site is a bare public DNS name. The API accepts three tools.

| Tool | Measurement |
| --- | --- |
| `http` | HTTPS GET on the root path, first response only. Reports status, bytes read (up to 1 MiB), DNS, TCP, TLS and time to first byte in milliseconds. TTFB includes connection setup. |
| `tls` | Certificate verification on port 443, issuer, covered names, validity dates in UTC and TLS version when a certificate is presented. |
| `dns` | Public IPv4 and IPv6 answers from the machine's resolver. |

HTTP 200 means the job ran. Read `ok`, `error`, `details`, `location`, `started_at` and `total_ms` in the response. A timeout or failed check is a measurement. HTTP 400, 401 and 429 indicate invalid input, bad credentials or an overloaded probe. A missing probe response does not imply a target outage.

Each process accepts four simultaneous checks, up to 60 checks per minute and 10 per hostname per minute. Requests are limited to 1 KiB and each check has an eight-second deadline. The coordinator must apply caller quotas and authorize jobs before forwarding them. There is no open proxy, browser runner, custom nameserver or arbitrary port option.

## Test

```sh
go test -race ./cmd/openduty-probe ./internal/probe ./internal/publicnet ./internal/archtest
deploy/packaging/test-probe.sh
```

The packaging test uses Docker with Debian and Fedora to exercise installation, an upgrade with edited configuration, authenticated health checks and removal.
