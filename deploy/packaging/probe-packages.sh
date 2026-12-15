#!/usr/bin/env bash
# Build the two Linux binaries once, then package those exact bytes.
set -euo pipefail
cd "$(dirname "$0")/../.."
version=${1:-v0.0.0-dev}
out=${2:-dist/probe}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
for arch in amd64 arm64; do
  CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath \
    -ldflags "-s -w -X github.com/openduty/openduty/internal/version.Version=$version" \
    -o "$work/$arch" ./cmd/openduty-probe
done
deploy/packaging/build-packages.sh "$version" "$out" "$work/amd64" "$work/arm64" probe
(
  cd "$out"
  if command -v sha256sum >/dev/null; then
    sha256sum ./openduty-probe*.deb ./openduty-probe*.rpm > SHA256SUMS
  else
    shasum -a 256 ./openduty-probe*.deb ./openduty-probe*.rpm > SHA256SUMS
  fi
)
