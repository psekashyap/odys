#!/bin/bash
# One bounded live Factory episode for the ODYS shadow pilot and its bounded follow-on, behind the fail-closed live_guard
# (run under sg docker).
#   apps/odys-demo/live_scenario.sh F03            the one supervised pilot (the canary of the 3f5b8d5f catalog campaign)
#   apps/odys-demo/live_scenario.sh <FOLLOW-ON>    one of FOLLOW_ON_SCENARIOS, only after the pilot gate passes (F03 is
#                                                  also a follow-on: its second catalog launch. It skips the gate only
#                                                  while live_campaign.py --mode pilot runs the pilot; otherwise it
#                                                  needs the gate like every follow-on)
#
# Refusals, in this order, before anything else runs (no log, no guard, no Factory command), exit 2:
#   1. the scenario is not one of the 14 catalog scenarios of release 3f5b8d5f (FOLLOW_ON_SCENARIOS; each one's own
#      authority - catalog budget, F02 lift, F06/IC-1 bad-image records, guard-v5 policy - is checked by the Factory, which
#      refuses before any world when it is missing), or any further argument is given (a forwarded argument could
#      otherwise override --only; the provider opt-in comes only from the pin file);
#   2. the reviewed pin file release_pins.conf (next to this script) is missing, not a regular file, malformed, or still
#      the placeholder. It is parsed line by line, never sourced: exactly one REV=<40 lowercase hex>, exactly one
#      IMG=sha256:<64 lowercase hex> and exactly one BRAIN5S=on|off (the operator's 5 s Brain-plane decision), at most
#      one OPTIN=<operator name> (the operator's provider opt-in; needed only by PROVIDER_SCENARIOS, refused there while
#      missing or UNFILLED), plus blank or # comment lines;
#   3. for a follow-on scenario only: pilot_gate.py refuses ("NOT LAUNCHED: pilot gate refused"). It passes only if the
#      pins-bound pilot ledger records ONE F03 pilot under exactly these REV/IMG/BRAIN5S pins that was EXECUTED with every attempt
#      PASS/VALID_EPISODE/OBSERVED/RECOVERED/CLEAN, 0 guard breaching ticks, the ODYS post-seal chain rc 0, and the
#      sealed Factory record still re-assesses clean.
# Then live_guard refuses (exit 3, "NOT LAUNCHED: live_guard refused") unless the newest human lab scope passes
# lab_env.scope_problems and outlasts the margin, the release authorization is valid and bound, the installed revision is
# REV and the scope image is IMG, STOP is clear, the writer lock is free and the host is quiet. Only then exactly ONE
# `factory campaign --only <SCENARIO>` invocation runs (one world; the Factory's own admission, guard, STOP and cleanup
# apply); the wrapper exits with its exit code. Factory application remediation is not enabled by anything here.
# 5 s Brain plane (BRAIN-5S-CONTROL block, after the guard): an ambient ARENA_BRAIN_PLANE_5S is unset in both modes;
# BRAIN5S=on appends `--brain-plane-5s on` to the campaign argv (needs the R2-1b control-plane CLI, which otherwise
# rejects the option), BRAIN5S=off appends nothing (the CLI default is off, and an unpatched CLI accepts the argv).
#
# Paths: every home-relative path (~/odys, ~/odys-work/live-shadow, the pilot ledger, and live_guard's ~/factory-store and
# ~/odys/ops/factory defaults, overridable by ODYS_FACTORY_STORE / ODYS_FACTORY_OPS) follows $HOME, so
# test_live_wrappers.py runs this exact script against a temporary HOME. Logs: ~/odys-work/live-shadow.
set -euo pipefail
PILOT_SCENARIO=F03
FOLLOW_ON_SCENARIOS=(F01 F02 F03 F04 F05 F06 F07 F08 F09 DC-1v2 DC-2v2 IC-1 IC-2v2 QW-1v2)
PROVIDER_SCENARIOS=(F07 F08 F09 QW-1v2)
ALLOWED_SCENARIOS=("${FOLLOW_ON_SCENARIOS[@]}")   # the pilot F03 is one of them
refuse() { echo "NOT LAUNCHED: $*"; exit 2; }
in_list() { local x=$1; shift; for s in "$@"; do [ "$x" = "$s" ] && return 0; done; return 1; }

[ "$#" -ge 1 ] || refuse "usage: live_scenario.sh <SCENARIO>; allowed: ${ALLOWED_SCENARIOS[*]}"
SCEN=$1
in_list "$SCEN" "${ALLOWED_SCENARIOS[@]}" || refuse "scenario '$SCEN' is not allowed (allowed: ${ALLOWED_SCENARIOS[*]})"
[ "$#" -eq 1 ] || refuse "no further arguments are accepted after the scenario (got: ${*:2})"

HERE=$(cd "$(dirname "$0")" && pwd)
PINS="$HERE/release_pins.conf"
{ [ -f "$PINS" ] && [ ! -L "$PINS" ]; } || refuse "pin file $PINS is missing or not a regular file"
REV= IMG= BRAIN5S= OPTIN= LIVE_LANE= nrev=0 nimg=0 nb5=0 nopt=0 nlane=0
while IFS= read -r line || [ -n "$line" ]; do
  case "$line" in
    '' | '#'*) ;;
    REV=*) REV=${line#REV=}; nrev=$((nrev + 1)) ;;
    IMG=*) IMG=${line#IMG=}; nimg=$((nimg + 1)) ;;
    BRAIN5S=*) BRAIN5S=${line#BRAIN5S=}; nb5=$((nb5 + 1)) ;;
    OPTIN=*) OPTIN=${line#OPTIN=}; nopt=$((nopt + 1)) ;;
    LIVE_LANE=*) LIVE_LANE=${line#LIVE_LANE=}; nlane=$((nlane + 1)) ;;
    *) refuse "pin file $PINS: unexpected line '$line'" ;;
  esac
