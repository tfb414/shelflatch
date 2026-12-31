#!/bin/sh
# Unpacks the finished check for this computer and runs it on the made-up
# database, as someone who downloads it would.
set -eu
cd "$(dirname "$0")/.."
case "$(uname -m)" in x86_64|amd64) A=amd64;; aarch64|arm64) A=arm64;; *) A=arm;; esac
N=shelflatch-check-$(uname -s | tr A-Z a-z)-$A
FROM=${1:-dist/release}
W=$(mktemp -d)
trap 'rm -rf "$W"' EXIT
(cd "$FROM" && grep " $N.tar.gz\$" SHA256SUMS | { sha256sum -c 2>/dev/null || shasum -a 256 -c; })
tar -xzf "$FROM/$N.tar.gz" -C "$W"
cp testdata/old.db "$W/copy.db"; chmod 400 "$W/copy.db"
C="$W/$N/shelflatch-check"
"$C" --version
"$C" "$W/copy.db" | grep -q 'rule    deny /private' || { echo "FAIL  the rules are missing"; exit 1; }
"$C" --hide-names "$W/copy.db" | tee "$W/out"
grep -q 'Limited in either way: 7' "$W/out" || { echo "FAIL  wrong counts"; exit 1; }
cmp testdata/old.db "$W/copy.db" || { echo "FAIL  the database changed"; exit 1; }
echo "ok    $N works"
