#!/usr/bin/env bash
# Adds new packages to the published repositories and pushes the result to a git branch that GitHub Pages serves.
# Older packages stay: the branch's existing .deb and .rpm files are kept and the signed metadata is rebuilt over
# old and new together, so people on an earlier version can still upgrade and pin.
#
#   GPG_KEY=<fingerprint> REPO_URL=https://... deploy/packaging/publish-pages.sh <new-packages-dir> <git-remote> [branch]
#
# The remote must accept a push from this process (in CI, an https URL with the workflow's token). Needs the tools
# build-repos.sh needs, plus git.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
new=$(realpath "${1:?new packages dir}"); remote=${2:?git remote}; branch=${3:-gh-pages}
work=$(mktemp -d); trap 'rm -rf "$work"' EXIT
all="$work/all"; mkdir -p "$all"
if git ls-remote --exit-code --heads "$remote" "$branch" >/dev/null 2>&1; then
	git clone -q --depth 1 --branch "$branch" "$remote" "$work/site"
	find "$work/site/apt/pool" "$work/site/rpm" \( -name '*.deb' -o -name '*.rpm' \) -exec cp -n {} "$all/" \; 2>/dev/null || true
else
	mkdir -p "$work/site"; git -C "$work/site" init -q -b "$branch"
	git -C "$work/site" remote add origin "$remote"
fi
cp -f "$new"/*.deb "$new"/*.rpm "$all/"
"$here/build-repos.sh" "$all" "$work/out"
# Replace the published tree (keeping .git), including a note for people who open the address in a browser.
find "$work/site" -mindepth 1 -maxdepth 1 ! -name .git -exec rm -rf {} +
cp -R "$work/out/." "$work/site/"
touch "$work/site/.nojekyll"
cat >"$work/site/index.html" <<HTML
<!doctype html><meta charset="utf-8"><title>OpenDuty package repositories</title>
<h1>OpenDuty package repositories</h1>
<p>Signed apt and dnf repositories for <code>openduty-agent</code> and <a href="https://github.com/openduty/openduty/blob/main/guides/probe.md">openduty-probe</a>. Instructions:
<a href="https://github.com/openduty/openduty/blob/main/guides/install.md">guides/install.md</a>.</p>
<p>Repository key fingerprint: <code>$(cat "$work/out/FINGERPRINT")</code></p>
HTML
cd "$work/site"
git add -A
if git diff --cached --quiet; then echo "nothing to publish"; exit 0; fi
git -c user.name="${GIT_AUTHOR_NAME:-openduty-release}" -c user.email="${GIT_AUTHOR_EMAIL:-release@users.noreply.github.com}" commit -q -m "Publish packages"
git push -q origin "HEAD:$branch"
echo "published to $remote ($branch)"
