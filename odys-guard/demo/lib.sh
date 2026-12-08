# Shared settings of the demo scripts (docs/DEMO.md). Sourced, not run. It reuses the settings and helpers
# of the kind end-to-end scripts (tests/e2e/scripts/lib.sh) with the demo's own defaults; every setting
# can be overridden from the environment.
# shellcheck shell=bash disable=SC2034 # the settings are used by the scripts that source this file

DEMO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# The kind cluster: CLUSTER_NAME (or KIND_CLUSTER), default `guard`, created by demo/up.sh if missing.
# It is the only cluster setting: the scripts always use its context kind-<name>, never a context from the
# environment, so they cannot install into or delete from another cluster.
export CLUSTER_NAME="${KIND_CLUSTER:-${CLUSTER_NAME:-guard}}"

# Generated at run time (tokens, rendered values, the guard binary); ignored by git, never committed.
export E2E_OUT="${E2E_OUT:-${DEMO_DIR}/out}"
export GUARD_IMAGE="${GUARD_IMAGE:-odys-guard:dev}"
# Fixed: demo/workloads.yaml and demo/values.yaml name it.
export DEMO_NAMESPACE=guard-demo
export AGENT_PORT="${AGENT_PORT:-18080}"
export ADMIN_PORT="${ADMIN_PORT:-18081}"

# shellcheck source=tests/e2e/scripts/lib.sh
source "${DEMO_DIR}/../tests/e2e/scripts/lib.sh"
# Fixed whatever the environment says (the e2e scripts read these too, hence the export).
export KUBE_CONTEXT="kind-${CLUSTER_NAME}" GUARD_NAMESPACE=odys-guard GUARD_RELEASE=odys-guard

AGENT_PRINCIPAL="agent:claude-code"
OPERATOR_PRINCIPAL="operator:demo"
AGENT_TOKEN_FILE="${E2E_OUT}/tokens/agent.token"
OPERATOR_TOKEN_FILE="${E2E_OUT}/tokens/operator.token"
AGENT_URL="http://127.0.0.1:${AGENT_PORT}"
ADMIN_URL="http://127.0.0.1:${ADMIN_PORT}"
# The demo's own tag of busybox, built single-platform from the mirror (`kind load` fails on the
# multi-platform image a `docker pull busybox` gives); demo/workloads.yaml names it.
BUSYBOX_IMAGE="odys-guard-demo/busybox:1.37"

# What the demo created carries the label guard.odys.dev/demo=true: its two namespaces. The other installs
# that use the same cluster, release, namespaces and cluster-scoped admission policies (the kind e2e
# scripts) do not set it.
demo_owned() { # <namespace>
  [[ "$(kc get namespace "$1" -o jsonpath='{.metadata.labels.guard\.odys\.dev/demo}' 2>/dev/null)" == true ]]
}
namespace_exists() { kc get namespace "$1" >/dev/null 2>&1; }
release_exists() {
  helm status "${GUARD_RELEASE}" --kube-context "${KUBE_CONTEXT}" -n "${GUARD_NAMESPACE}" >/dev/null 2>&1
}
# The admission policies of any Guard install (cluster-scoped, one set per cluster).
guard_admission_policies() {
  kc get validatingadmissionpolicies -o name 2>/dev/null | grep -E '/guard-[a-z]+\.guard\.odys\.dev$' || true
}
# Stop unless every Guard object in the cluster is the demo's.
refuse_other_install() {
  local why=""
  if namespace_exists "${GUARD_NAMESPACE}" && ! demo_owned "${GUARD_NAMESPACE}"; then
    why="namespace ${GUARD_NAMESPACE} exists and demo/up.sh did not create it"
  elif namespace_exists "${DEMO_NAMESPACE}" && ! demo_owned "${DEMO_NAMESPACE}"; then
    why="namespace ${DEMO_NAMESPACE} exists and demo/up.sh did not create it"
  elif ! release_exists && [[ -n "$(guard_admission_policies)" ]]; then
    why="Guard admission policies exist without the demo's release: $(guard_admission_policies | tr '\n' ' ')"
  fi
  [[ -z "${why}" ]] || die "${why}. Another Guard install (for example the kind end-to-end tests) uses" \
    "this cluster: remove it first (tests/e2e/scripts/down.sh for the end-to-end install)."
}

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
