#!/usr/bin/env bash
# Build the pinned arena oracle binaries (episode-inspect, episode-archive)
# for ODYS parity tests. The arena tree is exported from the pinned revision
# with `git archive` (a read of the object store) into a scratch directory
# OUTSIDE the repository and built there; nothing in the checkout is touched.
# The binaries only ever run against ODYS-owned scratch copies (they create
# directories in any store root they are given).
#
# usage: scripts/build-oracle.sh        prints the bin directory on stdout
# env:   ODYS_ORACLE_REV   pinned revision (default: the pinned baseline revision)
#        ODYS_ORACLE_DIR   scratch directory (default: $TMPDIR/odys-oracle-<rev12>)
set -euo pipefail

rev="${ODYS_ORACLE_REV:-614ed667c29a4ca94f823b64965d1bf25f6b3009}"
here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repo="$(git -C "$here" rev-parse --show-toplevel)"
# The scratch directory is private to this run (scripts/lib/privdir.sh): a
# fresh mktemp directory, or ODYS_ORACLE_DIR when it is absolute, outside the
# repository and absent or an empty 0700 directory of this uid. Nothing that
# existed before is removed; the binaries are built into a temporary
# directory and renamed into place.
# shellcheck source=lib/privdir.sh
PRIVDIR_REPO="$repo" . "$here/scripts/lib/privdir.sh"
out="${ODYS_ORACLE_DIR:-}"
private_dir out "odys-oracle-${rev:0:12}" || exit 2

src="$out/src"
mkdir -m 0700 "$src" "$out/bin.tmp"
git -C "$repo" archive --format=tar "$rev" arena | tar -x -C "$src"
tree="$(git -C "$repo" rev-parse "$rev:arena")"

(
  cd "$src/arena"
  GOTOOLCHAIN=local GOFLAGS=-mod=readonly CGO_ENABLED=0 \
    go build -trimpath -o "$out/bin.tmp/" ./cmd/episode-inspect ./cmd/episode-archive
)
mv "$out/bin.tmp" "$out/bin"

inspect_sha="$(sha256sum "$out/bin/episode-inspect" | cut -d' ' -f1)"
archive_sha="$(sha256sum "$out/bin/episode-archive" | cut -d' ' -f1)"
cat >"$out/ORACLE.json" <<EOF
{
  "schema": "odys.oracle.v1",
  "arena_revision": "$rev",
  "arena_tree": "$tree",
  "go_version": "$(go env GOVERSION)",
  "build_flags": "-trimpath -mod=readonly CGO_ENABLED=0",
  "binaries": {
    "episode-archive": "$archive_sha",
    "episode-inspect": "$inspect_sha"
  }
}
EOF
echo "$out/bin"
