#!/usr/bin/env bash
# Brain-safe inspection of one archived episode: episode-inspect --brain-safe.
# Prints the archived BrainView only. It never invokes the evaluator mode.
#
# usage: inspect-episode.sh <episode-store-root> <episode-id>
# binary: EPISODE_INSPECT_BIN (default: episode-inspect on PATH), built from
#         arena/cmd/episode-inspect with the pinned Docker Go toolchain.
set -euo pipefail

if [ "$#" -ne 2 ] || [ -z "$1" ] || [ -z "$2" ]; then
	echo "usage: inspect-episode.sh <episode-store-root> <episode-id>" >&2
	exit 2
fi

bin="${EPISODE_INSPECT_BIN:-episode-inspect}"
if ! command -v -- "$bin" >/dev/null 2>&1; then
	echo "inspect-episode.sh: episode-inspect binary not found (set EPISODE_INSPECT_BIN)" >&2
	exit 127
fi

exec "$bin" --brain-safe "$1" "$2"
