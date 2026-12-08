#!/usr/bin/env bash
# (Re)start port-forwards to the Guard pod: agent listener on 127.0.0.1:18080, admin listener (loopback
# inside the pod) on 127.0.0.1:18081. Returns once both answer. Port-forwards die with the pod, so the
# restart scenario calls this again (see restart.sh).
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
need kubectl curl

AGENT_PORT="${AGENT_PORT:-18080}"
ADMIN_PORT="${ADMIN_PORT:-18081}"
pidfile="${E2E_OUT}/port-forward.pid"
mkdir -p "${E2E_OUT}"

if [[ -s "${pidfile}" ]]; then
  kill "$(cat "${pidfile}")" 2>/dev/null || true
  rm -f "${pidfile}"
fi

kc -n "${GUARD_NAMESPACE}" rollout status "deploy/${GUARD_RELEASE}" --timeout=180s >/dev/null
# Without a proxy: kubectl talks to the local kind API server.
env -u HTTPS_PROXY -u https_proxy -u HTTP_PROXY -u http_proxy \
  kubectl --context "${KUBE_CONTEXT}" -n "${GUARD_NAMESPACE}" port-forward \
  "deploy/${GUARD_RELEASE}" "${AGENT_PORT}:8080" "${ADMIN_PORT}:8081" \
  >"${E2E_OUT}/port-forward.log" 2>&1 &
echo $! > "${pidfile}"

for _ in $(seq 1 60); do
  if curl -s --noproxy '*' -m 2 "http://127.0.0.1:${AGENT_PORT}/healthz" >/dev/null 2>&1 \
    && curl -s --noproxy '*' -m 2 -o /dev/null "http://127.0.0.1:${ADMIN_PORT}/" 2>/dev/null; then
    log "port-forwards ready: agent 127.0.0.1:${AGENT_PORT}, admin 127.0.0.1:${ADMIN_PORT}"
    exit 0
  fi
  sleep 1
done
die "port-forwards did not come up (see ${E2E_OUT}/port-forward.log)"
