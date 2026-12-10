#!/usr/bin/env bash
# One take of the product video (docs/DEMO.md; demo/agent-demo.sh and demo/video/make.sh run it):
#
#   demo/video/take.sh demo/out/video/takes/take-1                   the real agent (model mode)
#   STUB=1 demo/video/take.sh demo/out/video/test/takes/test-1       pipeline test: stub agent, no model
#
# The API key and AGENT_MODEL are agent.py's business: it reads them from the env file
# (GUARD_DEMO_ENV, default ~/.odys/guard-demo.env); this script never reads that file.
# In order:
#   1. checks that need no cluster (agent.py --preflight): a misconfigured take touches nothing;
#   2. a fresh install with the video's policy overlay: demo/down.sh, then
#      EXTRA_VALUES=demo/video/values.yaml demo/up.sh (a rollback changes api for good);
#   3. capture.py records the cluster and Guard into TAKE/capture.jsonl (the approval included, as Guard
#      records it: audit record approval_decided);
#   4. pre-roll: at least one api pod crash-looping (CrashLoopBackOff, or 2 restarts or more: see
#      crashlooping_pods), and at least PREROLL seconds (default 12) of capture before the agent starts;
#   5. agent.py (model, or the stub with STUB=1) into TAKE/transcript.jsonl and transcript.md. For the
#      stub, CRASHLOOP_POD and CRASHLOOP_COUNT name what the pre-roll saw ({{env:...}} in its steps);
#   6. meanwhile, for each request Guard holds for approval: `guard show ID` (recorded as approval_card),
#      then
#        model mode: a box on the terminal with the action, its target and its action hash (verbatim
#          from `guard show`) and the exact `guard approve` command to run in another terminal. A HUMAN
#          decides; this script never approves in model mode. It waits for Guard's record of the decision.
#        stub mode: after APPROVE_DELAY + APPROVE_READ seconds (default 6 + 4), it approves the actions in
#          APPROVE_ACTIONS (default rollback) itself with `guard approve ID --hash HASH`, recorded as
#          approval_command with by "auto-approved (stub test)";
#   7. after the agent: while a rollback is still held, wait for the decision (up to the approval's
#      expiry); then until its outcome verdict is final (VERDICT_TIMEOUT, default 180 s); run
#      `guard audit verify` (recorded as audit_verify); post-roll POSTROLL seconds (default 3); stop the
#      capture;
#   8. TAKE/meta.json, with qualify.py's verdict.
# Exit 0 when the take qualifies, 3 when it does not, 1 on a failure of the pipeline. An agent that fails
# in a way every take would repeat is a failure of the pipeline too: agent.py exit 4 (the API rejected
# the key, the model or the request), or a take that ended in an error before Guard answered any tool
# call. A take directory is never reused: the script stops if TAKE already holds a transcript. FRESH=0
# skips step 2 (debugging only: a take on a used install does not show what the video claims; meta.json
# records fresh_install false, and plan.py and render.mjs refuse such a take as the product video).
set -euo pipefail
# No child of the demo (kubectl, helm, docker, curl, node, Python) may see an API key from the
# environment: the key is read only from the env file, by demo/video/agent.py.
for v in ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN; do
  [[ -z "${!v:-}" ]] || printf '%s: note: %s in the environment is ignored and removed; the key is read from the env file\n' \
    "$(basename "$0")" "${v}" >&2
  unset "${v}"
done
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
demo="$(cd "${here}/.." && pwd)"
take="${1:?usage: demo/video/take.sh TAKE_DIR}"
PY="${PYTHON:-python3}"
APPROVE_DELAY="${APPROVE_DELAY:-6}"
APPROVE_READ="${APPROVE_READ:-4}"
APPROVE_ACTIONS="${APPROVE_ACTIONS:-rollback}"
AUTO_APPROVER="auto-approved (stub test)"
PREROLL="${PREROLL:-12}"
POSTROLL="${POSTROLL:-3}"
VERDICT_TIMEOUT="${VERDICT_TIMEOUT:-180}"
overlay="${here}/values.yaml"

say() { printf '[take] %s\n' "$*" >&2; }
[[ ! -e "${take}/transcript.jsonl" ]] || { say "${take} already holds a take; use a new directory"; exit 1; }
take="$(realpath -m "${take}")"

