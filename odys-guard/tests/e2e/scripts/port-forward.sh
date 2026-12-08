#!/usr/bin/env bash
# (Re)start port-forwards to the Guard pod: agent listener on 127.0.0.1:18080, admin listener (loopback
# inside the pod) on 127.0.0.1:18081. Returns once both answer. Port-forwards die with the pod, so the
# restart scenario calls this again (see restart.sh). kubectl port-forward also exits when a connection
# is reset mid-upload (the 413 answer to an oversized body does that), so it runs under a loop that
# starts it again; the loop is its own process group, and the pid file holds that group. It does not
# keep file descriptor 9, which a caller may hold as a lock (flock 9) that must end with the caller.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
need kubectl curl

AGENT_PORT="${AGENT_PORT:-18080}"
ADMIN_PORT="${ADMIN_PORT:-18081}"
pidfile="${E2E_OUT}/port-forward.pid"
mkdir -p "${E2E_OUT}"

if [[ -s "${pidfile}" ]]; then
  kill -- "-$(cat "${pidfile}")" 2>/dev/null || kill "$(cat "${pidfile}")" 2>/dev/null || true
  rm -f "${pidfile}"
fi

kc -n "${GUARD_NAMESPACE}" rollout status "deploy/${GUARD_RELEASE}" --timeout=180s >/dev/null
# Without a proxy: kubectl talks to the local kind API server.
setsid env -u HTTPS_PROXY -u https_proxy -u HTTP_PROXY -u http_proxy bash -c '
  while true; do
    kubectl --context "$0" -n "$1" port-forward "deploy/$2" "$3:8080" "$4:8081"
    sleep 1
  done' "${KUBE_CONTEXT}" "${GUARD_NAMESPACE}" "${GUARD_RELEASE}" "${AGENT_PORT}" "${ADMIN_PORT}" \
  >"${E2E_OUT}/port-forward.log" 2>&1 < /dev/null 9>&- &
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
