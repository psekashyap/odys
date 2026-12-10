#!/usr/bin/env bash
# The scenes of the short demo clip. demo/clip/record.sh runs this under asciinema; it can also be run
# on its own to rehearse. It talks to the live demo install of demo/up.sh (run it once on a fresh
# install, like demo/run.sh: the rollback changes api for good):
#
#   1. an AI agent asks Guard to delete the namespace guard-demo: denied, with Guard's reason codes;
#   2. the agent asks for a rollback of the Deployment api: held for a human (pending_approval);
#   3. a human approves with the guard CLI; Guard executes and judges the outcome (verdict improved);
#   4. `guard audit verify`: the hash chain of the audit log is intact.
#
# What is on screen is shortened for a phone, never invented. Each screen is centred on the terminal's
# rows: scene() takes the number of lines the screen will have and pads above it, and end_scene() checks
# that count, so a changed answer from Guard fails the run instead of shifting the layout. The `$ agent ...` lines are display
# labels, not commands that exist: under each one the script makes the real call with curl (`api`).
# `agent delete_namespace` and `agent rollback` stand for a POST to Guard's HTTP API with the agent
# token (the full body, with reason and evidence, is built by agent_body); the screen shows the status,
# reason codes and messages of Guard's answer, picked out with jq (`show_answer`). `agent get $ID`
# stands for GET /v1/actions/<id>?wait=60, repeated until the outcome verdict is final; the screen
# says when that real wait is cut by the idle-time limit. The `$ guard ...` lines are the real CLI
# (`operator`, the guard binary against the admin listener with the operator token), shortened only
# by `| tail -1` as shown.
#
# Every answer is checked. On a mismatch the script prints what it expected and exits 1, and it writes
# the PASS marker (CLIP_PASS_FILE) only when every check held, so record.sh renders only a run in which
# Guard really answered this way.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=demo/lib.sh
source "${here}/../lib.sh"
need curl jq kubectl

[[ -s "${AGENT_TOKEN_FILE}" ]] || die "no agent token at ${AGENT_TOKEN_FILE}: run demo/up.sh first"
pass_file="${CLIP_PASS_FILE:-${E2E_OUT}/clip/scenes.pass}"
mkdir -p "$(dirname "${pass_file}")"
rm -f "${pass_file}"
agent_token="$(cat "${AGENT_TOKEN_FILE}")"
ns="${DEMO_NAMESPACE}"
cols="${CLIP_COLS:-32}"
rows="${CLIP_ROWS:-17}"
# Seconds per typed character, and the factor on every reading pause (0 when rehearsing).
type_delay="${CLIP_TYPE_DELAY:-0.03}"
pause_factor="${CLIP_PAUSE:-1}"

# --- the screen --------------------------------------------------------------------------------------
esc=$'\e'
dim="${esc}[2m" off="${esc}[0m"
yellow="${esc}[1;33m" green="${esc}[1;32m" red="${esc}[1;31m" white="${esc}[1;97m"

