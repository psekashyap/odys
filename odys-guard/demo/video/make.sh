#!/usr/bin/env bash
# Takes, plan and render of the product video: the internal helper of demo/agent-demo.sh, which is the
# documented entry (docs/DEMO.md). It expects the demo's kind cluster and the Guard image to exist.
#
#   demo/video/make.sh            real agent (the key and AGENT_MODEL come from the env file, read by
#                                 agent.py only): takes in demo/out/video/takes/take-N/, then
#                                 demo/out/video/guard-video.mp4, guard-video.srt, frames/, transcript.*
#   STUB=1 demo/video/make.sh     pipeline test with the stub agent: takes in
#                                 demo/out/video/test/takes/test-N/, then demo/out/video/test/test-video.mp4,
#                                 test-video.srt, frames/, transcript.* (never the product video)
#
# Up to MAX_TAKES takes (default 6), each on a fresh install (demo/video/take.sh). Takes are kept, never
# deleted or reused: N is the next unused number. It stops at the first take that qualifies
# (demo/video/qualify.py), or at a failure of the pipeline, and renders that take: plan.py (into the
# take's directory) and render.mjs, both with --final for a real take, so both check again that it is a
# real-agent take. MAX_CALLS (default 20) caps the model calls of each take; agent.py reads it.
# PYTHON names the interpreter with requirements.txt installed (default python3).
set -euo pipefail
# No child of the demo (kubectl, helm, docker, curl, node, Python) may see an API key from the
# environment: the key is read only from the env file, by demo/video/agent.py.
for v in ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN; do
  [[ -z "${!v:-}" ]] || printf '%s: note: %s in the environment is ignored and removed; the key is read from the env file\n' \
    "$(basename "$0")" "${v}" >&2
  unset "${v}"
done
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
demo="$(cd "${here}/.." && pwd)"
PY="${PYTHON:-python3}"
MAX_TAKES="${MAX_TAKES:-6}"
say() { printf '[make] %s\n' "$*" >&2; }

if [[ "${STUB:-0}" == 1 ]]; then
  out="${demo}/out/video/test" prefix=test name=test-video final=()
  "${PY}" "${here}/agent.py" --out /dev/null --stub --preflight >&2
else
  out="${demo}/out/video" prefix=take name=guard-video final=(--final)
  "${PY}" "${here}/agent.py" --out /dev/null --preflight >&2
fi
[[ "${MAX_TAKES}" =~ ^[1-9][0-9]*$ ]] || { say "MAX_TAKES must be a positive integer"; exit 1; }
mkdir -p "${out}/takes"

qualified=""
for ((i = 1; i <= MAX_TAKES; i++)); do
  n=1
  while [[ -e "${out}/takes/${prefix}-${n}" ]]; do n=$((n + 1)); done
  take="${out}/takes/${prefix}-${n}"
  say "take ${i}/${MAX_TAKES}: ${take}"
  rc=0
  "${here}/take.sh" "${take}" || rc=$?
  case "${rc}" in
    0) qualified="${take}"; say "${take} qualifies"; break ;;
    3) say "${take} does not qualify: $(jq -r .why "${take}/meta.json" 2>/dev/null || echo '?')" ;;
    *) say "take.sh failed (exit ${rc}); stopping. The take directory is kept: ${take}"; exit 1 ;;
  esac
done
[[ -n "${qualified}" ]] || { say "no take qualified in ${MAX_TAKES} takes (kept in ${out}/takes)"; exit 3; }

say "planning ${qualified}"
"${PY}" "${here}/plan.py" "${qualified}" "${final[@]}"
say "rendering into ${out}"
node "${here}/render.mjs" "${qualified}" "${out}" "${final[@]}"
[[ -f "${out}/${name}.mp4" ]] || { say "the renderer wrote no ${out}/${name}.mp4"; exit 1; }
cp "${qualified}/transcript.jsonl" "${qualified}/transcript.md" "${out}/"
cp "${qualified}/meta.json" "${out}/take-meta.json"
say "done: ${out}/${name}.mp4 from ${qualified}"
