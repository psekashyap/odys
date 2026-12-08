#!/usr/bin/env bash
# Remove what install.sh created: the release, its admission policy, the namespaces (with the audit PVC
# and the anchor ConfigMap, which `helm uninstall` keeps on purpose). DELETE_CLUSTER=1 also deletes the
# kind cluster. Safe to run again, and safe when nothing was installed.
set -euo pipefail
# shellcheck source=tests/e2e/scripts/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need kind kubectl helm

if cluster_exists; then
  if helm status "${GUARD_RELEASE}" --kube-context "${KUBE_CONTEXT}" -n "${GUARD_NAMESPACE}" >/dev/null 2>&1; then
    log "uninstalling release ${GUARD_RELEASE}"
    helm uninstall "${GUARD_RELEASE}" --kube-context "${KUBE_CONTEXT}" -n "${GUARD_NAMESPACE}" --wait
  fi
  # The API server keeps enforcing a just-deleted admission policy (guard-namespaces) for a few
  # seconds after the uninstall, so a refused delete is retried for up to a minute.
  for ns in "${DEMO_NAMESPACE}" "${GUARD_NAMESPACE}"; do
    log "deleting namespace ${ns}"
    for _ in $(seq 1 30); do
      kc delete namespace "${ns}" --ignore-not-found --wait=true --timeout=180s >/dev/null 2>&1 && break
      sleep 2
    done
    if kc get namespace "${ns}" >/dev/null 2>&1; then
      die "namespace ${ns} could not be deleted"
    fi
  done
  if [[ "${DELETE_CLUSTER:-0}" == "1" ]]; then
    log "deleting kind cluster ${CLUSTER_NAME}"
    kind delete cluster --name "${CLUSTER_NAME}"
  fi
else
  log "kind cluster ${CLUSTER_NAME} does not exist; nothing to do"
fi
rm -rf "${E2E_OUT}/tokens" "${E2E_OUT}/values.yaml" "${E2E_OUT}/env"
