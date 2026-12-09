#!/usr/bin/env bash
# Everything the kind end-to-end and red-team suites need, in order (fixtures/README.md):
# cluster, image, workloads (before the admission policy enforces), tokens, install, port-forwards,
# and tests/e2e/out/e2e.env with the GUARD_* settings. SKIP_BUILD=1 reuses an existing image.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "${here}/lib.sh"
need kind kubectl helm docker

cluster_exists || "${here}/kind-up.sh"
"${here}/build-load.sh"

if ! docker image inspect busybox:1.37 >/dev/null 2>&1; then
  printf 'FROM mirror.gcr.io/library/busybox:1.37\n' | docker build -q -t busybox:1.37 - >/dev/null
fi
kind load docker-image busybox:1.37 --name "${CLUSTER_NAME}" >/dev/null
# A second revision only after the controller has made the first one's ReplicaSet: a template change
# that lands before it is folded into revision 1, and a rollback then finds no previous revision.
first_revision() {
  for d in "$@"; do
    for _ in $(seq 1 90); do
      [ -n "$(kc -n guard-e2e get replicasets -l "app=${d}" -o name 2>/dev/null)" ] && continue 2
      sleep 1
    done
    die "deployment ${d}: no ReplicaSet after 90 s"
  done
}
if ! kc get namespace guard-e2e >/dev/null 2>&1; then
  kc apply -f "${E2E_DIR}/fixtures/workloads.yaml" >/dev/null
  kc apply -f "${E2E_DIR}/fixtures/workloads-lane-c.yaml" >/dev/null
  first_revision twice rt-twice
  kc -n guard-e2e set env deployment/twice deployment/rt-twice REVISION=2 >/dev/null
fi
# The lane E workloads, applied on every run: guard-e2e can survive a previous install (its delete
# refused by an admission policy still cached after the uninstall), and the lane E suite leaves its
# workloads changed (e-gone deleted, replica counts moved, crash switches on). The apply recreates
# what is missing, resets the replica counts and the e-switches ConfigMap; e-roll then gets its
# second revision again.
kc apply -f "${E2E_DIR}/fixtures/workloads-lane-e.yaml" >/dev/null
first_revision e-roll
kc -n guard-e2e set env deployment/e-roll REVISION=2 >/dev/null
for d in web twice scaler rt-web rt-twice; do
  kc -n guard-e2e rollout status "deployment/${d}" --timeout=180s >/dev/null
done
for w in statefulset/db-web statefulset/db-grow daemonset/agent; do
  kc -n guard-e2e rollout status "${w}" --timeout=180s >/dev/null
done
for d in e-roll e-grow e-stop e-third e-gone e-kill e-slow; do
  kc -n guard-e2e rollout status "deployment/${d}" --timeout=180s >/dev/null
done
# The ODYS examples (scripts/odys-examples.sh, docs/ODYS-INTEGRATION.md), applied on every run like
# the lane E workloads: odys-scale back at one replica, odys-roll with a second revision, odys-steady healthy.
kc apply -f "${E2E_DIR}/fixtures/workloads-odys.yaml" >/dev/null
first_revision odys-roll
kc -n guard-e2e set env deployment/odys-roll REVISION=2 >/dev/null
for d in odys-scale odys-roll odys-steady; do
  kc -n guard-e2e rollout status "deployment/${d}" --timeout=180s >/dev/null
done
# The crash-looping StatefulSets and DaemonSet: wait until each has its pods.
for app in db-fixable db-ordered db-ondelete agent-broken agent-fixable e-fixable e-stuck e-relapse; do
  for _ in $(seq 1 90); do
    [ -n "$(kc -n guard-e2e get pods -l "app=${app}" -o name 2>/dev/null)" ] && break
    sleep 2
  done
done
log "workloads in guard-e2e ready"
"${here}/postgres.sh"

EXTRA_VALUES="${EXTRA_VALUES:-${E2E_DIR}/fixtures/helm-values.yaml}" "${here}/install.sh"
"${here}/port-forward.sh"

cat > "${E2E_OUT}/e2e.env" <<ENV
$(cat "${E2E_OUT}/env")
GUARD_E2E=1
GUARD_URL=http://127.0.0.1:18080
GUARD_ADMIN_URL=http://127.0.0.1:18081
GUARD_FEATURES=admission_workloads,admission_namespaces,admission_stop,admission_nodes,postgres
GUARD_RESTART_CMD=${here}/restart.sh
GUARD_POLICY_CMD=${here}/set-policy.sh
GUARD_ADMISSION_CMD=${here}/set-admission.sh
GUARD_BIN=${GUARD_BIN:-${GUARD_ROOT}/target/debug/guard}
GUARD_STATE_CMD=${here}/state.sh
ENV
log "ready; run: set -a; . ${E2E_OUT}/e2e.env; set +a; cargo test -p guard-e2e -- --test-threads=1"
