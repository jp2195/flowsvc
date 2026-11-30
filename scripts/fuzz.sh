#!/usr/bin/env bash
# Runs every Go fuzz target in the module for $1 each (default 30s). New
# parsing code gets a Fuzz target, and this picks it up without a Makefile
# edit. Go runs one fuzz target per invocation, hence the loop.
set -euo pipefail
cd "$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
t="${1:-30s}"
n=0
for pkg in $(go list ./...); do
  for f in $(go test -list '^Fuzz' "$pkg" | grep '^Fuzz' || true); do
    echo "== $pkg $f ($t)"
    go test "$pkg" -run '^$' -fuzz "^${f}\$" -fuzztime "$t"
    n=$((n + 1))
  done
done
echo "fuzzed $n target(s)"
