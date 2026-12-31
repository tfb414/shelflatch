#!/bin/sh
# Makes testdata/old.db with the real File Browser v2.63.23. All users,
# passwords and files in it are made up. Needs the original binary:
#   OLD=path/to/filebrowser sh scripts/make-fixture.sh
set -eu
cd "$(dirname "$0")/.."
OLD=${OLD:-.tools/old/x/filebrowser}
[ -x "$OLD" ] || { echo "The original binary is not at $OLD. Set OLD=path."; exit 1; }
OLD=$(cd "$(dirname "$OLD")" && pwd)/$(basename "$OLD")
W=$(mktemp -d /tmp/shelflatch-fixture.XXXXXX)
PID=
trap '[ -z "$PID" ] || kill $PID 2>/dev/null || true; rm -rf "$W"' EXIT
export HOME="$W" # keep any personal File Browser config out of this
DB="$W/old.db"
fb() { (cd "$W" && "$OLD" "$@" -d "$DB" >"$W/out" 2>&1) || { cat "$W/out"; exit 1; }; }
add() { n=$1; shift; fb users add "$n" "fixture-$n-pw" "$@"; }

mkdir "$W/files"
go run ./scripts/parity -tree "$W/files"
fb config init -r "$W/files" -a 127.0.0.1 -p 8080
fb rules add /global-secret

NO="--perm.create=false --perm.rename=false --perm.modify=false --perm.delete=false --perm.share=false"
add admin --perm.admin
add reader --scope /team $NO
add ruled
fb rules add /private -u ruled
fb rules add /private/open --allow -u ruled
fb rules add /docs/private -u ruled
fb rules add /mixed -u ruled
add regex
fb rules add '\.key$' --regex -u regex
fb rules add '^/docs/[^/]*/deep' --regex -u regex
add writer --scope team --perm.share=false
fb rules add /closed -u writer
add adder $NO --perm.create=true
add nothing $NO --perm.download=false
add dots --scope /team --hideDotfiles --lockPassword
add allowlist
fb rules add / -u allowlist
fb rules add /docs --allow -u allowlist
fb rules add /docs/keys/ -u allowlist
add unshared
add deep --scope ./docs/ --perm.delete=false

(cd "$W" && exec "$OLD" -d "$DB" -r "$W/files" -a 127.0.0.1 -p 18232 >"$W/log" 2>&1) &
PID=$!
U=http://127.0.0.1:18232
i=0; until curl -fs $U/health >/dev/null 2>&1; do i=$((i+1)); [ $i -lt 100 ] || { cat "$W/log"; exit 1; }; sleep 0.1; done
token() { curl -fsS $U/api/login -d "{\"username\":\"$1\",\"password\":\"fixture-$1-pw\"}"; }
# share NAME USER PATH BODY
share() {
  id=$(curl -fsS -H "X-Auth: $(token "$2")" "$U/api/share$3" -d "$4" | sed 's/.*"hash":"\([^"]*\)".*/\1/')
  printf '%s  "%s": "%s"' "$SEP" "$1" "$id" >>"$W/links"
  SEP=",
"
}
SEP=
share file-open admin /readme.txt '{}'
share folder-open admin /docs '{}'
share folder-with-rules ruled /docs '{}'
share folder-regex regex /docs '{}'
share folder-password admin /docs '{"password":"link-password"}'
share file-password deep /guide.txt '{"password":"link-password"}'
share expires-later admin /docs '{"expires":"40000","unit":"days"}'
share expired admin /docs '{"expires":"1","unit":"seconds"}'
share owner-lost-right unshared /docs '{}'
share hidden-folder dots /.hidden '{}'
share scoped deep / '{}'
share through-link admin /docs/to-private '{}'
kill $PID; wait $PID 2>/dev/null || true; PID=
fb users update unshared --perm.share=false
fb config set -r /srv
sleep 1
mkdir -p testdata
{ echo "{"; cat "$W/links"; echo; echo "}"; } >testdata/links.json
cp "$DB" testdata/old.db
chmod 644 testdata/old.db
echo "Wrote testdata/old.db and testdata/links.json"
