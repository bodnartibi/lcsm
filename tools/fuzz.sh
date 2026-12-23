#!/usr/bin/env bash
# Runs every Go fuzz target of the module in the current folder, each for
# the given time (default 20s): go test -fuzz takes one target of one
# package at a time. New failing inputs land in testdata/fuzz/ of the
# package (commit them: they become regular test cases).
# Usage: tools/fuzz.sh [fuzztime]
set -euo pipefail
time=${1:-20s}
found=0
while IFS= read -r file; do
    pkg=./$(dirname "$file")
    for target in $(grep -oE '^func Fuzz[A-Za-z0-9_]+' "$file" | cut -d' ' -f2); do
        echo "== $pkg $target ($time)"
        go test -run '^$' -fuzz "^${target}\$" -fuzztime "$time" "$pkg"
        found=$((found + 1))
    done
done < <(find . -name '*_test.go' -not -path './vendor/*' -exec grep -l '^func Fuzz' {} + | sed 's#^\./##' | sort)
echo "$found fuzz targets ran for $time each"
