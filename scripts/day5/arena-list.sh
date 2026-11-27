#!/usr/bin/env bash
# List locally archived Day-5 episodes: episode ID, FINALIZED/INCOMPLETE/CORRUPT,
# archive SHA-256 when finalized, RunEnvelope state when recorded. No truth.
#
# usage: arena-list.sh <episode-store-root>
# binary: EPISODE_ARCHIVE_BIN (default: episode-archive on PATH), built from
#         arena/cmd/episode-archive with the pinned Docker Go toolchain.
set -euo pipefail

if [ "$#" -ne 1 ] || [ -z "$1" ]; then
	echo "usage: arena-list.sh <episode-store-root>" >&2
	exit 2
fi

bin="${EPISODE_ARCHIVE_BIN:-episode-archive}"
if ! command -v -- "$bin" >/dev/null 2>&1; then
	echo "arena-list.sh: episode-archive binary not found (set EPISODE_ARCHIVE_BIN)" >&2
	exit 127
fi

exec "$bin" list "$1"
