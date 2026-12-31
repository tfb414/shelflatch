#!/bin/sh
# Builds the release archives into dist/release.
#   sh scripts/build.sh VERSION [check]
# With "check", only the read-only check is built, not the server.
set -eu
cd "$(dirname "$0")/.."
V=${1:?version}
ONLY=${2:-all}
case "$ONLY" in all|check) ;; *) echo "the second word can only be: check"; exit 1;; esac
OUT=dist/release
rm -rf "$OUT"; mkdir -p "$OUT"
# archive PROGRAM OS/ARCH FILE...
archive() {
  p=$1 t=$2; shift 2
  n=$p-$(echo "$t" | tr / -)
  mkdir "$OUT/$n"
  GOOS=${t%/*} GOARCH=${t#*/} GOARM=7 CGO_ENABLED=0 go build -p 2 -trimpath -ldflags "-s -w -X main.version=$V" -o "$OUT/$n/$p" "./cmd/$p"
  cp "$@" "$OUT/$n/"
  tar -C "$OUT" -czf "$OUT/$n.tar.gz" "$n"
  rm -r "${OUT:?}/$n"
}
for t in linux/amd64 linux/arm64 linux/arm darwin/arm64 darwin/amd64; do
  # The read-only check, on its own, for people who do not want the server.
  archive shelflatch-check $t LICENSE NOTICE.md docs/check.md
  [ "$ONLY" = check ] || archive shelflatch $t LICENSE NOTICE.md README.md
done
# Windows compiles, but is not offered until someone has tested it there.
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -p 2 -o /dev/null ./cmd/shelflatch
cd "$OUT"
{ shasum -a 256 *.tar.gz 2>/dev/null || sha256sum *.tar.gz; } >SHA256SUMS
cat SHA256SUMS
