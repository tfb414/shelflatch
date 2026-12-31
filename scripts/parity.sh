#!/bin/sh
# Compares Shelflatch with the original, user by user. See scripts/parity.
#   OLD=path/to/filebrowser sh scripts/parity.sh
set -eu
cd "$(dirname "$0")/.."
OLD=${OLD:-.tools/old/x/filebrowser}
[ -x "$OLD" ] || { echo "The original v2.63.23 binary is not at $OLD. Set OLD=path."; exit 1; }
mkdir -p dist
CGO_ENABLED=0 go build -o dist/shelflatch ./cmd/shelflatch
exec go run ./scripts/parity -old "$OLD" -new dist/shelflatch "$@"
