# Install and releases

Four artifacts, each its own binary and OCI image: `openduty` (API, web UI,
timers), `openduty-notify` (delivery workers), `openduty-agent` (checks from a
vantage point) and `openduty-relay` (optional push relay). Only core and notify
touch Postgres.

## Pick a path

| You have | Use |
|---|---|
| One machine | `docker compose up` (see the README); or the systemd units in `deploy/systemd` |
| Kubernetes | the Helm chart in `deploy/helm/openduty` |
| A remote site to check from | `openduty-agent` alone: `deploy/systemd/openduty-agent.service`, or the `agent` Helm/compose option |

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

## Verifying a release

Release binaries, container images and the Helm chart are signed with
keyless [cosign](https://docs.sigstore.dev) (the signing identity is the release
workflow). Each binary ships with a `.sigstore.json` bundle and a `SHA256SUMS` file.

```sh
cosign verify-blob --bundle openduty_v1.0.0_linux_amd64.sigstore.json \
  --certificate-identity-regexp '^https://github.com/<owner>/<repo>/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com openduty_v1.0.0_linux_amd64
cosign verify ghcr.io/<owner>/openduty:v1.0.0 --certificate-identity-regexp "$IDENTITY" --certificate-oidc-issuer https://token.actions.githubusercontent.com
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
fixed for later releases, but that chart stays unsigned. **Still not run:** the
units under a booted systemd (they pass `systemd-analyze verify` only). The
release is not marked as a pre-release on GitHub. Pin the third-party actions by
commit SHA if your policy requires it.
