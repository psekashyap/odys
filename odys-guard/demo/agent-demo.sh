#!/usr/bin/env bash
# The product video of ODYS Guard in one command (docs/DEMO.md, "The product video"): a real Claude agent,
# with only Guard's MCP tools, asked to fix a crash-looping deployment on a fresh kind cluster; a human
# approves the rollback Guard holds; the take is recorded, planned and rendered.
#
#   demo/agent-demo.sh            the real agent
#   STUB=1 demo/agent-demo.sh     pipeline test: a stub agent (fixed tool calls, no model, auto-approval);
#                                 output only under demo/out/video/test/, never the product video
#
# The env file ${GUARD_DEMO_ENV:-~/.odys/guard-demo.env}, mode 600 (or 400), holds
#   ANTHROPIC_API_KEY=<key>
#   AGENT_MODEL=<model id>        (or AGENT_MODEL in the environment; required for the real agent)
# Only demo/video/agent.py reads it; this script checks its mode and never reads or sources it.
#
# In order:
#   1. prerequisites: docker (daemon running), kind, kubectl, helm, ffmpeg, ffprobe, jq, curl, python3
#      >= 3.10, node with Playwright and its Chromium, the fonts Inter and JetBrains Mono (fc-list), the
#      env file and its mode;
#   2. the Python venv demo/out/video/venv with demo/video/requirements.txt, unless it exists, then
#      agent.py --preflight --check-api (the key line, the model, and one request asking the API whether
#      it accepts both);
#   3. a FRESH kind cluster CLUSTER_NAME (default guard-video, so no other cluster is touched): an
#      existing cluster of that name is deleted first, after saying so;
#   4. the Guard image built once and loaded (GUARD_IMAGE, default odys-guard:dev; SKIP_BUILD=1 uses an
#      image built before);
#   5. demo/video/make.sh: up to MAX_TAKES takes (default 6, MAX_CALLS model calls each, default 20),
#      each on a fresh install of Guard with the video's policy overlay (demo/video/values.yaml) and the
#      crash-looping api of demo/workloads.yaml, until one qualifies; every take is kept in
#      demo/out/video/takes/take-N/. When Guard holds the rollback, a box shows the exact
#      `guard approve` command to run in another terminal: a human approves, never this script. Then
#      plan and render: demo/out/video/guard-video.mp4, guard-video.srt, frames/ (8 stills and 360-px
#      copies), and the chosen take's transcript next to them;
#   6. a short summary. The cluster stays up; `kind delete cluster --name <CLUSTER_NAME>` removes it.
set -euo pipefail
# No child of the demo (kubectl, helm, docker, curl, node, Python) may see an API key from the
# environment: the key is read only from the env file, by demo/video/agent.py.
for v in ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN; do
  [[ -z "${!v:-}" ]] || printf '%s: note: %s in the environment is ignored and removed; the key is read from the env file\n' \
    "$(basename "$0")" "${v}" >&2
  unset "${v}"
done
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
export CLUSTER_NAME="${CLUSTER_NAME:-guard-video}"
unset KIND_CLUSTER # lib.sh would prefer it over CLUSTER_NAME
# shellcheck source=demo/lib.sh
source "${here}/lib.sh"
video="${here}/video"
out="${here}/out/video"
stub="${STUB:-0}"
[[ "${stub}" == 0 || "${stub}" == 1 ]] || die "STUB must be 0 or 1"
started=${SECONDS}
step() { printf '\n[agent-demo] == %s\n' "$*" >&2; }

# --- 1. prerequisites --------------------------------------------------------------------------------
step "checking prerequisites"
need docker kind kubectl helm ffmpeg ffprobe jq curl python3 node sha256sum base32 setsid realpath
docker info >/dev/null 2>&1 || die "the Docker daemon does not answer (docker info)"
# The viewer is drawn in Inter and JetBrains Mono; with other fonts the lines wrap differently and the
# video differs from the frames checked when it was designed.
need fc-list
for font in "Inter" "JetBrains Mono"; do
  fc-list : family | tr ',' '\n' | grep -qx "${font}" || die "the font ${font} is not installed (fc-list):" \
    "Debian/Ubuntu: sudo apt install fonts-inter fonts-jetbrains-mono"
done
python3 -c 'import sys; sys.exit(0 if sys.version_info >= (3, 10) else 1)' \
  || die "python3 is $(python3 -V 2>&1); 3.10 or newer is needed"
python3 -c 'import venv, ensurepip' 2>/dev/null \
  || die "python3 cannot create a venv with pip (Debian/Ubuntu: apt install python3-venv)"
