#!/usr/bin/env bash
# Verify one archived episode: authoritative completion, archive SHA-256
# (against sidecar and marker), archive structure and the truth seal. All
# checks run in the Go episode store (episode-archive verify); this script
# holds no tar or hash logic. Exits non-zero on any verification failure.
#
# usage: verify-archive.sh <episode-store-root> <episode-id>
# binary: EPISODE_ARCHIVE_BIN (default: episode-archive on PATH).
set -euo pipefail

if [ "$#" -ne 2 ] || [ -z "$1" ] || [ -z "$2" ]; then
	echo "usage: verify-archive.sh <episode-store-root> <episode-id>" >&2
	exit 2
fi

bin="${EPISODE_ARCHIVE_BIN:-episode-archive}"
if ! command -v -- "$bin" >/dev/null 2>&1; then
	echo "verify-archive.sh: episode-archive binary not found (set EPISODE_ARCHIVE_BIN)" >&2
	exit 127
fi

exec "$bin" verify "$1" "$2"
