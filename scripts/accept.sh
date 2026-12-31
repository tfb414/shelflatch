#!/bin/sh
# The whole trip with curl: take over an old database, log in with an old
# password, upload with an interruption, open an old link, end a session, and
# measure memory. Everything happens in a scratch folder.
set -eu
cd "$(dirname "$0")/.."
mkdir -p dist
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o dist/shelflatch ./cmd/shelflatch
W=$(mktemp -d)
PID=
trap '[ -z "$PID" ] || kill $PID 2>/dev/null || true; rm -rf "$W"' EXIT
U=http://127.0.0.1:18231
say() { echo "ok    $*"; }
die() { echo "FAIL  $*"; cat "$W/log"; exit 1; }
code() { curl -s -o /dev/null -w '%{http_code}' "$@"; }
sha() { (shasum -a 256 2>/dev/null || sha256sum) | cut -d' ' -f1; }
rss() { ps -o rss= -p $PID | tr -d ' '; }

mkdir "$W/files" "$W/db"
go run ./scripts/parity -tree "$W/files"
cp testdata/old.db "$W/db/filebrowser.db"
OLDSUM=$(sha <"$W/db/filebrowser.db")
HOME="$W" dist/shelflatch -r "$W/files" -d "$W/db/filebrowser.db" -a 127.0.0.1 -p 18231 2>"$W/log" &
PID=$!
i=0; until curl -fs $U/health >/dev/null; do i=$((i+1)); [ $i -lt 100 ] || die "no answer"; sleep 0.1; done
[ "$(sha <"$W/db/filebrowser.db")" = "$OLDSUM" ] || die "the old database changed"
say "took over the old database and left it unchanged"

C="$W/cookies"
[ "$(code -c "$C" $U/api/login -d '{"username":"admin","password":"fixture-admin-pw"}')" = 200 ] || die "login"
say "an old password works"
curl -fs -b "$C" "$U/api/files?path=/" | grep -q '"readme.txt"' || die "list"
say "listing"

dd if=/dev/urandom of="$W/big" bs=1048576 count=200 2>/dev/null
SIZE=$((200 * 1048576)); STEP=$((8 * 1048576))
ID=$(curl -fs -b "$C" $U/api/uploads -d "{\"path\":\"/big.bin\",\"size\":$SIZE}" | sed 's/.*"id":"\([^"]*\)".*/\1/')
AT=0; CUT=
while [ $AT -lt $SIZE ]; do
  dd if="$W/big" of="$W/part" bs=1048576 skip=$((AT / 1048576)) count=8 2>/dev/null
  if [ -z "$CUT" ] && [ $AT -ge $((SIZE / 2)) ]; then
    CUT=yes
    # Drop the connection in the middle of a piece.
    curl -s -m 1 --limit-rate 2M -b "$C" -X PATCH -H "Upload-Offset: $AT" --data-binary @"$W/part" $U/api/uploads/$ID >/dev/null && die "was not interrupted"
    sleep 1
    NOW=$(curl -fs -b "$C" $U/api/uploads/$ID | sed 's/.*"offset":\([0-9]*\).*/\1/')
    say "connection cut at $AT; the server kept everything up to $NOW"
    [ "$NOW" -ge $AT ] || die "lost data"
    dd if="$W/big" bs=1048576 2>/dev/null | tail -c +$((NOW + 1)) | head -c $((AT + STEP - NOW)) >"$W/part"
    curl -fs -b "$C" -X PATCH -H "Upload-Offset: $NOW" --data-binary @"$W/part" $U/api/uploads/$ID >/dev/null || die "resume"
  else
    curl -fs -b "$C" -X PATCH -H "Upload-Offset: $AT" --data-binary @"$W/part" $U/api/uploads/$ID >/dev/null || die "piece at $AT"
  fi
  AT=$((AT + STEP))
done
[ "$(curl -fs -b "$C" "$U/api/raw?path=/big.bin" | sha)" = "$(sha <"$W/big")" ] || die "the file differs"
say "200 MB uploaded in pieces, SHA-256 equal"

link() { sed -n "s/.*\"$1\": \"\([^\"]*\)\".*/\1/p" testdata/links.json; }
[ "$(code "$U/api/public/dl/$(link file-open)")" = 200 ] || die "old link"
[ "$(code "$U/share/$(link folder-open)")" = 200 ] || die "old link page"
[ "$(code "$U/api/public/dl/$(link expired)")" = 404 ] || die "expired link"
[ "$(code "$U/api/public/dl/$(link folder-password)/guide.txt")" = 401 ] || die "link password"
say "old links work; the expired one and the one with a password do not open"

[ "$(code -b "$C" $U/api/me)" = 200 ] || die "session"
SID=$(curl -fs -b "$C" $U/api/sessions | sed 's/.*"id":"\([^"]*\)".*/\1/')
curl -fs -b "$C" -X DELETE $U/api/sessions/$SID || die "ending the session"
[ "$(code -b "$C" $U/api/me)" = 401 ] || die "the session still works"
say "an ended session gets 401 at once"

echo "memory after the trip: $(rss) KB"
sleep "${IDLE:-60}"
R=$(rss)
echo "memory after ${IDLE:-60} s idle: $R KB"
[ "$(uname)" != Darwin ] || [ "$R" -le 40960 ] || die "more than 40960 KB"
kill $PID; wait $PID 2>/dev/null || die "did not stop cleanly"
PID=
say "stopped cleanly"
echo "program size: $(wc -c <dist/shelflatch | tr -d ' ') bytes"
