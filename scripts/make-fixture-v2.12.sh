#!/bin/sh
# Makes testdata/old-v2.12.db with the real File Browser v2.12.0 (March 2021),
# to check that databases from years ago can be taken over.
#   OLD=path/to/filebrowser sh scripts/make-fixture-v2.12.sh
set -eu
cd "$(dirname "$0")/.."
OLD=$(cd "$(dirname "${OLD:?path to the v2.12.0 program}")" && pwd)/$(basename "$OLD")
W=$(mktemp -d /tmp/shelflatch-fixture.XXXXXX)
PID=
trap '[ -z "$PID" ] || kill $PID 2>/dev/null || true; rm -rf "$W"' EXIT
export HOME="$W"
mkdir -p "$W/files/team"; echo t >"$W/files/team/t.txt"
fb() { (cd "$W" && "$OLD" "$@" -d "$W/old.db" >"$W/out" 2>&1) || { cat "$W/out"; exit 1; }; }
fb config init -r "$W/files" -a 127.0.0.1 -p 8080
fb users add admin fixture-admin-pw --perm.admin
fb users add bob fixture-bob-pw --scope /team --perm.delete=false
fb rules add /private -u bob
(cd "$W" && exec "$OLD" -d "$W/old.db" -r "$W/files" -a 127.0.0.1 -p 18232 >"$W/log" 2>&1) &
PID=$!
U=http://127.0.0.1:18232
i=0; until curl -fs $U/health >/dev/null 2>&1; do i=$((i+1)); [ $i -lt 100 ] || { cat "$W/log"; exit 1; }; sleep 0.1; done
T=$(curl -fsS $U/api/login -d '{"username":"bob","password":"fixture-bob-pw"}')
curl -fsS -o /dev/null -H "X-Auth: $T" -X POST $U/api/share/t.txt -d '{}'
curl -fsS -o /dev/null -H "X-Auth: $T" -X POST $U/api/share/ -d '{"password":"link-password"}'
kill $PID; wait $PID 2>/dev/null || true; PID=
fb config set -r /srv
cp "$W/old.db" testdata/old-v2.12.db; chmod 644 testdata/old-v2.12.db
echo "Wrote testdata/old-v2.12.db"
