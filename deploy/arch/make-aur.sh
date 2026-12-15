#!/usr/bin/env bash
# Assembles what goes into an AUR repository (or any directory makepkg is run in) for one package: the PKGBUILD plus the
# files it installs. The unit and agent.env are taken from the repository's own copies, so the Arch packages cannot drift
# from the deb and rpm: the only change is the binary's path in the unit, /usr/bin as in the other packages.
#
#   deploy/arch/make-aur.sh <openduty-agent|openduty-agent-bin> <output directory>
set -euo pipefail
pkg=${1:?package: openduty-agent or openduty-agent-bin}
out=${2:?output directory}
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
[ -f "$here/$pkg/PKGBUILD" ] || { echo "unknown package $pkg" >&2; exit 2; }
mkdir -p "$out"
cp "$here/$pkg/PKGBUILD" "$out/PKGBUILD"
cp "$here/common/openduty-agent.sysusers" "$here/common/openduty-agent.install" "$out/"
cp "$root/deploy/packaging/agent.env" "$out/agent.env"
# The -bin package has no source tree to take the unit from; the source package reads it from the tarball it builds.
if [ "$pkg" = openduty-agent-bin ]; then
	sed 's|^ExecStart=.*|ExecStart=/usr/bin/openduty-agent|' "$root/deploy/systemd/openduty-agent.service" >"$out/openduty-agent.service"
fi
echo "$out"
