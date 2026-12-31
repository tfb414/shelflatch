#!/bin/sh
# Starts a server on a scratch folder and runs scripts/ui.mjs against it.
set -eu
cd "$(dirname "$0")/.."
mkdir -p dist
CGO_ENABLED=0 go build -o dist/shelflatch ./cmd/shelflatch
W=$(mktemp -d)
PID=
trap '[ -z "$PID" ] || kill $PID 2>/dev/null || true; rm -rf "$W"' EXIT
mkdir "$W/files" "$W/state"
dist/shelflatch -r "$W/files" --state "$W/state/s.db" -p 18233 2>"$W/log" &
PID=$!
i=0; until curl -fs http://127.0.0.1:18233/health >/dev/null; do i=$((i+1)); [ $i -lt 100 ] || { cat "$W/log"; exit 1; }; sleep 0.1; done
PW=$(sed -n 's/^ *Password: *//p' "$W/log")
node scripts/ui.mjs http://127.0.0.1:18233 "$W/files" "$PW" "${SHOTS:-dist/shots}"
