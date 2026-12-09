#!/usr/bin/env bash
# The examples of docs/ODYS-INTEGRATION.md, run against the kind e2e install. tests/odys_integration.rs
# runs this script on kind, and a plain test there checks that every `sh` block of the document is in
# this file verbatim (the functions below hold them). Every answer is checked: the HTTP status and the
# action's `status` (and a reason code where it matters). Exit 0 when every check passed.
#
# Settings come from the environment or from tests/e2e/out/e2e.env (scripts/e2e-up.sh writes it):
# GUARD_URL, GUARD_ADMIN_URL, GUARD_BIN, GUARD_ODYS_TOKEN_FILE (agent:odys), GUARD_OPERATOR_TOKEN_FILE,
# KUBE_CONTEXT, GUARD_FEATURES. Workloads: fixtures/workloads-odys.yaml. terminate_db_connections uses
# the PostgreSQL fixture (fixtures/postgres.yaml) and runs only when GUARD_FEATURES has `postgres`.
#
# Rerunnable: every request carries a new decision id (its idempotency key), the scale example scales
# back down, the database clients are scaled back to 0 on exit, and an answer `blocked` by a cooldown
# or by an action still open on the same target is sent again after `retry_after_seconds` with a new
# decision id, as ODYS should do.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
E2E_OUT="${E2E_OUT:-$(cd "${here}/.." && pwd)/out}"
if [[ -z "${GUARD_URL:-}" && -s "${E2E_OUT}/e2e.env" ]]; then
  set -a
  # shellcheck disable=SC1091
  . "${E2E_OUT}/e2e.env"
  set +a
fi
: "${GUARD_URL:?set GUARD_URL or run scripts/e2e-up.sh}"
: "${GUARD_ADMIN_URL:?set GUARD_ADMIN_URL}"
: "${GUARD_ODYS_TOKEN_FILE:?set GUARD_ODYS_TOKEN_FILE (the agent:odys token)}"
: "${GUARD_OPERATOR_TOKEN_FILE:?set GUARD_OPERATOR_TOKEN_FILE}"
: "${KUBE_CONTEXT:?set KUBE_CONTEXT}"
GUARD_BIN="${GUARD_BIN:-guard}"
GUARD_FEATURES="${GUARD_FEATURES:-}"
# The port-forwards and the kind API server are local: no proxy.
unset HTTPS_PROXY https_proxy HTTP_PROXY http_proxy
for tool in curl jq kubectl "${GUARD_BIN}"; do
  command -v "${tool}" >/dev/null 2>&1 || { echo "odys-examples: ${tool} is not on PATH" >&2; exit 1; }
done

# The names the examples of the document use.
ODYS_TOKEN_FILE="${GUARD_ODYS_TOKEN_FILE}"
OPERATOR_TOKEN_FILE="${GUARD_OPERATOR_TOKEN_FILE}"
NAMESPACE=guard-e2e
RUN_ID="$(date -u +%Y%m%dT%H%M%S)-$$"
INCIDENT_ID="inc-${RUN_ID}"
DECISION_ID=""
WORKLOAD=""
REPLICAS=""
PG_POD=pg-0
PG_DATABASE=orders
ACTION_ID=""
ACTION_HASH=""
NOW=""
guard() { "${GUARD_BIN}" "$@"; }
kc() { kubectl --context "${KUBE_CONTEXT}" "$@"; }

work="$(mktemp -d)"
cleanup() {
  if [[ " ${GUARD_FEATURES//,/ } " == *" postgres "* ]]; then
    kc -n guard-e2e-dbclients scale deployment/pg-client --replicas=0 >/dev/null 2>&1 || true
  fi
  rm -rf "${work}"
}
trap cleanup EXIT
cd "${work}"

failures=0
log() { printf '%s\n' "$*"; }
ok() { printf '   ok    %s\n' "$*"; }
bad() {
  printf '   FAIL  %s\n' "$*"
  failures=$((failures + 1))
}
codes() { jq -c '[.reasons[]?.code]' answer.json; }
has_reason() { jq -e --arg c "$1" '[.reasons[]?.code] | index($c) != null' answer.json >/dev/null; }
summary() { jq -c '{status, decision, reasons: [.reasons[]? | {code, detail}], outcome: .outcome.verdict}' answer.json; }

# --- the examples of docs/ODYS-INTEGRATION.md, verbatim ---------------------------------------------