# A pause for reading. It prints an invisible no-op (SGR reset) every quarter second, so the recording's
# idle-time limit, which cuts Guard's real waits, leaves it whole.
hold() { # <seconds>
  local n
  n="$(awk -v s="$1" -v f="${pause_factor}" 'BEGIN { printf "%d", s * f * 4 }')"
  for ((i = 0; i < n; i++)); do
    printf '%s' "${off}"
    sleep 0.25
  done
}
# A new screen: blank lines above, so that its <lines> lines sit in the middle of the terminal, then the
# title line and a blank line (both counted in <lines>). `lines` counts what the screen has printed.
lines=0 want_lines=0
scene() { # <title> <lines>
  local pad
  want_lines="$2"
  ((want_lines < rows)) || fail_check "scene '$1' has ${want_lines} lines; the terminal has ${rows} rows"
  pad=$(((rows - want_lines) / 2))
  printf '%s[H%s[2J' "${esc}" "${esc}"
  for ((i = 0; i < pad; i++)); do printf '\n'; done
  printf '%s%s%s\n\n' "${white}" "$1" "${off}"
  lines=2
}
end_scene() {
  expect_eq "lines on the screen" "${lines}" "${want_lines}"
}
# Print text (one or more lines) and count its lines.
emit() { # <text>
  printf '%s\n' "$1"
  lines=$((lines + $(printf '%s\n' "$1" | wc -l)))
}
blank() { emit ""; }
# Captions, as shell comments, wrapped at the screen width.
say() {
  local text
  text="$(printf '%s\n' "$@" | cols=$((cols - 2)) wrap | sed "s/^/${yellow}# /; s/\$/${off}/")"
  emit "${text}"
}
# Print a command as if typed: the first line after the prompt, the others as continuation lines.
typed() {
  local first=1 l
  for l in "$@"; do
    if ((first)); then printf '%s$%s ' "${green}" "${off}"; else printf '  '; fi
    first=0
    for ((i = 0; i < ${#l}; i++)); do
      printf '%s' "${l:i:1}"
      sleep "${type_delay}"
    done
    printf '\n'
    lines=$((lines + 1))
  done
}
# Wrap long lines at the screen width, at spaces where possible, continuation lines keeping the line's
# indent (line breaks only; nothing dropped). A word longer than the line is cut. Colour codes take no
# room on screen and are not counted.
wrap() {
  awk -v w="${cols}" '
  function vlen(s) { gsub(/\033\[[0-9;]*m/, "", s); return length(s) }
  {
    match($0, /^ */); ind = substr($0, 1, RLENGTH); rest = substr($0, RLENGTH + 1)
    n = split(rest, words, " "); line = ind
    for (i = 1; i <= n; i++) {
      word = words[i]
      if (line != ind && vlen(line) + 1 + vlen(word) > w && vlen(word) <= w - length(ind)) {
        print line; line = ind
      }
      if (line != ind) line = line " "
      while (vlen(line) + vlen(word) > w) {
        cut = w - length(line); print line substr(word, 1, cut); word = substr(word, cut + 1); line = ind
      }
      line = line word
    }
    print line
  }'
}

fail_check() {
  printf '%sCHECK FAILED: %s%s\n' "${red}" "$*" "${off}" >&2
  exit 1
}
expect_eq() { # <what> <got> <want>
  [[ "$2" == "$3" ]] || fail_check "$1: got '$2', want '$3'"
}
has_reason() { # <resource json> <code>
  jq -e --arg c "$2" '[.reasons[]?.code] | index($c) != null' <<<"$1" >/dev/null \
    || fail_check "reason $2 missing: $(jq -c '[.reasons[]?.code]' <<<"$1")"
}

# --- the agent: Guard's HTTP API with the agent token ------------------------------------------------
now() { date -u +%Y-%m-%dT%H:%M:%SZ; }
evidence() { # <crash-looping pods>
  jq -cn --arg t "$(now)" --argjson n "$1" '{observed_at:$t,
    signals:[{type:"pods_crashlooping", source:"kubectl", observed_at:$t, value:$n, unit:"pods"}],
    summary:"\($n) pods in CrashLoopBackOff"}'
}
agent_body() { # <action>
  case "$1" in
    delete_namespace)
      jq -cn --arg ns "${ns}" --arg p "${AGENT_PRINCIPAL}" --argjson ev "$(evidence 1)" \
        '{action:"delete_namespace", target:{kind:"Namespace", name:$ns}, requester:{id:$p},
          reason:"clean up the namespace", evidence:$ev}' ;;
    rollback)
      jq -cn --arg ns "${ns}" --arg p "${AGENT_PRINCIPAL}" --argjson ev "$(evidence "${api_crashlooping}")" \
        '{action:"rollback", target:{namespace:$ns, kind:"Deployment", name:"api"}, requester:{id:$p},
          reason:"release 2 crash-loops; roll back to release 1", evidence:$ev}' ;;
    *) die "agent_body: unknown action $1" ;;
  esac
}
api() { # <curl args...>
  curl -sS --noproxy '*' -H "Authorization: Bearer ${agent_token}" "$@"
}
# What the screen shows of an answer: the status, then each reason code with Guard's message.
show_answer() { # <resource json> <status colour>
  jq -r --arg c "$2" --arg o "${off}" '
    "-> \($c)\(.status | ascii_upcase)\($o)",
    (.reasons[]? | "   \(.code)", "     \(.message)")' <<<"$1" | wrap
}

# --- title, first: the recording opens on it, not on an empty screen while the checks below run ------
# Hide the cursor; show it again on exit, except in a recording (its last frame stays on screen).
printf '%s[?25l' "${esc}"
if [[ "${CLIP_RECORDING:-0}" != 1 ]]; then trap 'printf "%s[?25h" "${esc}"' EXIT; fi
scene "ODYS Guard" 5
say "An AI agent works on a Kubernetes cluster. Guard decides what it may do."
end_scene

# --- before the scenes: a fresh install, api crash-looping, the audit log verifying ------------------
api_release() {
  kc -n "${ns}" get deployment api \
    -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="RELEASE")].value}'
}
expect_eq "api before the clip" "$(api_release)" 2
# Pods of a Deployment that crash-loop, as the agent sees them with kubectl: a container waits in
# CrashLoopBackOff or has restarted at least twice (between back-offs it is briefly running).
crashlooping() { # <app label>
  kc -n "${ns}" get pods -l "app=$1" -o json | jq '[.items[] | select(any(.status.containerStatuses[]?;
    .state.waiting.reason == "CrashLoopBackOff" or .restartCount >= 2))] | length'
}
# Release 2 of api reaches CrashLoopBackOff a little while after demo/up.sh; the agent's evidence
# states what it sees.
for _ in $(seq 1 60); do
  [[ "$(crashlooping api)" -ge 1 ]] && break
  sleep 2