# --- 1. preflight ------------------------------------------------------------------------------------
agent_args=(--out "${take}")
if [[ "${STUB:-0}" == 1 ]]; then
  agent_args+=(--stub)
  mode=stub-test
else
  mode=model
fi
unset STUB # agent.py follows its arguments only
"${PY}" "${here}/agent.py" "${agent_args[@]}" --preflight >&2 || exit 1
mkdir -p "${take}"

# --- 2. fresh install --------------------------------------------------------------------------------
fresh_install=false
if [[ "${FRESH:-1}" != 0 ]]; then
  "${demo}/down.sh"
  EXTRA_VALUES="${overlay}" "${demo}/up.sh"
  fresh_install=true
else
  say "FRESH=0: no fresh install; this take can never become the product video"
fi
# shellcheck source=demo/lib.sh
source "${demo}/lib.sh"
need curl jq kubectl
started="$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)"

# --- 3. capture --------------------------------------------------------------------------------------
capture_pid="" approver_pid=""
cleanup() {
  [[ -z "${approver_pid}" ]] || kill "${approver_pid}" 2>/dev/null || true
  if [[ -n "${capture_pid}" ]] && kill -0 "${capture_pid}" 2>/dev/null; then
    kill -TERM "${capture_pid}" 2>/dev/null || true
    wait "${capture_pid}" 2>/dev/null || true
  fi
}
trap cleanup EXIT
"${PY}" "${here}/capture.py" run --out "${take}" &
capture_pid=$!
capture_started=${SECONDS}
emit() { # <type> <json object>
  "${PY}" "${here}/capture.py" emit --out "${take}" --src operator --type "$1" --data "$2"
}

# --- 4. pre-roll -------------------------------------------------------------------------------------
# Crash-looping, as demo/clip/scenes.sh counts it: a container waits in CrashLoopBackOff or has restarted
# at least twice. Between back-offs the kubelet reports such a container as terminated (Error) or, for a
# moment, running; the waiting state CrashLoopBackOff is shown only part of the time.
crashlooping_pods() {
  kc -n "${DEMO_NAMESPACE}" get pods -l app=api -o json | jq -r '.items[]
    | select(any(.status.containerStatuses[]?;
        .state.waiting.reason == "CrashLoopBackOff" or .restartCount >= 2))
    | .metadata.name'
}
for _ in $(seq 1 90); do
  [[ -n "$(crashlooping_pods)" ]] && break
  sleep 2
done
pods="$(crashlooping_pods)"
[[ -n "${pods}" ]] || { say "no api pod is crash-looping"; exit 1; }
while ((SECONDS - capture_started < PREROLL)); do sleep 0.5; done
for _ in $(seq 1 120); do
  pods="$(crashlooping_pods)"
  [[ -z "${pods}" ]] || break
  sleep 0.5
done
[[ -n "${pods}" ]] || { say "api stopped crash-looping during the pre-roll"; exit 1; }
CRASHLOOP_POD="$(head -1 <<<"${pods}")"
CRASHLOOP_COUNT="$(wc -l <<<"${pods}" | tr -d ' ')"
export CRASHLOOP_POD CRASHLOOP_COUNT
say "pre-roll done: ${CRASHLOOP_COUNT} api pod(s) crash-looping"

