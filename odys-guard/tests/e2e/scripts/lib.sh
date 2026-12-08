# Shared settings for the kind end-to-end scripts. Sourced, not run. Every setting can be overridden from
# the environment; the defaults are what CI uses.
# shellcheck shell=bash disable=SC2034 # the settings are used by the scripts that source this file

E2E_SCRIPTS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
E2E_DIR="$(cd "${E2E_SCRIPTS_DIR}/.." && pwd)"
GUARD_ROOT="$(cd "${E2E_DIR}/../.." && pwd)"

CLUSTER_NAME="${CLUSTER_NAME:-guard}"
KIND_NODE_IMAGE="${KIND_NODE_IMAGE:-kindest/node:v1.37.0}"
KUBE_CONTEXT="${KUBE_CONTEXT:-kind-${CLUSTER_NAME}}"

GUARD_IMAGE="${GUARD_IMAGE:-odys-guard:e2e}"
GUARD_NAMESPACE="${GUARD_NAMESPACE:-odys-guard}"
GUARD_RELEASE="${GUARD_RELEASE:-odys-guard}"
DEMO_NAMESPACE="${DEMO_NAMESPACE:-guard-demo}"
# Preloaded on kind nodes, so the demo workload needs no registry.
DEMO_IMAGE="${DEMO_IMAGE:-registry.k8s.io/pause:3.10}"
# The kind quickstart and the end-to-end tests enforce (DESIGN.md section 12.5).
ADMISSION_ACTIONS="${ADMISSION_ACTIONS:-Deny}"

# Generated at run time (tokens, rendered values); ignored by git.
E2E_OUT="${E2E_OUT:-${E2E_DIR}/out}"

log() { printf '[e2e] %s\n' "$*" >&2; }
die() { printf '[e2e] error: %s\n' "$*" >&2; exit 1; }

need() {
  local tool
  for tool in "$@"; do
    command -v "${tool}" >/dev/null 2>&1 || die "${tool} is not on PATH"
  done
}

kc() { kubectl --context "${KUBE_CONTEXT}" "$@"; }

cluster_exists() { kind get clusters 2>/dev/null | grep -qx "${CLUSTER_NAME}"; }
