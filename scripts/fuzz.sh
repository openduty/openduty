#!/usr/bin/env bash
# Runs every Fuzz target in the repository for a few seconds each (default 10). A crash leaves its input under
# the package's testdata/fuzz, which then runs on every ordinary `go test` as a regression test.
set -euo pipefail
cd "$(dirname "$0")/.."
secs="${1:-10}"
fail=0
while IFS=: read -r file fn; do
  pkg="./$(dirname "$file")"
  echo "== $pkg $fn"
  go test "$pkg" -run '^$' -fuzz "^${fn}\$" -fuzztime "${secs}s" || fail=1
done < <(grep -rEo --include='*_test.go' '^func (Fuzz[A-Za-z0-9_]+)' internal cmd | sed -E 's/:func /:/')
exit $fail
