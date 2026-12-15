#!/usr/bin/env bash
# Recomputes deploy/nix/vendor-hash, the pin on every Go dependency, after go.mod or go.sum changed (or on first use).
# Needs Nix with flakes. It builds once with a placeholder hash and reads the real one from Nix's error.
#
#   deploy/nix/update-hash.sh
set -euo pipefail
cd "$(dirname "$0")/../.."
f=deploy/nix/vendor-hash
echo "sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=" >"$f"
[ -n "${FLAKE:-}" ] || git add -N "$f" flake.nix deploy/nix 2>/dev/null || true
out=$(nix --extra-experimental-features 'nix-command flakes' build "${FLAKE:-.}#openduty-agent" --no-link 2>&1 || true)
# Plain shell, so it needs nothing beyond Nix itself: the word that starts with sha256- on the "got:" line of the mismatch.
hash=""
printf '%s\n' "$out" >"$f.log"
while IFS= read -r line; do
	case "$line" in
	*"got:"*) for word in $line; do case "$word" in sha256-*) hash=$word ;; esac; done; break ;;
	esac
done <"$f.log"
rm -f "$f.log"
[ -n "$hash" ] || { printf '%s\n' "$out" >&2; echo "could not read the hash from the build output" >&2; exit 1; }
echo "$hash" >"$f"
echo "vendor-hash: $hash"
