#!/usr/bin/env bash
# PRIVILEGED, operator-only: evaluator inspection of one archived episode
# (episode-inspect --evaluator). Prints EvaluatorTruth, truth seal,
# EvaluatorOutcome, manifest and raw observation planes. Never feed this
# output to the Brain or to any Brain-facing pipeline.
#
# usage: inspect-truth.sh <episode-store-root> <episode-id>
# binary: EPISODE_INSPECT_BIN (default: episode-inspect on PATH).
set -euo pipefail

if [ "$#" -ne 2 ] || [ -z "$1" ] || [ -z "$2" ]; then
	echo "usage: inspect-truth.sh <episode-store-root> <episode-id>" >&2
	exit 2
fi

bin="${EPISODE_INSPECT_BIN:-episode-inspect}"
if ! command -v -- "$bin" >/dev/null 2>&1; then
	echo "inspect-truth.sh: episode-inspect binary not found (set EPISODE_INSPECT_BIN)" >&2
	exit 127
fi

echo "inspect-truth.sh: PRIVILEGED evaluator view (operator-only; not Brain input)" >&2
exec "$bin" --evaluator "$1" "$2"
