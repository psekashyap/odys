#!/usr/bin/env bash
# ODYS host hold protocol: run ONE agent computation under a hold watchdog.
#
#   tools/odys-hold/hold-run.sh <command> [args...]
#
# - Refuses to start (exit 9) while any hold file exists.
# - Runs the command in its own session/process group and polls the hold files every HOLD_POLL_S seconds (default 2).
#   It looks every 0.1 s whether the command has ended, so it returns as soon as the command does.
#   If a hold appears, it sends TERM to the whole process group, then KILL after HOLD_GRACE_S (default 10), stops any
#   docker container whose image matches HOLD_DOCKER_ANCESTOR (optional, for containerised jobs such as the portable
#   check), and exits 8 (ABORTED_BY_HOLD).
# - Otherwise exits with the command's own exit code.
#
# Hold files: HOLD_FILES, colon-separated. Default: ~/odys-work/completion/LIVE-HOLD:~/factory-store/STOP.
# Tests point HOLD_FILES at scratch paths so they never create the real files.
#
# Scope: this enforces the hold for commands launched through it. Ad hoc commands run outside it are still governed by
# discipline alone (check `hold-check.sh` first).
set -uo pipefail
[ "$#" -ge 1 ] || { echo "usage: hold-run.sh <command> [args...]" >&2; exit 64; }
HOLD_FILES=${HOLD_FILES:-$HOME/odys-work/completion/LIVE-HOLD:$HOME/factory-store/STOP}
POLL=${HOLD_POLL_S:-2}
GRACE=${HOLD_GRACE_S:-10}
held() { local IFS=:; local f; for f in $HOLD_FILES; do [ -n "$f" ] && [ -e "$f" ] && { echo "$f"; return 0; }; done; return 1; }
ts() { date -u +%FT%TZ; }
if h=$(held); then echo "HOLD_REFUSED $(ts) hold present: $h" >&2; exit 9; fi
# its own session and process group, so that a hold stops the whole tree. setsid(1) is util-linux; where it is missing
# (macOS) Python makes the session.
if command -v setsid >/dev/null 2>&1; then setsid "$@" &
else "${ODYS_PYTHON:-python3}" -c 'import os, sys; os.setsid(); os.execvp(sys.argv[1], sys.argv[1:])' "$@" &
fi
pid=$!
pgid=$pid
ticks=$(awk -v p="$POLL" 'BEGIN { t = int(p * 10 + 0.5); print (t < 1 ? 1 : t) }')    # the poll interval in 0.1 s steps
tick=0
while kill -0 "$pid" 2>/dev/null; do
  if [ $((tick % ticks)) -eq 0 ] && h=$(held); then
    echo "HOLD_ABORT $(ts) hold appeared: $h; stopping process group $pgid" >&2
    kill -TERM -- "-$pgid" 2>/dev/null
    for _ in $(seq 1 "$GRACE"); do kill -0 -- "-$pgid" 2>/dev/null || break; sleep 1; done
    kill -KILL -- "-$pgid" 2>/dev/null
    if [ -n "${HOLD_DOCKER_ANCESTOR:-}" ]; then
      docker ps -q --filter "ancestor=$HOLD_DOCKER_ANCESTOR" | xargs -r docker kill >/dev/null 2>&1
    fi
    wait "$pid" 2>/dev/null
    echo "ABORTED_BY_HOLD $(ts)" >&2
    exit 8
  fi
  tick=$((tick + 1))
  sleep 0.1
done
wait "$pid"
exit $?