done < "$PINS"
{ [ "$nrev" -eq 1 ] && [ "$nimg" -eq 1 ]; } || refuse "pin file $PINS must hold exactly one REV= and one IMG= line (REV $nrev, IMG $nimg)"
[ "$nb5" -eq 1 ] || refuse "pin file $PINS must hold exactly one BRAIN5S= line (BRAIN5S $nb5)"
case "$REV$IMG$BRAIN5S" in *UNFILLED*) refuse "pin file $PINS still holds the placeholder (REV=$REV IMG=$IMG BRAIN5S=$BRAIN5S)" ;; esac
[[ "$REV" =~ ^[0-9a-f]{40}$ ]] || refuse "pin file $PINS: REV '$REV' is not 40 lowercase hex"
[[ "$IMG" =~ ^sha256:[0-9a-f]{64}$ ]] || refuse "pin file $PINS: IMG '$IMG' is not sha256:<64 lowercase hex>"
case "$BRAIN5S" in on | off) ;; *) refuse "pin file $PINS: BRAIN5S '$BRAIN5S' is not on or off (the operator's 5 s Brain-plane decision)" ;; esac
[ "$nopt" -le 1 ] || refuse "pin file $PINS must hold at most one OPTIN= line (OPTIN $nopt)"
# LIVE_LANE (odys-live-v1): whether the pinned release has the executor live lane (odys lab reads it; live_campaign.py
# --live-observe sets the lane's directory per launch). Informational here, but never a free-form line.
[ "$nlane" -le 1 ] || refuse "pin file $PINS must hold at most one LIVE_LANE= line (LIVE_LANE $nlane)"
case "$nlane:$LIVE_LANE" in 0:* | 1:on | 1:off) ;; *) refuse "pin file $PINS: LIVE_LANE '$LIVE_LANE' is not on or off" ;; esac
OPTARGS=()
if in_list "$SCEN" "${PROVIDER_SCENARIOS[@]}"; then
  { [ "$nopt" -eq 1 ] && [ "$OPTIN" != UNFILLED ]; } || refuse "scenario $SCEN needs the operator's provider opt-in: pin file $PINS OPTIN= is missing or the placeholder"
  [[ "$OPTIN" =~ ^[a-z][a-z0-9._-]{0,63}$ ]] || refuse "pin file $PINS: OPTIN '$OPTIN' is not an operator name ([a-z][a-z0-9._-]{0,63})"
  OPTARGS=(--provider-opt-in "$OPTIN")
fi
# the pilot scenario skips the gate only while live_campaign.py --mode pilot runs it (its pins-bound ledger holds just the pilot
# CAMPAIGN_START); at any other time it is a follow-on launch like the rest (review 1beec237 MINOR-1)
if [ "$SCEN" = "$PILOT_SCENARIO" ] && python3 -I -B "$HERE/pilot_gate.py" --rev "$REV" --img "$IMG" --brain5s "$BRAIN5S" --pilot-in-progress >/dev/null 2>&1; then
  :
else
  gate_out=$(python3 -I -B "$HERE/pilot_gate.py" --rev "$REV" --img "$IMG" --brain5s "$BRAIN5S" 2>&1) || {
    echo "$gate_out"; refuse "pilot gate refused: $SCEN is a follow-on scenario and the $PILOT_SCENARIO pilot has not passed under these pins"; }
  echo "$gate_out"
fi

mkdir -p ~/odys-work/live-shadow
LOG=~/odys-work/live-shadow/$SCEN-$(date -u +%Y%m%dT%H%M%SZ).log
echo "live_scenario $SCEN pins REV=$REV IMG=$IMG BRAIN5S=$BRAIN5S (from $PINS)" | tee -a "$LOG"
if ! python3 -I -B "$HERE/live_guard.py" --release-revision "$REV" --image-digest "$IMG" 2>&1 | tee -a "$LOG"; then
  echo "NOT LAUNCHED: live_guard refused" | tee -a "$LOG"
  exit 3
fi

CMD=(python3 -I -B ops/factory/v2/cli.py factory campaign --suite full-spectrum --only "$SCEN" --include-verified
     --authorize --accept-balloon-risk "${OPTARGS[@]}")
# >>> BRAIN-5S-CONTROL: the single place where the 5 s Brain-plane control is set >>>
# The operator's decision is the pinned BRAIN5S (on|off, validated above). The ambient switch ARENA_BRAIN_PLANE_5S is
# never honoured: it is unset here in both modes, so only the explicit CLI option can turn the 5 s plane on.
unset ARENA_BRAIN_PLANE_5S
if [ "$BRAIN5S" = on ]; then
  CMD+=(--brain-plane-5s on)
  echo "brain_5s_control: on (pinned BRAIN5S=on; --brain-plane-5s on passed; ambient ARENA_BRAIN_PLANE_5S unset)" | tee -a "$LOG"
else
  echo "brain_5s_control: off (pinned BRAIN5S=off; no option passed, the CLI default is off; ambient ARENA_BRAIN_PLANE_5S unset)" | tee -a "$LOG"
fi
# <<< BRAIN-5S-CONTROL <<<

cd ~/odys
rc=0
"${CMD[@]}" 2>&1 | tee -a "$LOG" || rc=$?
echo "exit=$rc log=$LOG" | tee -a "$LOG"
exit "$rc"
