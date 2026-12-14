#!/usr/bin/env bash
# Builds openduty-agent_<version>_<arch>.deb and .rpm from existing release binaries. It compiles nothing.
#
#   deploy/packaging/build-packages.sh <version> <out-dir> <amd64-binary> <arm64-binary>
#
# <version> is the release tag (v1.2.3 or 1.2.3). A pre-release such as 1.2.3-rc1 is sorted before 1.2.3 by both
# package managers (written 1.2.3~rc1 in a deb and 1.2.3 with release rc1 in an rpm, which nfpm does for us).
set -euo pipefail
cd "$(dirname "$0")/../.."
version=${1:?version}; out=${2:?out dir}; amd64=${3:?amd64 binary}; arm64=${4:?arm64 binary}
version=${version#v}
NFPM_VERSION=${NFPM_VERSION:-v2.43.0}
mkdir -p "$out"
work=$(mktemp -d); trap 'rm -rf "$work"' EXIT
# The packaged unit is the one in deploy/systemd, with the binary where packages put it.
sed 's|^ExecStart=/usr/local/bin/openduty-agent$|ExecStart=/usr/bin/openduty-agent|' deploy/systemd/openduty-agent.service >"$work/openduty-agent.service"
grep -q '^ExecStart=/usr/bin/openduty-agent$' "$work/openduty-agent.service" || { echo "ExecStart rewrite did not apply" >&2; exit 1; }
# The config template; tests point this at a changed copy to prove an upgrade still keeps local edits.
envfile=$(realpath "${ENV_FILE:-deploy/packaging/agent.env}")
nfpm=${NFPM:-"go run github.com/goreleaser/nfpm/v2/cmd/nfpm@$NFPM_VERSION"}
for arch in amd64 arm64; do
	bin=$amd64; [ "$arch" = arm64 ] && bin=$arm64
	sed -e "s|@VERSION@|$version|g" -e "s|@ARCH@|$arch|g" -e "s|@BIN@|$(cd "$(dirname "$bin")" && pwd)/$(basename "$bin")|g" -e "s|@UNIT@|$work/openduty-agent.service|g" -e "s|@ENVFILE@|$envfile|g" \
		deploy/packaging/nfpm.yaml >"$work/nfpm-$arch.yaml"
	for fmt in deb rpm; do
		$nfpm package --config "$work/nfpm-$arch.yaml" --packager $fmt --target "$out/"
	done
done
ls -1 "$out"