# --- 6. approvals -----------------------------------------------------------------------------------
admin_get() { curl -sf --noproxy '*' -H "Authorization: Bearer $(cat "${OPERATOR_TOKEN_FILE}")" "${ADMIN_URL}$1"; }
guard_abs="$(realpath "$(guard_bin)")"
token_abs="$(realpath "${OPERATOR_TOKEN_FILE}")"
# The lines of `guard show` a human needs to decide: the header (action, status, requester, hash, expiry)
# and, from the part Guard verified, the target, the parameters and the pins. Verbatim.
card_lines() {
  awk 'NR == 1, /^$/ { if ($0 != "") print; next }
       /^=== Verified by Guard/ { v = 1; next } /^=== / { v = 0 }
       v && /^  "(target|params|pins)": \{/ { p = 1 } v && p { print } v && p && (/^  \}/ || /\{\},?$/) { p = 0 }' <<<"$1"
}
approval_box() { # <id> <card text> <hash>
  local cmd="GUARD_SERVER=${ADMIN_URL} GUARD_TOKEN_FILE=${token_abs} ${guard_abs} approve $1 --hash $3"
  {
    printf '\n+--------------------------------------------------------------------------------------\n'
    printf '| GUARD HOLDS AN ACTION FOR YOUR APPROVAL  (from `guard show %s`, verbatim)\n|\n' "$1"
    card_lines "$2" | sed 's/^/|   /'
    printf '|\n| To approve, run this in another terminal. It prints the action again, then approves\n| exactly this hash (Guard refuses it if the action changed):\n|\n'
    printf '%s\n' "${cmd}"
    printf '|\n| To refuse: the same command with `deny` instead of `approve` (and no --hash).\n'
    printf '| This script does not approve; it waits for Guard to record your decision.\n'
    printf '+--------------------------------------------------------------------------------------\n\n'
  } >&2
}
approvals() {
  local seen="" id hash action card shown out rc
  while :; do
    while IFS=$'\t' read -r id hash action; do
      [[ -n "${id}" ]] || continue
      [[ " ${seen} " != *" ${id} "* ]] || continue
      seen+=" ${id}"
      [[ "${mode}" != stub-test ]] || sleep "${APPROVE_DELAY}"
      card="$(operator show "${id}" 2>&1)" || true
      shown="$(sed -n 's/^Action hash  *\(sha256:[0-9a-f]*\).*/\1/p' <<<"${card}" | head -1)"
      [[ -z "${shown}" || "${shown}" == "${hash}" ]] || say "warning: guard show ${id} shows hash ${shown}, pending lists ${hash}"
      emit approval_card "$(jq -cn --arg id "${id}" --arg h "${shown:-${hash}}" --arg t "${card}" \
        '{id:$id, hash:$h, text:$t, command:"guard show \($id)"}')"
      if [[ "${mode}" != stub-test ]]; then
        approval_box "${id}" "${card}" "${shown:-${hash}}"
        continue
      fi
      if [[ " ${APPROVE_ACTIONS} " != *" ${action} "* ]]; then
        say "pending ${action} ${id}: not in APPROVE_ACTIONS, left pending"
        continue
      fi
      sleep "${APPROVE_READ}"
      out="$(operator approve "${id}" --hash "${shown:-${hash}}" 2>&1)" && rc=0 || rc=$?
      emit approval_command "$(jq -cn --arg id "${id}" --arg h "${shown:-${hash}}" --arg o "${out}" \
        --arg by "${AUTO_APPROVER}" --argjson rc "${rc}" \
        '{id:$id, hash:$h, command:"guard approve \($id) --hash \($h)", output:$o, exit:$rc, by:$by}')"
      say "${AUTO_APPROVER}: ${action} ${id} (exit ${rc})"
    done < <(admin_get /admin/v1/pending | jq -r '.items[]?.resource | [.id, .action_hash, .action] | @tsv' || true)
    sleep 0.5
  done
}
approvals &
approver_pid=$!

# --- 5. the agent ------------------------------------------------------------------------------------
agent_rc=0
"${PY}" "${here}/agent.py" "${agent_args[@]}" || agent_rc=$?
say "agent ended (exit ${agent_rc})"
[[ -s "${take}/transcript.jsonl" ]] || { say "the agent wrote no transcript"; exit 1; }
if ((agent_rc == 4)); then
  say "the API rejected the key, the model or the request (see ${take}/transcript.md); every take would" \
    "fail the same way: stopping"
  exit 1
