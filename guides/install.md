# Install and releases

Five release binaries. Four also ship as OCI images, `openduty` (API, web UI,
timers), `openduty-notify` (delivery workers), `openduty-agent` (checks from a
vantage point) and `openduty-relay` (optional push relay). The fifth, `openduty-probe`, runs regional website checks. Only core and notify
touch Postgres.

## Pick a path

| You have | Use |
|---|---|
| One machine | [Standalone Compose](#standalone-compose), a source build (see the README) or the systemd units in `deploy/systemd` |
| Kubernetes | the Helm chart in `deploy/helm/openduty` |
| A remote site to check from | `openduty-agent` alone: the `.deb` or `.rpm` package (below), an Arch package or the Nix flake (below), Homebrew on macOS, `deploy/systemd/openduty-agent.service`, or the `agent` Helm/compose option |

Back up the database before you rely on any of these, and before every upgrade: see
[Backup, restore and upgrade](backup-restore-upgrade.md).

Postgres is not bundled in the chart. Create the three roles with
`deploy/bootstrap.sql` once, then run `openduty migrate` (the chart does this as
a pre-install/upgrade hook; the systemd set does it with `openduty-migrate.service`).
That keeps the owner credential out of the long-running processes.

```sh
helm install od deploy/helm/openduty --set existingSecret=od-secrets --set baseURL=https://od.example.com
```

The Secret holds `database-url`, `claim-database-url`, `owner-database-url`,
`signing-secret` (and optionally `admin-email`/`admin-password` for the first
boot, `metrics-token`, `twilio-*`, `llm-api-key`).

## Standalone Compose

Save [compose.release.yaml](../compose.release.yaml) by itself in an empty
directory. Use Docker Compose with support for inline `configs.content`.
The file includes the Postgres role setup. No source tree or GHCR login is
needed. The repository copy selects `v0.1.0`. For releases with a
`compose.release.yaml` attachment, that file defaults to the matching tag.

```sh
export COMPOSE_FILE=compose.release.yaml
docker compose pull
OPENDUTY_ADMIN_EMAIL=you@example.com OPENDUTY_ADMIN_PASSWORD='choose-a-long-password' \
  docker compose up -d --wait
docker compose ps
```

Open <http://localhost:8080/>. The admin credentials only initialize an empty
organization. Set `OPENDUTY_HTTP_PORT` in a local `.env` to change the loopback
port. To select a different published tag for all four OpenDuty images, set
`OPENDUTY_VERSION` before starting. Use a fresh project for a different version
or back up the database before upgrading. Startup runs migrations.

This is a local trial with development secrets. Before first boot on a shared
host, set unique values for `POSTGRES_PASSWORD`, `OPENDUTY_OWNER_PASSWORD`,
`OPENDUTY_APP_PASSWORD`, `OPENDUTY_CLAIM_PASSWORD` and `OPENDUTY_SIGNING_SECRET`
in a private `.env` file. Use URL-safe values such as separate outputs from
`openssl rand -hex 32`. Keep them stable across restarts.

The [agent](agents.md) profile needs a single-use enrolment token and uses
gRPC inside the Compose network. Start it with
`OPENDUTY_ENROL_TOKEN=odenr_... docker compose --profile agent up -d agent`.
The optional `push` profile starts the [relay](push-and-mobile.md). Mount
provider credentials in a Compose override before sending pushes.

Run `docker compose --profile '*' down` in the same shell to stop the stack.
The named volumes retain the database and identities. The default project
name is `openduty-release`, separate from the source build.

## Installing the agent from a package

Each release carries `openduty-agent` as a `.deb` and an `.rpm` for linux amd64 and arm64, built from the same signed
binaries as the release (nothing is compiled a second time; the release workflow checks that the binary in each package
is byte for byte the signed one). A package:

- installs the binary to `/usr/bin/openduty-agent` and the unit to `/usr/lib/systemd/system/openduty-agent.service`
  (the unit in `deploy/systemd`, with its hardening intact: no capabilities, `NoNewPrivileges`, strict filesystem
  protection);
- creates the `openduty-agent` system user and group (no login shell, no home directory);
- installs a fully commented `/etc/openduty/agent.env`, readable by root only, as a config file: an upgrade never
  overwrites your edits (dpkg keeps it; rpm keeps it and writes new defaults beside it);
- **does not enable or start the service.** It needs a server address and a single-use enrolment token first;
- adds no timer, cron job or update channel. The agent never updates itself. Upgrading is
  `apt upgrade openduty-agent` or `dnf upgrade openduty-agent`, when you choose; if the agent was running, the upgrade
  restarts it onto the new binary.

Removing the package stops and disables the service, and keeps `/etc/openduty/agent.env`, the user, and
`/var/lib/openduty-agent` (the agent's identity), so a reinstall comes back as the same agent. Delete those by hand to
forget it. ICMP checks still need the agent's group inside `net.ipv4.ping_group_range`; see [agents](agents.md).

### From the repositories (Debian, Ubuntu, Fedora, RHEL and relatives)

Both repositories are static files on GitHub Pages, signed with a repository key.

> **Not available until the project has created its repository signing key and enabled Pages.** The release workflow
> publishes the repositories only when the repository secret `PACKAGE_SIGNING_KEY` exists; until then the packages are on
> each release page (signed with cosign, below) and the commands here will not work. When the key exists its
> fingerprint is published here and in each release's workflow summary; compare it with what you download:
> `<fingerprint: not yet published>`.

```sh
# Debian, Ubuntu
curl -fsSL https://openduty.github.io/openduty/openduty-archive-keyring.gpg | sudo tee /etc/apt/keyrings/openduty.gpg >/dev/null
echo "deb [signed-by=/etc/apt/keyrings/openduty.gpg] https://openduty.github.io/openduty/apt stable main" | sudo tee /etc/apt/sources.list.d/openduty.list
sudo apt update && sudo apt install openduty-agent

# Fedora, RHEL and relatives
sudo curl -fsSL -o /etc/yum.repos.d/openduty.repo https://openduty.github.io/openduty/openduty-agent.repo
sudo dnf install openduty-agent
```

The apt metadata (`InRelease`) is signed, and it lists the hash of every package. The dnf repository signs both the
packages and `repomd.xml` (`gpgcheck=1` and `repo_gpgcheck=1`). Check the key before trusting it:
`gpg --show-keys --with-fingerprint openduty-archive-keyring.gpg`.

Older releases stay in the repositories, so you can pin a version.

**Key rotation and compromise.** The key is announced in release notes before it changes, and the new public key is
published at the same address, next to the old one for an overlap. To move, re-run the `curl` line for the key (apt) or
`dnf` imports the new `gpgkey` on the next install. If the key is ever compromised, the project revokes it, publishes a
new fingerprint here and in the release notes, and re-signs the repositories; until you have the new fingerprint,
install from a release page and verify with cosign instead. Nothing about the signing key can be rotated silently: a
client that has only the old key refuses repositories signed by another.

### From a release page, verifying with cosign

```sh
cosign verify-blob --bundle openduty-agent_1.0.0_amd64.deb.sigstore.json \
  --certificate-identity "$IDENTITY" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com openduty-agent_1.0.0_amd64.deb
sudo apt install ./openduty-agent_1.0.0_amd64.deb      # or: sudo dnf install ./openduty-agent-1.0.0-1.x86_64.rpm
```

`openduty-agent_packages_SHA256SUMS` lists every package. The version in the package is the release without the `v`;
`openduty-agent --version` and the agents page show the release tag.

### Homebrew (macOS)

The formula installs the release binary and a launchd service that reads `$(brew --prefix)/etc/openduty/agent.env`.
It does not start until you set a server and token and run `brew services start openduty-agent`.

> **Not available until the project creates a tap repository** (`homebrew-tap`) and gives the release workflow a
> token for it (`HOMEBREW_TAP_TOKEN`). Until then each release attaches the rendered `openduty-agent.rb`.

```sh
brew install openduty/tap/openduty-agent
```

### Arch Linux

Two packages for the AUR, with sources in `deploy/arch`:

- `openduty-agent` builds the agent from the source of a release tag with `makepkg` (a static binary, stamped with the
  release tag like the release build);
- `openduty-agent-bin` installs the release binary that the release workflow built and signed with cosign, and nothing is
  compiled. Prefer it if you want the binary you can verify with cosign; prefer the first if you want to build it yourself.
  The two conflict with each other.

Both create the `openduty-agent` user through `systemd-sysusers`, install the same unit as the deb and rpm (binary at
`/usr/bin`), keep `/etc/openduty/agent.env` as a `backup` file (an upgrade never overwrites your edits; pacman writes
`.pacnew` beside it), do not start the service, and add no timer. Upgrading is `pacman -Syu` when you choose; a running
agent restarts onto the new binary.

```sh
yay -S openduty-agent-bin          # or: paru -S openduty-agent-bin, or build it yourself:
git clone https://aur.archlinux.org/openduty-agent-bin.git && cd openduty-agent-bin && makepkg -si
```

> **Not published until the project creates the AUR packages.** An AUR account and an SSH key for it are needed once.
> After a release: `deploy/arch/update-pkgbuild.sh vX.Y.Z` points both PKGBUILDs at the release and fills in the checksums
> from the release's own `SHA256SUMS`; review the diff; `deploy/arch/make-aur.sh <package> <dir>` assembles each AUR
> repository (the PKGBUILD plus the files it installs, taken from this repository so they cannot drift), and you push them.
> Until then, to try one: run `update-pkgbuild.sh` for a release that exists, `make-aur.sh` into a directory, and `makepkg -si` there.

### Nix and NixOS

The examples below target the planned `v0.1.0` release. Until the tag exists,
pin a commit containing the flake instead.

The repository is a flake. It builds the agent from source (Nix does not use the signed release binaries; the source is
pinned by the flake lock, and every Go dependency by `deploy/nix/vendor-hash`) and ships a NixOS module.

```nix
# flake.nix of your system
inputs.openduty.url = "github:openduty/openduty/v0.1.0";   # a tag, so the source is pinned
# in the NixOS configuration:
imports = [ inputs.openduty.nixosModules.default ];
services.openduty-agent = {
  enable = true;
  server = "core.example.com:9090";
  # A file outside the Nix store (a sops-nix or agenix path, or one you make by hand) holding the single-use token for
  # the first start:   OPENDUTY_ENROL_TOKEN=odenr_...
  environmentFile = "/run/secrets/openduty-agent.env";
};
```

Or only the package: `nix run github:openduty/openduty#openduty-agent -- --version`.

The module runs the agent as its own unprivileged user with the same sandbox as the packaged unit (no capabilities,
`NoNewPrivileges`, strict filesystem protection, a private `/tmp`), keeps its identity in `/var/lib/openduty-agent`, and
adds no update timer: `nixos-rebuild` is how it is upgraded. `environmentFile` is read by systemd as root and is never
copied into the Nix store. Pass it as a string; a path literal would be copied into the store.

**Go version.** `go.mod` needs Go 1.27.5; nixpkgs shipped 1.27.4 on every branch when this was written. When nixpkgs is
older than `go.mod` asks for, the flake builds the toolchain from the official source tarball, pinned by
`deploy/nix/go-src-hash` (checked against the checksum go.dev publishes), and uses nixpkgs' own Go as soon as it is new
enough. That toolchain build takes a while the first time.

**Maintaining it.** At each release set `deploy/nix/version` to the release, and run `deploy/nix/update-hash.sh` whenever
`go.mod` or `go.sum` changes (CI fails with a stale hash). A package for nixpkgs itself is a separate submission and has not
been made; the flake does not wait on it.

## Verifying a release

Release binaries, container images and the Helm chart are signed with
keyless [cosign](https://docs.sigstore.dev) (the signing identity is the release
workflow). Each binary ships with a `.sigstore.json` bundle and a `SHA256SUMS` file.

```sh
TAG=v0.1.0
IDENTITY="https://github.com/openduty/openduty/.github/workflows/release.yml@refs/tags/$TAG"
cosign verify-blob --bundle "openduty_${TAG}_linux_amd64.sigstore.json" \
  --certificate-identity "$IDENTITY" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com "openduty_${TAG}_linux_amd64"
cosign verify "ghcr.io/openduty/openduty:$TAG" --certificate-identity "$IDENTITY" --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

Images are multi-arch (amd64, arm64), distroless, non-root, and carry a
provenance attestation and SBOM. CI runs `govulncheck` against each artifact's
linked binary separately.

## Agents are never updated remotely

There is no auto-update, and no channel through which core can push code to an
agent: the agent cannot spawn processes or load plugins, and a test
(`internal/archtest`) fails the build if it ever could. Upgrade an agent by
replacing its binary or image. Core accepts agents up to two protocol minor
versions old, and the agents page shows who is behind.

## What has and has not been run

Run on a developer machine against the same commands the workflows use:

- `govulncheck` on each of the four linked binaries. It found 17 known
  vulnerabilities in the core and agent (gRPC, `x/net`, `x/crypto`) and 4 in the
  notify binary (`x/crypto`); the dependencies were upgraded and all four binaries
  now scan clean. The release workflow runs the same scan first and publishes
  nothing if it fails.
- The full release build matrix (4 artifacts x linux/darwin x amd64/arm64) and
  its checksums, with the version stamped into every binary.
- All four container images: they build, run as `nonroot`, and report their version
  with every capability dropped and a read-only filesystem.
- `helm lint`, `helm template`, and packaging with an app version (the image tag
  follows it).
- `systemd-analyze verify` on every unit in a Debian container: no warnings, and a
  deliberately misspelled directive is reported, so the check can fail.
- `actionlint` on both workflows.

The CI workflow (tests, `govulncheck` per artifact, chart, unit verification and
image checks) has run on GitHub and passes.

**First release, v0.0.1:** the release workflow ran. Verified afterwards: the
binary signature (keyless cosign, from the release workflow's identity), the
checksums, the signatures on all four images, both architectures on every image,
anonymous pulls, and that the images run and report their version with every
capability dropped. **Not signed:** the v0.0.1 Helm chart. Its signing step failed
(cosign had no registry login) and the chart was pushed unsigned; the workflow is
fixed for later releases, but that chart stays unsigned. **Still not run
against a real release:** the units were not run under a booted systemd for v0.0.1. The
release is not marked as a pre-release on GitHub. Pin the third-party actions by
commit SHA if your policy requires it.

**Packages (not yet in a release):** built and tested from this repository's CI and by hand, not from a tagged release.
In clean Debian 12, Ubuntu 24.04 and Fedora 41 containers: install, the user and group, the version stamp, `systemd-analyze
verify` with no output, the service neither enabled nor started, a root-only commented `agent.env`, an upgrade that keeps a
locally edited `agent.env` and the user, and a removal that keeps the config, the identity and the user. In a Debian
container with a booted systemd: the packaged unit starts the agent as `openduty-agent` with `NoNewPrivs` set and no
capabilities, owns its state directory, and stops cleanly. Signed apt and dnf repositories made with a throwaway key
install in those containers; a repository signed by a different key and a package changed after signing are refused;
publishing a second release keeps the first. Both CPU architectures are built; the install tests ran on the host's own
architecture (amd64 in CI, arm64 on the machine they were written on). **Not run:** the release-workflow jobs themselves
(they need a tag), the real signing key and Pages, publishing to the AUR (the packages are tested from this repository, not from a tagged release or the AUR), a nixpkgs submission, the Homebrew formula's install (it passes `ruby -c`, `brew style`'s
formula checks and rendering from the v0.0.1 checksums, but was not installed), RHEL, Alpine, an `apt` run on a
non-systemd host.

**Arch and Nix (not yet in a release):** `deploy/arch/test-arch.sh` builds both PKGBUILDs with `makepkg` in an `archlinux`
container and installs them with `pacman`: the version stamp, the user, `systemd-analyze verify`, every hardening line of the
repository's unit present in the packaged unit, no timer, the service not enabled, root-only `agent.env`, an upgrade that keeps
a locally edited `agent.env`, and a removal that keeps the user and identity. Breaking the `backup` entry, or the user, makes
it fail. `namcap` still reports three warnings we accept: the static binary has no PIE or full RELRO (it is built exactly as
the release is), and `agent.env` is not world readable on purpose. For Nix, in a `nixos/nix` container: the agent builds from
source with the pinned hashes and reports its version, `deploy/nix/test-module.sh` finds no difference between the module's
sandbox and the packaged unit (widening a capability makes it fail), and the NixOS machine test boots a machine with the
module and checks that the agent runs as its own user with no capabilities and no new privileges, that the sandbox properties
are set, that the token file is not in the store, and that there is no timer. **Run only under emulation:** Docker on an Apple-
silicon laptop has no KVM, so the amd64 Arch image and the aarch64 NixOS machine ran emulated; `systemd-analyze` there needs one
message ignored (its executability check is unsupported under emulation), which the test allows only when Docker is not on a
native amd64 host. CI runs both natively. **Not run:** x86_64 NixOS, macOS builds of the flake (the package is portable but
the agent is only meant for hosts you run checks from), the Arch `-bin` package from a real release URL.
