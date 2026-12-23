#!/usr/bin/env bash
# Runs tests/unit.js against index.html in headless Chrome (no Node needed).
# Needs python3 and Chrome or Chromium.
set -uo pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BROWSER=$(command -v google-chrome || command -v google-chrome-stable || command -v chromium || command -v chromium-browser) ||
    { echo "SKIP: no Chrome or Chromium"; exit 0; }
command -v python3 >/dev/null || { echo "SKIP: python3 missing"; exit 0; }
WORK=$(mktemp -d)
PORT=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
python3 -m http.server "$PORT" --bind 127.0.0.1 --directory "$DIR" >"$WORK/http.log" 2>&1 &
SERVER=$!
trap 'kill $SERVER 2>/dev/null; rm -rf "$WORK"' EXIT
for _ in $(seq 20); do curl -sf -o /dev/null "http://127.0.0.1:$PORT/tests/unit.html" && break; sleep 0.25; done
args=(--headless=new --disable-gpu --no-first-run --user-data-dir="$WORK/profile" --virtual-time-budget=5000 --dump-dom)
((EUID != 0)) || args+=(--no-sandbox)
"$BROWSER" "${args[@]}" "http://127.0.0.1:$PORT/tests/unit.html" 2>/dev/null |
    sed -n '/<pre id="out">/,/<\/pre>/p' | sed 's/<[^>]*>//g; s/&amp;/\&/g; s/&lt;/</g; s/&gt;/>/g; s/&quot;/"/g' | grep -v '^$' >"$WORK/out"
cat "$WORK/out"
passed=$(grep -c '^PASS' "$WORK/out"); failed=$(grep -c '^FAIL' "$WORK/out")
grep -qx DONE "$WORK/out" || { echo "FAIL: the tests did not finish"; failed=$((failed + 1)); }
echo "Page unit tests: $passed passed, $failed failed"
((failed == 0))
