#!/usr/bin/env bash
# Offline access to Guard's state volume (GUARD_STATE_CMD of the anchor scenarios, tests/lane_a.rs):
#
#   state.sh stop          scale Guard to 0 and start a helper pod (busybox, uid 65532, the uid Guard runs
#                          as) with the audit volume at /state
#   state.sh exec '<sh>'   run a shell command in the helper pod; stdin is passed through
#   state.sh start         delete the helper pod, scale Guard to 1 and re-create the port-forwards
#   state.sh restart       restart Guard (a new pod on the same volume) and re-create the port-forwards
#
# start and restart wait for a running Guard pod, not a ready one: Guard in recovery mode is not ready
# (DESIGN.md section 7). The caller checks readiness itself.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "${here}/lib.sh"
need kubectl

helper=guard-state
selector="app.kubernetes.io/name=odys-guard,app.kubernetes.io/instance=${GUARD_RELEASE}"
gk() { kc -n "${GUARD_NAMESPACE}" "$@"; }

# One Guard pod, running and not being deleted; or none, with `none`.
wait_guard_pods() {
  local want="$1" now
  for _ in $(seq 1 90); do
    now="$(gk get pods -l "${selector}" \
      -o jsonpath='{range .items[*]}{.metadata.deletionTimestamp}|{.status.phase};{end}')"
    if [[ "${want}" == none && -z "${now}" ]] || [[ "${want}" == running && "${now}" == "|Running;" ]]; then
      return 0
    fi
    sleep 2
  done
  die "Guard pods did not reach '${want}' (now: ${now})"
}

case "${1:-}" in
  stop)
    gk scale "deploy/${GUARD_RELEASE}" --replicas=0 >/dev/null
    wait_guard_pods none
    gk apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: ${helper}
  namespace: ${GUARD_NAMESPACE}
  labels: { app: guard-e2e-state }
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  terminationGracePeriodSeconds: 0
  securityContext:
    runAsNonRoot: true
    runAsUser: 65532
    runAsGroup: 65532
    fsGroup: 65532
    seccompProfile: { type: RuntimeDefault }
  containers:
    - name: state
      image: busybox:1.37
      imagePullPolicy: IfNotPresent
      command: ["sleep", "3600"]
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities: { drop: ["ALL"] }
      volumeMounts:
        - { name: state, mountPath: /state }
  volumes:
    - name: state
      persistentVolumeClaim: { claimName: ${GUARD_RELEASE}-audit }
EOF
    gk wait --for=condition=Ready "pod/${helper}" --timeout=120s >/dev/null
    log "Guard stopped; its state volume is at /state in pod ${helper}"
    ;;
  exec)
    [[ $# -eq 2 ]] || die "usage: state.sh exec '<shell command>'"
    exec env -u HTTPS_PROXY -u https_proxy -u HTTP_PROXY -u http_proxy \
      kubectl --context "${KUBE_CONTEXT}" -n "${GUARD_NAMESPACE}" exec -i "${helper}" -- sh -c "$2"
    ;;
  start)
    gk delete pod "${helper}" --ignore-not-found --wait=true --timeout=120s >/dev/null
    gk scale "deploy/${GUARD_RELEASE}" --replicas=1 >/dev/null
    wait_guard_pods running
    WAIT_READY=0 exec "${here}/port-forward.sh"
    ;;
  restart)
    gk scale "deploy/${GUARD_RELEASE}" --replicas=0 >/dev/null
    wait_guard_pods none
    gk scale "deploy/${GUARD_RELEASE}" --replicas=1 >/dev/null
    wait_guard_pods running
    WAIT_READY=0 exec "${here}/port-forward.sh"
    ;;
  *)
    die "usage: state.sh stop | exec '<shell command>' | start | restart"
    ;;
esac