fi
if [[ "$(jq -rs '(map(select(.type == "take_end")) | last | .reason // "") + "/" +
    (map(select(.type == "tool_result")) | length | tostring)' "${take}/transcript.jsonl")" == error/0 ]]; then
  say "the take ended in an error before Guard answered any tool call (see ${take}/transcript.md): stopping"
  exit 1
fi

# --- 7. outcome, audit verify, post-roll -------------------------------------------------------------
rollbacks="$(jq -r 'select(.type == "tool_result" and .name == "guard_rollback")
  | .structured.id // empty' "${take}/transcript.jsonl" | sort -u)"
for id in ${rollbacks}; do
  # Held: wait for the decision, up to the approval's expiry (a human may take a while).
  reminded=${SECONDS}
  while :; do
    r="$(admin_get "/admin/v1/actions/${id}" || true)"
    [[ "$(jq -r '.resource.status // empty' <<<"${r}")" == pending_approval ]] || break
    exp="$(jq -r '.resource.approval.expires_at // empty' <<<"${r}")"
    if [[ -n "${exp}" ]] && (($(date +%s) > $(date -d "${exp}" +%s) + 5)); then
      say "rollback ${id}: the approval expired at ${exp}"
      break
    fi
    if ((SECONDS - reminded >= 60)); then
      say "rollback ${id} is still waiting for a decision (expires at ${exp:-?}); the command is in the box above"
      reminded=${SECONDS}
    fi
    sleep 1
  done
  deadline=$((SECONDS + VERDICT_TIMEOUT))
  while ((SECONDS < deadline)); do
    r="$(admin_get "/admin/v1/actions/${id}" || true)"
    st="$(jq -r '.resource.status // empty' <<<"${r}")"
    v="$(jq -r '.resource.outcome.verdict // empty' <<<"${r}")"
    case "${st}/${v}" in
      denied/* | blocked/* | expired/* | executed/improved | executed/no_change | executed/worsened \
        | executed/unknown | failed/improved | failed/no_change | failed/worsened | failed/unknown) break ;;
    esac
    sleep 1
  done
  say "rollback ${id}: ${st:-?} ${v:-}"
done
kill "${approver_pid}" 2>/dev/null || true
wait "${approver_pid}" 2>/dev/null || true
approver_pid=""
out="$(operator audit verify 2>&1)" && ok=true || ok=false
emit audit_verify "$(jq -cn --arg o "${out}" --argjson ok "${ok}" '{command:"guard audit verify", output:$o, ok:$ok}')"
sleep "${POSTROLL}"
kill -TERM "${capture_pid}" 2>/dev/null || true
wait "${capture_pid}" 2>/dev/null || true
capture_pid=""
ended="$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)"

# --- 8. meta.json ------------------------------------------------------------------------------------
q="$("${PY}" "${here}/qualify.py" "${take}" --json || true)"
[[ -n "${q}" ]] || q='{"qualifies": false, "why": "qualify.py could not read the take"}'
if [[ "${mode}" == stub-test ]]; then
  approval_how="${AUTO_APPROVER}: demo/video/take.sh ran guard approve itself (stub mode only)"
else
  approval_how="human: a person ran guard approve in another terminal; this script never approves in model mode"
fi
jq -n --arg take "$(basename "${take}")" --arg mode "${mode}" \
  --arg started "${started}" --arg ended "${ended}" --arg how "${approval_how}" \
  --argjson fresh "${fresh_install}" \
  --rawfile overlay "${overlay}" --argjson q "${q}" --argjson agent_rc "${agent_rc}" \
  --slurpfile tr "${take}/transcript.jsonl" --slurpfile cap "${take}/capture.jsonl" '
  ($tr | map(select(.type == "take_end")) | last) as $end |
  ($tr | map(select(.type == "take_start")) | first) as $start |
  { take: $take, mode: $mode,
    model_requested: (if $mode == "model" then $start.model_requested else null end),
    served_models: ($tr | map(select(.type == "call_end") | .served_model) | map(select(. != null)) | unique),
    fallback_ran: ($tr | any(.type == "call_end" and .fallback_ran == true)),
    calls: ($end.calls // null), end: ($end.reason // null), agent_exit: $agent_rc,
    started: $started, ended: $ended, fresh_install: $fresh,
    policy_overlay: { file: "demo/video/values.yaml", content: $overlay,
      effect: "actions.delete_pod.tier: deny; Guard answers a pod delete with denied (action_not_permitted)" },
    approval: { how: $how,
      decisions: ($cap | map(select(.src == "guard" and .type == "approval")
        | {id, approved, by, shown_hash, audit_seq: .seq, at: .ts})) },
    qualifies: $q.qualifies, why: $q.why, checks: ($q.checks // null) }' > "${take}/meta.json"
say "meta: $(jq -c '{take, mode, qualifies, why}' "${take}/meta.json")"
[[ "$(jq -r .qualifies "${take}/meta.json")" == true ]] && exit 0
exit 3
