#!/usr/bin/env bash
# Day 9 release: verify, export or import the offline Go module cache against the manifest committed next to this script.
#
# usage: tools/day9/release/modcache.sh verify <gomod-dir>
#        tools/day9/release/modcache.sh export <gomod-dir> <out.tar>   (verifies first; deterministic tar; prints its sha256)
#        tools/day9/release/modcache.sh import <in.tar> <new-dir>       (extracts, then verifies)
#
# The cache is the only build input that is not in git (GOPROXY=off builds). MODCACHE-MANIFEST.sha256 lists every file
# with its sha256 (LC_ALL=C sorted, "./relative/path"); a cache that differs in any byte, adds or drops a file is refused.
# The tar is reproducible (sorted names, mtime 0, uid/gid 0, mode 0444, GNU format), so its sha256 is the same on every host.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
manifest=$here/MODCACHE-MANIFEST.sha256
want=$(sha256sum "$manifest" | cut -c1-64)
verify() {
  local d=$1 got
  [ -d "$d" ] || { echo "MODCACHE_MISSING $d"; return 2; }
  [ -z "$(find "$d" -type l -print -quit)" ] || { echo "MODCACHE_HAS_SYMLINKS $d"; return 3; }
  got=$(cd "$d" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum | cut -c1-64)
  if [ "$got" = "$want" ]; then echo "MODCACHE_OK manifest=$want files=$(wc -l < "$manifest")"; return 0; fi
  echo "MODCACHE_MISMATCH manifest=$want got=$got"; return 4
}
case "${1:-}" in
verify) verify "${2:?gomod dir}" ;;
export)
  src=${2:?gomod dir}; out=${3:?out.tar}
  [ ! -e "$out" ] || { echo "REFUSED $out exists"; exit 1; }
  verify "$src"
  (cd "$src" && find . -type f -print0 | LC_ALL=C sort -z |
    tar --null --no-recursion --mtime=@0 --owner=0 --group=0 --numeric-owner --mode=0444 --format=gnu -cf - -T -) > "$out"
  echo "MODCACHE_TAR $(sha256sum "$out" | cut -c1-64) $(stat -c %s "$out") bytes $out" ;;
import)
  in=${2:?in.tar}; dst=${3:?new dir}
  [ ! -e "$dst" ] || { echo "REFUSED $dst exists"; exit 1; }
  mkdir -p "$dst" && tar -xf "$in" -C "$dst" --no-same-owner
  chmod -R a-w "$dst"
  verify "$dst" ;;
*) sed -n 2,6p "$0"; exit 64 ;;
esac
