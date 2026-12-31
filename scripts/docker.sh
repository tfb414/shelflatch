#!/bin/sh
# Builds the container image and takes over a made-up File Browser database
# with it. Needs Docker, and sudo to give the files to user 1000.
set -eu
cd "$(dirname "$0")/.."
IMAGE=shelflatch:test
W=$(mktemp -d)
NAME=shelflatch-test-$$
trap 'docker rm -f $NAME >/dev/null 2>&1 || true; sudo rm -rf "$W"' EXIT
U=http://127.0.0.1:18080
say() { echo "ok    $*"; }
die() { echo "FAIL  $*"; docker logs $NAME 2>&1 || true; exit 1; }
code() { curl -s -o /dev/null -w '%{http_code}' "$@"; }
wait_up() { i=0; until curl -fs $U/health >/dev/null; do i=$((i+1)); [ $i -lt 100 ] || die "no answer"; sleep 0.2; done; }

docker build -q -t $IMAGE . >/dev/null
say "built the image: $(docker image inspect -f '{{.Size}}' $IMAGE) bytes"

mkdir "$W/files" "$W/database" "$W/single"
go run ./scripts/parity -tree "$W/files"
cp testdata/old.db "$W/database/filebrowser.db"
cp testdata/old.db "$W/single/filebrowser.db"
sudo chown -R 1000:1000 "$W/files" "$W/database" "$W/single"
SUM=$(sudo sha256sum "$W/database/filebrowser.db" | cut -d' ' -f1)

docker run -d --name $NAME -p 127.0.0.1:18080:80 -v "$W/files:/srv" -v "$W/database:/database" $IMAGE >/dev/null
wait_up
[ "$(code -c "$W/jar" $U/api/login -d '{"username":"reader","password":"fixture-reader-pw"}')" = 200 ] || die "an old password"
curl -fs -b "$W/jar" "$U/api/files?path=/" | grep -q '"hello.txt"' || die "the user does not see the own folder"
curl -fs -b "$W/jar" "$U/api/files?path=/" | grep -q '"private"' && die "the user sees more than the own folder"
say "an old password works and the folder limit is kept"
[ "$(code -c "$W/admin" $U/api/login -d '{"username":"admin","password":"fixture-admin-pw"}')" = 200 ] || die "the admin login"

docker exec $NAME /shelflatch healthcheck || die "the health check"
say "the health check passes"

docker rm -f $NAME >/dev/null
docker run -d --name $NAME -p 127.0.0.1:18080:80 -v "$W/files:/srv" -v "$W/database:/database" $IMAGE >/dev/null
wait_up
[ "$(code -b "$W/admin" $U/api/me)" = 200 ] || die "the session is lost in a new container"
[ "$(sudo sha256sum "$W/database/filebrowser.db" | cut -d' ' -f1)" = "$SUM" ] || die "the old database changed"
say "a new container keeps the session, and the old database is unchanged"
docker rm -f $NAME >/dev/null

# With only the old database file mounted, new data would be lost with the container.
if docker run --name $NAME -v "$W/files:/srv" -v "$W/single/filebrowser.db:/database.db" $IMAGE >"$W/out" 2>&1; then die "started although its data would be lost"; fi
grep -q './shelflatch:/database' "$W/out" || { cat "$W/out"; die "the message has no volume line"; }
say "refuses to start when its data would be lost, and prints the line to add"
