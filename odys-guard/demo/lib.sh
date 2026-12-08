# Shared settings of the demo scripts (docs/DEMO.md). Sourced, not run. It reuses the settings and helpers
# of the kind end-to-end scripts (tests/e2e/scripts/lib.sh) with the demo's own defaults; every setting
# can be overridden from the environment.
# shellcheck shell=bash disable=SC2034 # the settings are used by the scripts that source this file

DEMO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# Generated at run time (tokens, rendered values, the guard binary); ignored by git, never committed.
export E2E_OUT="${E2E_OUT:-${DEMO_DIR}/out}"
export GUARD_IMAGE="${GUARD_IMAGE:-odys-guard:dev}"
# Fixed: demo/workloads.yaml and demo/values.yaml name it.
export DEMO_NAMESPACE=guard-demo
export AGENT_PORT="${AGENT_PORT:-18080}"
export ADMIN_PORT="${ADMIN_PORT:-18081}"

# shellcheck source=tests/e2e/scripts/lib.sh
source "${DEMO_DIR}/../tests/e2e/scripts/lib.sh"

AGENT_PRINCIPAL="agent:claude-code"
OPERATOR_PRINCIPAL="operator:demo"
AGENT_TOKEN_FILE="${E2E_OUT}/tokens/agent.token"
OPERATOR_TOKEN_FILE="${E2E_OUT}/tokens/operator.token"
AGENT_URL="http://127.0.0.1:${AGENT_PORT}"
ADMIN_URL="http://127.0.0.1:${ADMIN_PORT}"
BUSYBOX_IMAGE="busybox:1.37"

# The guard CLI for operator commands: GUARD_BIN, else `guard` on PATH, else the binary up.sh copied out
# of the image (Linux only: the image holds a static Linux binary).
guard_bin() {
  if [[ -n "${GUARD_BIN:-}" ]]; then
    printf '%s' "${GUARD_BIN}"
  elif [[ -x "${E2E_OUT}/bin/guard" ]]; then
    printf '%s' "${E2E_OUT}/bin/guard"
  elif command -v guard >/dev/null 2>&1; then
    command -v guard
  else
    die "no guard binary: set GUARD_BIN, put guard on PATH, or run demo/up.sh on Linux"
  fi
}

# `guard` as the demo operator, against the admin listener.
operator() {
  "$(guard_bin)" --server "${ADMIN_URL}" --token-file "${OPERATOR_TOKEN_FILE}" "$@"
}