restart_request() {
NOW="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
curl -sS -o answer.json -w '%{http_code}\n' -X POST "${GUARD_URL}/v1/actions" \
  -H "Authorization: Bearer $(cat "${ODYS_TOKEN_FILE}")" \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: ${DECISION_ID}" \
  --data-binary @- <<EOF
{
  "action": "restart",
  "target": { "namespace": "${NAMESPACE}", "kind": "Deployment", "name": "${WORKLOAD}" },
  "params": {},
  "requester": { "id": "agent:odys", "agent": "odys-brain", "session": "${INCIDENT_ID}" },
  "reason": "errors originate in ${WORKLOAD} itself; a restart is the least disruptive action",
  "evidence": {
    "observed_at": "${NOW}",
    "signals": [
      { "type": "pods_not_ready", "source": "kubernetes", "observed_at": "${NOW}", "value": 1 },
      { "type": "opaque", "name": "http_5xx_ratio", "source": "prometheus", "observed_at": "${NOW}",
        "value": "0.41", "unit": "ratio" }
    ],
    "summary": "ODYS decision ${DECISION_ID}"
  },
  "decision_ref": "odys:decision:${DECISION_ID}"
}
EOF
}

scale_request() {
NOW="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
curl -sS -o answer.json -w '%{http_code}\n' -X POST "${GUARD_URL}/v1/actions" \
  -H "Authorization: Bearer $(cat "${ODYS_TOKEN_FILE}")" \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: ${DECISION_ID}" \
  --data-binary @- <<EOF
{
  "action": "scale",
  "target": { "namespace": "${NAMESPACE}", "kind": "Deployment", "name": "${WORKLOAD}" },
  "params": { "replicas": ${REPLICAS} },
  "requester": { "id": "agent:odys", "agent": "odys-brain", "session": "${INCIDENT_ID}" },
  "reason": "ODYS sizes ${WORKLOAD} to ${REPLICAS} replicas to drain in-flight work",
  "evidence": {
    "observed_at": "${NOW}",
    "signals": [
      { "type": "opaque", "name": "inflight_requests", "source": "prometheus", "observed_at": "${NOW}",
        "value": 180, "unit": "requests" }
    ],
    "summary": "ODYS decision ${DECISION_ID}"
  },
  "decision_ref": "odys:decision:${DECISION_ID}"
}
EOF
}

rollback_request() {
NOW="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
curl -sS -o answer.json -w '%{http_code}\n' -X POST "${GUARD_URL}/v1/actions" \
  -H "Authorization: Bearer $(cat "${ODYS_TOKEN_FILE}")" \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: ${DECISION_ID}" \
  --data-binary @- <<EOF
{
  "action": "rollback",
  "target": { "namespace": "${NAMESPACE}", "kind": "Deployment", "name": "${WORKLOAD}" },
  "params": {},
  "requester": { "id": "agent:odys", "agent": "odys-brain", "session": "${INCIDENT_ID}" },
  "reason": "suspected bad rollout of ${WORKLOAD}; roll back to the previous revision",
  "evidence": {
    "observed_at": "${NOW}",
    "signals": [
      { "type": "opaque", "name": "http_5xx_ratio_since_rollout", "source": "prometheus",
        "observed_at": "${NOW}", "value": "0.37", "unit": "ratio" }
    ],
    "summary": "ODYS decision ${DECISION_ID}"
  },
  "decision_ref": "odys:decision:${DECISION_ID}"
}
EOF
}

terminate_request() {
NOW="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
curl -sS -o answer.json -w '%{http_code}\n' -X POST "${GUARD_URL}/v1/actions" \
  -H "Authorization: Bearer $(cat "${ODYS_TOKEN_FILE}")" \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: ${DECISION_ID}" \
  --data-binary @- <<EOF
{
  "action": "terminate_db_connections",
  "target": { "namespace": "${NAMESPACE}", "kind": "Pod", "name": "${PG_POD}" },
  "params": { "database": "${PG_DATABASE}", "state": "idle_in_transaction",
              "min_duration_seconds": 10, "max_connections": 5 },
  "requester": { "id": "agent:odys", "agent": "odys-brain", "session": "${INCIDENT_ID}" },
  "reason": "lock contention on ${PG_DATABASE}: end the sessions that hold locks idle in transaction",
  "evidence": {
    "observed_at": "${NOW}",
    "signals": [
      { "type": "db_connections_saturated", "source": "postgres", "observed_at": "${NOW}", "value": 1 },
      { "type": "opaque", "name": "lock_waiters", "source": "postgres", "observed_at": "${NOW}",
        "value": 6, "unit": "sessions" }
    ],
    "summary": "ODYS decision ${DECISION_ID}"
  },
  "decision_ref": "odys:decision:${DECISION_ID}"
}
EOF
}

