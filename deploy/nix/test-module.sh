#!/bin/sh
# Checks, without a VM, that the NixOS module's sandbox equals the packaged systemd unit's, so the two cannot drift. Needs Nix
# with flakes. The VM test (nix flake check) boots the module; this one runs anywhere Nix does.
#
#   deploy/nix/test-module.sh            (from the repository root; FLAKE=path:. to ignore git tracking)
set -eu
cd "$(dirname "$0")/../.."
flake=${FLAKE:-.}
sys=$(nix --extra-experimental-features 'nix-command flakes' eval --raw --impure --expr builtins.currentSystem)
out=$(nix --extra-experimental-features 'nix-command flakes' eval --json --impure --expr "import ./deploy/nix/drift.nix { flake = builtins.getFlake (toString ./.); system = \"$sys\"; }")
echo "module vs shipped unit: $out"
[ "$out" = "[]" ] || { echo "FAIL: the NixOS module and the packaged unit disagree" >&2; exit 1; }
echo "PASS"
