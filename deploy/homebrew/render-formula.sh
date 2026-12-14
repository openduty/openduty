#!/usr/bin/env bash
# Renders the formula for a release from the release's own checksum file.
#
#   deploy/homebrew/render-formula.sh <tag, e.g. v1.2.3> <openduty-agent_SHA256SUMS> > openduty-agent.rb
set -euo pipefail
tag=${1:?tag}; sums=${2:?SHA256SUMS file}; version=${tag#v}
sha() {
	local f="openduty-agent_${tag}_darwin_$1" s
	s=$(awk -v f="./$f" '$2 == f || $2 == "'"$f"'" {print $1}' "$sums")
	[[ $s =~ ^[0-9a-f]{64}$ ]] || { echo "no checksum for $f in $sums" >&2; exit 1; }
	echo "$s"
}
# Assigned first: a failure inside $(...) in an argument would not stop the script, and would print a formula with an empty checksum.
arm64=$(sha arm64); amd64=$(sha amd64)
sed -e "s|@VERSION@|$version|g" -e "s|@SHA_ARM64@|$arm64|" -e "s|@SHA_AMD64@|$amd64|" "$(dirname "$0")/openduty-agent.rb.tmpl"