terminate_dry_run() {
NOW="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
curl -sS -o answer.json -w '%{http_code}\n' -X POST "${GUARD_URL}/v1/actions" \
  -H "Authorization: Bearer $(cat "${ODYS_TOKEN_FILE}")" \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: ${DECISION_ID}" \
  --data-binary @- <<EOF
{
  "action": "terminate_db_connections",
  "target": { "namespace": "${NAMESPACE}", "kind": "Pod", "name": "${PG_POD}" },
  "params": { "database": "${PG_DATABASE}", "state": "idle_in_transaction",
              "min_duration_seconds": 10, "max_connections": 5 },
  "requester": { "id": "agent:odys", "agent": "odys-brain", "session": "${INCIDENT_ID}" },
  "reason": "lock contention on ${PG_DATABASE}: how many sessions would be ended",
  "evidence": {
    "observed_at": "${NOW}",
    "signals": [
      { "type": "db_connections_saturated", "source": "postgres", "observed_at": "${NOW}", "value": 1 }
    ]
  },
  "decision_ref": "odys:decision:${DECISION_ID}",
  "options": { "dry_run": true }
}
EOF
}

remember_action() {
ACTION_ID="$(jq -r .id answer.json)"
ACTION_HASH="$(jq -r .action_hash answer.json)"
}

list_pending() {
curl -sS -o pending.json -w '%{http_code}\n' "${GUARD_URL}/v1/actions?status=pending_approval" \
  -H "Authorization: Bearer $(cat "${ODYS_TOKEN_FILE}")"
}

operator_approves() {
guard --server "${GUARD_ADMIN_URL}" --token-file "${OPERATOR_TOKEN_FILE}" \
  approve "${ACTION_ID}" --hash "${ACTION_HASH}" -m "approved from the ODYS incident view"
}

poll_action() {
curl -sS -o answer.json -w '%{http_code}\n' "${GUARD_URL}/v1/actions/${ACTION_ID}?wait=30" \
  -H "Authorization: Bearer $(cat "${ODYS_TOKEN_FILE}")"
}

# --- the checks ---------------------------------------------------------------------------------------

attempt=0
code=""
# send <name> <example>: sends the example with a new decision id (its Idempotency-Key). While the answer
# is `blocked` for a reason that passes with time (a cooldown, an action still open on the target, a
# rollout in progress), waits retry_after_seconds (10 s when absent, at most 60 s) and sends it again
# with a new decision id. Leaves the answer in answer.json and its HTTP status in ${code}.
send() {
  local name="$1" fn="$2" n pause
  for n in $(seq 1 15); do
    attempt=$((attempt + 1))
    DECISION_ID="odys-${RUN_ID}-${name}-${attempt}"
    code="$("${fn}")"
    if [[ "$(jq -r .status answer.json)" == blocked ]] \
      && { has_reason cooldown_active || has_reason target_busy || has_reason rollout_in_progress; }; then
      pause="$(jq -r '.retry_after_seconds // 10' answer.json)"
      ((pause <= 60)) || pause=60
      log "   ...   ${name}: blocked $(codes), again in ${pause} s"
      sleep "${pause}"
      continue
    fi
    return 0
  done
  return 0
}

# expect <what> <http code> <status> [reason code]: the last answer.
expect() {
  local what="$1" want_code="$2" want_status="$3" reason="${4:-}" got
  got="$(jq -r .status answer.json 2>/dev/null || echo none)"
  if [[ "${code}" == "${want_code}" && "${got}" == "${want_status}" ]] \
    && { [[ -z "${reason}" ]] || has_reason "${reason}"; }; then
    ok "${what}: HTTP ${code} ${got} $(codes)"
  else
    bad "${what}: want HTTP ${want_code} ${want_status}${reason:+ with ${reason}}, got HTTP ${code} $(summary)"
  fi
}

# poll_until <jq condition> <seconds>: polls the action (each poll waits up to 30 s) until the condition
# holds on the answer.
poll_until() {
  local cond="$1" end=$((SECONDS + $2))
  while :; do
    code="$(poll_action)"
    jq -e "${cond}" answer.json >/dev/null && return 0
    ((SECONDS < end)) || return 1
  done
}

