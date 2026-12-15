#!/usr/bin/env bash
# Points both PKGBUILDs at a release and fills in the checksums, from the release's own published SHA256SUMS (for the
# binaries) and from the source tarball GitHub serves for the tag. Run it when a release is published, review the diff,
# then push the output of make-aur.sh to the AUR. Needs the gh CLI and curl.
#
#   deploy/arch/update-pkgbuild.sh v1.0.0
set -euo pipefail
tag=${1:?release tag, such as v1.0.0}
ver=${tag#v}
here=$(cd "$(dirname "$0")" && pwd)
repo=${OPENDUTY_REPO:-openduty/openduty}
w=$(mktemp -d); trap 'rm -rf "$w"' EXIT
gh release download "$tag" --repo "$repo" --dir "$w" --pattern 'openduty-agent_SHA256SUMS'
sum() { awk -v f="./openduty-agent_${tag}_linux_$1" '$2 == f {print $1}' "$w/openduty-agent_SHA256SUMS"; }
amd=$(sum amd64); arm=$(sum arm64)
[ -n "$amd" ] && [ -n "$arm" ] || { echo "the release has no linux checksums for the agent" >&2; exit 1; }
curl -fsSL "https://github.com/$repo/archive/refs/tags/$tag.tar.gz" -o "$w/src.tar.gz" || { echo "could not download the source of $tag" >&2; exit 1; }
src=$(sha256sum "$w/src.tar.gz" | awk '{print $1}')
# The -bin package installs the license from the tag, so the tag must have one (v0.0.1 predates the LICENSE file).
curl -fsSL "https://raw.githubusercontent.com/$repo/$tag/LICENSE" -o "$w/LICENSE" || { echo "$tag has no LICENSE file: the packages need a release made after it was added" >&2; exit 1; }
lic=$(sha256sum "$w/LICENSE" | awk '{print $1}')
sed -i.bak -E "s/^pkgver=.*/pkgver=$ver/; s/^pkgrel=.*/pkgrel=1/" "$here/openduty-agent/PKGBUILD" "$here/openduty-agent-bin/PKGBUILD"
# Local files (sysusers, env, unit) are checked by makepkg against SKIP: they ship beside the PKGBUILD in the AUR repository.
python3 - "$here" "$src" "$amd" "$arm" "$lic" <<'PY'
import re, sys
here, src, amd, arm, lic = sys.argv[1:]
def sub(path, pairs):
    s = open(path).read()
    for pat, rep in pairs:
        s, n = re.subn(pat, rep, s, flags=re.M)
        assert n == 1, (path, pat)
    open(path, "w").write(s)
sub(f"{here}/openduty-agent/PKGBUILD", [(r"^sha256sums=\('[^']*'", f"sha256sums=('{src}'")])
sub(f"{here}/openduty-agent-bin/PKGBUILD", [
    (r"^sha256sums_x86_64=\('[^']*'\)", f"sha256sums_x86_64=('{amd}')"),
    (r"^sha256sums_aarch64=\('[^']*'\)", f"sha256sums_aarch64=('{arm}')"),
    (r"^sha256sums=\('SKIP' 'SKIP' 'SKIP' '[^']*'\)", f"sha256sums=('SKIP' 'SKIP' 'SKIP' '{lic}')"),
])
PY
rm -f "$here"/*/PKGBUILD.bak
echo "updated for $tag: review 'git diff deploy/arch', then publish with make-aur.sh"
