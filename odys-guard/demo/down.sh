#!/usr/bin/env bash
# Remove the demo: stop the port-forwards, uninstall the release (which removes the admission policies),
# delete the namespaces guard-demo and odys-guard (with the audit volume and the anchor ConfigMap, which
# `helm uninstall` keeps on purpose), and delete what demo/up.sh wrote under demo/out. The kind cluster
# stays; DELETE_CLUSTER=1 deletes it too. Safe to run again.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "${here}/lib.sh"
need kind kubectl helm

pidfile="${E2E_OUT}/port-forward.pid"
if [[ -s "${pidfile}" ]]; then
  kill -- "-$(cat "${pidfile}")" 2>/dev/null || kill "$(cat "${pidfile}")" 2>/dev/null || true
fi

if cluster_exists; then
  if helm status "${GUARD_RELEASE}" --kube-context "${KUBE_CONTEXT}" -n "${GUARD_NAMESPACE}" >/dev/null 2>&1; then
    log "uninstalling release ${GUARD_RELEASE}"
    helm uninstall "${GUARD_RELEASE}" --kube-context "${KUBE_CONTEXT}" -n "${GUARD_NAMESPACE}" --wait >/dev/null
  fi
  # The API server applies a deleted admission policy for a few more seconds, during which
  # guard-namespaces still refuses to delete the protected namespace: try again for up to a minute.
  for ns in "${DEMO_NAMESPACE}" "${GUARD_NAMESPACE}"; do
    for _ in $(seq 1 30); do
      kc delete namespace "${ns}" --ignore-not-found --wait=true --timeout=180s >/dev/null 2>&1 && break
      sleep 2
    done
    if kc get namespace "${ns}" >/dev/null 2>&1; then
      die "namespace ${ns} could not be deleted: kubectl --context ${KUBE_CONTEXT} delete namespace ${ns}"
    fi
    log "namespace ${ns} deleted"
  done
  if [[ "${DELETE_CLUSTER:-0}" == "1" ]]; then
    log "deleting kind cluster ${CLUSTER_NAME}"
    kind delete cluster --name "${CLUSTER_NAME}"
  fi
else
  log "kind cluster ${CLUSTER_NAME} does not exist; nothing to uninstall"
fi
rm -rf "${E2E_OUT}/tokens" "${E2E_OUT}/bin" "${E2E_OUT}/run"
rm -f "${E2E_OUT}/image-values.yaml" "${E2E_OUT}/port-forward.pid" "${E2E_OUT}/port-forward.log"
rmdir "${E2E_OUT}" 2>/dev/null || true
log "demo removed"