# approval_flow <what>: the answer is pending_approval; ODYS lists it, the operator approves, ODYS polls
# until it has a status and its outcome has a verdict.
approval_flow() {
  local what="$1"
  remember_action
  code="$(list_pending)"
  if [[ "${code}" == 200 ]] && jq -e --arg id "${ACTION_ID}" '[.items[].id] | index($id) != null' pending.json >/dev/null; then
    ok "${what}: listed by GET /v1/actions?status=pending_approval"
  else
    bad "${what}: not in the pending list (HTTP ${code})"
  fi
  if operator_approves >/dev/null; then ok "${what}: operator:e2e approved ${ACTION_ID}"; else bad "${what}: guard approve failed"; fi
  poll_until '.status != "pending_approval" and (.outcome == null or .outcome.verdict != "pending")' 240 || true
  expect "${what}: after approval" 200 executed approved
  log "   ...   ${what}: outcome $(jq -c '.outcome | {verdict, before, after}' answer.json)"
}

log "== restart: a crash-looping Deployment (auto tier)"
WORKLOAD=odys-crash
send restart restart_request
expect "restart ${WORKLOAD}" 200 executed auto_tier
if [[ "$(jq -r .status answer.json)" == executed ]]; then
  remember_action
  poll_until '.outcome.verdict != "pending"' 180 || true
  log "   ...   restart outcome: $(jq -c '.outcome.verdict' answer.json)"
fi

log "== scale: up (auto tier), then back down (approval: actions.scale.decrease)"
WORKLOAD=odys-scale
current="$(kc -n "${NAMESPACE}" get deployment "${WORKLOAD}" -o jsonpath='{.spec.replicas}')"
REPLICAS=$((current + 1))
send scale-up scale_request
expect "scale ${WORKLOAD} ${current} -> ${REPLICAS}" 200 executed auto_tier
REPLICAS="${current}"
send scale-down scale_request
expect "scale ${WORKLOAD} back to ${REPLICAS}" 202 pending_approval approval_required
if [[ "$(jq -r '.reasons[] | select(.code == "approval_required") | .detail.why' answer.json)" == decrease ]]; then
  ok "scale down: approval_required with detail.why decrease"
else
  bad "scale down: detail.why is not decrease: $(summary)"
fi
[[ "$(jq -r .status answer.json)" == pending_approval ]] && approval_flow "scale down"

log "== rollback: the approval flow (request, pending, operator approval, polling, outcome)"
WORKLOAD=odys-roll
send rollback rollback_request
expect "rollback ${WORKLOAD}" 202 pending_approval approval_required
[[ "$(jq -r .status answer.json)" == pending_approval ]] && approval_flow "rollback"

if [[ " ${GUARD_FEATURES//,/ } " == *" postgres "* ]]; then
  log "== terminate_db_connections on ${PG_POD} (the fixture policy turns the switch on)"
  kc -n guard-e2e-dbclients scale deployment/pg-client --replicas=0 >/dev/null
  kc -n guard-e2e-dbclients wait --for=delete pod -l app=pg-client --timeout=120s >/dev/null 2>&1 || true
  send terminate-calm terminate_request
  expect "terminate on a database below its threshold" 200 blocked target_healthy

  kc -n guard-e2e-dbclients scale deployment/pg-client --replicas=1 >/dev/null
  kc -n guard-e2e-dbclients rollout status deployment/pg-client --timeout=120s >/dev/null
  end=$((SECONDS + 150))
  while :; do
    send terminate-dry-run terminate_dry_run
    [[ "$(jq -r '.reasons[] | select(.code == "dry_run") | .detail.would_select' answer.json)" == 5 ]] && break
    ((SECONDS < end)) || break
    sleep 3
  done
  expect "terminate dry run on the saturated database" 200 blocked dry_run
  log "   ...   dry run would select $(jq -c '[.reasons[] | select(.code == "dry_run") | .detail.would_select]' answer.json)"

  send terminate terminate_request
  expect "terminate on the saturated database" 202 pending_approval approval_required
  [[ "$(jq -r .status answer.json)" == pending_approval ]] && approval_flow "terminate_db_connections"
else
  log "== terminate_db_connections: skipped (GUARD_FEATURES has no postgres)"
fi

if ((failures > 0)); then
  log "${failures} check(s) failed"
  exit 1
fi
log "all ODYS examples answered as documented"