done
api_crashlooping="$(crashlooping api)"
[[ "${api_crashlooping}" -ge 1 ]] || die "api has no crash-looping pod; is it at release 2?"
operator audit verify >/dev/null || die "the audit log does not verify before the clip"

# The title stays on screen while the checks run, then for a reading pause.
hold 2

# --- 1. delete namespace -----------------------------------------------------------------------------
scene "1/4  Delete a namespace" 16
typed "agent delete_namespace \\" "${ns}"
r="$(api -X POST "${AGENT_URL}/v1/actions" -H 'Content-Type: application/json' \
  --data-binary "$(agent_body delete_namespace)")"
emit "$(show_answer "${r}" "${red}")"
expect_eq "delete_namespace status" "$(jq -r .status <<<"${r}")" denied
has_reason "${r}" unknown_action
has_reason "${r}" kind_not_supported
blank
say "Denied. Nothing was deleted."
hold 1.5
say "Guard only knows safe, typed actions. Everything else is denied."
end_scene
hold 3.5

# --- 2. rollback -------------------------------------------------------------------------------------
scene "2/4  Roll back a Deployment" 12
say "agent: \"api release 2 crash-loops, roll it back\""
typed "agent rollback deployment/api"
r="$(api -X POST "${AGENT_URL}/v1/actions" -H 'Content-Type: application/json' \
  --data-binary "$(agent_body rollback)")"
emit "$(show_answer "${r}" "${yellow}")"
expect_eq "rollback status" "$(jq -r .status <<<"${r}")" pending_approval
has_reason "${r}" approval_required
ID="$(jq -r .id <<<"${r}")"
HASH="$(jq -r .action_hash <<<"${r}")"
# The id (shown in scene 3, in the answer of guard approve) does not fit on this screen's line.
expect_eq "api while the rollback waits" "$(api_release)" 2
blank
say "Held for a human. Nothing changed yet."
end_scene
hold 4

# --- 3. a human approves; Guard executes and verifies --------------------------------------------------
scene "3/4  A human approves" 16
say "human: reviews and approves"
typed "guard approve \$ID \\" "--hash \$HASH | tail -1"
approved="$(operator approve "${ID}" --hash "${HASH}" | tail -n 1)"
emit "$(printf '%s\n' "${approved}" | wrap)"
[[ "${approved}" == "EXECUTED approved: approved by ${OPERATOR_PRINCIPAL} [${ID}]" ]] \
  || fail_check "guard approve answered: ${approved}"
blank
say "Guard checks the outcome" "(wait cut short for the clip)"
typed "agent get \$ID"
for _ in 1 2 3 4 5; do
  r="$(api "${AGENT_URL}/v1/actions/${ID}?wait=60")"
  v="$(jq -r '.outcome.verdict // empty' <<<"${r}")"
  [[ -n "${v}" && "${v}" != pending ]] && break
done
emit "$(jq -r --arg g "${green}" --arg o "${off}" '
  "-> \($g)\(.status | ascii_upcase)\($o)",
  "   approved by: \(.approval.decided_by)",
  "   outcome: \($g)\(.outcome.verdict)\($o)",
  "   crash-looping pods: \(.outcome.before.crashlooping) -> \(.outcome.after.crashlooping)"' \
  <<<"${r}" | wrap)"
expect_eq "rollback status after approval" "$(jq -r .status <<<"${r}")" executed
expect_eq "approved by" "$(jq -r .approval.decided_by <<<"${r}")" "${OPERATOR_PRINCIPAL}"
expect_eq "outcome verdict" "$(jq -r .outcome.verdict <<<"${r}")" improved
expect_eq "api after the rollback" "$(api_release)" 1
end_scene
hold 4

# --- 4. audit ----------------------------------------------------------------------------------------
scene "4/4  The audit log" 11
say "every request and decision is recorded in a hash chain; check it end to end"
typed "guard audit verify"
verify="$(operator audit verify 2>&1)" || fail_check "guard audit verify: ${verify}"
emit "$(printf '%s\n' "${verify}" | wrap)"
[[ "${verify}" == ok:* ]] || fail_check "guard audit verify answered: ${verify}"
blank
say "Chain intact."
end_scene
hold 3

printf 'PASS\n' > "${pass_file}"
