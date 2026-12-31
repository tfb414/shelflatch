#!/bin/sh
# Builds the release archives into dist/release.   sh scripts/build.sh VERSION
set -eu
cd "$(dirname "$0")/.."
V=${1:?version}
OUT=dist/release
rm -rf "$OUT"; mkdir -p "$OUT"
for t in linux/amd64 linux/arm64 linux/arm darwin/arm64 darwin/amd64; do
  n=shelflatch-$(echo $t | tr / -)
  mkdir "$OUT/$n"
  GOOS=${t%/*} GOARCH=${t#*/} GOARM=7 CGO_ENABLED=0 go build -p 2 -trimpath -ldflags "-s -w -X main.version=$V" -o "$OUT/$n/shelflatch" ./cmd/shelflatch
  cp LICENSE NOTICE.md README.md "$OUT/$n/"
  tar -C "$OUT" -czf "$OUT/$n.tar.gz" "$n"
  rm -r "${OUT:?}/$n"
  # The read-only check, on its own, for people who do not want the server.
  c=shelflatch-check-$(echo $t | tr / -)
  mkdir "$OUT/$c"
  GOOS=${t%/*} GOARCH=${t#*/} GOARM=7 CGO_ENABLED=0 go build -p 2 -trimpath -ldflags "-s -w -X main.version=$V" -o "$OUT/$c/shelflatch-check" ./cmd/shelflatch-check
  cp LICENSE NOTICE.md docs/check.md "$OUT/$c/"
  tar -C "$OUT" -czf "$OUT/$c.tar.gz" "$c"
  rm -r "${OUT:?}/$c"
done
# Windows compiles, but is not offered until someone has tested it there.
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -p 2 -o /dev/null ./cmd/shelflatch
cd "$OUT"
{ shasum -a 256 *.tar.gz 2>/dev/null || sha256sum *.tar.gz; } >SHA256SUMS
cat SHA256SUMS