# Playwright installed globally (npm install -g playwright) is found through NODE_PATH.
if command -v npm >/dev/null 2>&1; then
  export NODE_PATH="$(npm root -g 2>/dev/null)${NODE_PATH:+:${NODE_PATH}}"
fi
node "${video}/render.mjs" --check >&2 || die "node needs Playwright and its Chromium:" \
  "npm install -g playwright && npx playwright install --with-deps chromium"
env_file="${GUARD_DEMO_ENV:-${HOME}/.odys/guard-demo.env}"
[[ -f "${env_file}" ]] || die "no env file at ${env_file}: create it with ANTHROPIC_API_KEY=<key> (and" \
  "AGENT_MODEL=<model id>), then chmod 600 it; GUARD_DEMO_ENV names another file"
env_mode="$(stat -c %a "${env_file}")"
[[ "${env_mode}" == 600 || "${env_mode}" == 400 ]] \
  || die "${env_file} has mode ${env_mode}; it holds an API key and must be mode 600 or 400: chmod 600 ${env_file}"
[[ "$(stat -c %u "${env_file}")" == "$(id -u)" ]] || die "${env_file} belongs to another user"
export GUARD_DEMO_ENV="${env_file}"
log "prerequisites ok; env file ${env_file} (mode ${env_mode})"

# --- 2. Python venv and the agent's preflight --------------------------------------------------------
venv="${out}/venv"
if [[ ! -x "${venv}/bin/python" ]] || ! "${venv}/bin/python" -c 'import anthropic, mcp' 2>/dev/null; then
  step "creating the Python venv ${venv}"
  mkdir -p "${out}"
  python3 -m venv "${venv}"
  "${venv}/bin/python" -m pip install -q --upgrade pip
  "${venv}/bin/python" -m pip install -q -r "${video}/requirements.txt"
fi
export PYTHON="${venv}/bin/python"
if [[ "${stub}" == 1 ]]; then
  "${PYTHON}" "${video}/agent.py" --out /dev/null --stub --preflight >&2 || exit 1
else
  "${PYTHON}" "${video}/agent.py" --out /dev/null --preflight --check-api >&2 || exit 1
fi

# --- 3. a fresh kind cluster -------------------------------------------------------------------------
step "a fresh kind cluster ${CLUSTER_NAME}"
if cluster_exists; then
  log "kind cluster ${CLUSTER_NAME} exists; deleting it to start from a fresh cluster" \
    "(only this one: CLUSTER_NAME=${CLUSTER_NAME})"
  kind delete cluster --name "${CLUSTER_NAME}"
fi
"${E2E_SCRIPTS_DIR}/kind-up.sh" >/dev/null

# --- 4. the Guard image, built once ------------------------------------------------------------------
step "the Guard image ${GUARD_IMAGE}"
"${E2E_SCRIPTS_DIR}/build-load.sh" >/dev/null
export SKIP_BUILD=1 # every take loads this image again (demo/up.sh), without a rebuild

# --- 5. takes, plan, render --------------------------------------------------------------------------
step "takes (fresh Guard install each), then plan and render"
rc=0
STUB="${stub}" "${video}/make.sh" || rc=$?

# --- 6. summary --------------------------------------------------------------------------------------
if [[ "${stub}" == 1 ]]; then dest="${out}/test" name=test-video; else dest="${out}" name=guard-video; fi
step "summary ($(((SECONDS - started) / 60)) min)"
{
  printf '  cluster   kind-%s (kept; kind delete cluster --name %s removes it)\n' "${CLUSTER_NAME}" "${CLUSTER_NAME}"
  for m in "${dest}"/takes/*/meta.json; do
    [[ -f "${m}" ]] || continue
    jq -r '"  take      \(.take): \(.mode), \(.calls // "?") calls, ended \(.end // "?"), qualifies \(.qualifies)"' "${m}"
  done
  if ((rc == 0)); then
    printf '  video     %s\n' "${dest}/${name}.mp4"
    printf '  captions  %s\n' "${dest}/${name}.srt"
    printf '  frames    %s\n' "${dest}/frames/"
    printf '  take      %s (transcript.md and transcript.jsonl copied next to the video)\n' \
      "$(jq -r .take "${dest}/take-meta.json")"
    [[ "${stub}" == 0 ]] || printf '  note      a STUB test: no model was called; this is not the product video\n'
  else
    printf '  result    no video (make.sh exit %s); the takes are kept above\n' "${rc}"
  fi
} >&2
exit "${rc}"
