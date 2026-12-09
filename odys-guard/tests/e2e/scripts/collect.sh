#!/usr/bin/env bash
# Copy Guard's audit log, the pod logs and the events into ${E2E_OUT}/collected, for CI artifacts.
# The image has no shell or tar, so the audit log is read from the kind node's local-path volume.
# Never fails the job on its own: it collects what it can and says what it could not.
set -uo pipefail
# shellcheck source=tests/e2e/scripts/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

dest="${E2E_OUT}/collected"
mkdir -p "${dest}"

if ! cluster_exists; then
  log "kind cluster ${CLUSTER_NAME} does not exist; nothing to collect"
  exit 0
fi

kc -n "${GUARD_NAMESPACE}" get all,configmaps,pvc -o wide > "${dest}/objects.txt" 2>&1
kc -n "${GUARD_NAMESPACE}" logs "deploy/${GUARD_RELEASE}" --all-containers --timestamps > "${dest}/guard.log" 2>&1
kc -n "${GUARD_NAMESPACE}" logs "deploy/${GUARD_RELEASE}" --all-containers --timestamps --previous \
  > "${dest}/guard-previous.log" 2>&1
kc get events -A --sort-by=.lastTimestamp > "${dest}/events.txt" 2>&1

# local-path names a volume directory <pv>_<namespace>_<claim>, on the node the pod was scheduled to.
found=""
for node in $(kind get nodes --name "${CLUSTER_NAME}" 2>/dev/null); do
  dir="$(docker exec "${node}" sh -c \
    "ls -d /var/local-path-provisioner/*_${GUARD_NAMESPACE}_${GUARD_RELEASE}-audit 2>/dev/null | head -n1")"
  if [[ -n "${dir}" ]]; then
    rm -rf "${dest}/audit"
    docker cp "${node}:${dir}/." "${dest}/audit" && log "audit log copied from ${node}:${dir}"
    found="${node}"
    break
  fi
done
if [[ -z "${found}" ]]; then
  echo "no audit volume found on any node of ${CLUSTER_NAME}" | tee "${dest}/audit-missing.txt" >&2
else
  rm -f "${dest}/audit-missing.txt"
fi
exit 0
