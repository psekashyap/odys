#!/usr/bin/env bash
# Regression test for isolation-test.sh cleanup (G4 closure): the test is
# started with its hold hook, which leaves one disposable Brain server
# running as odys-brain, and then ended by INT, TERM or HUP sent to the
# script's own PID only (its children receive nothing), or by a normal exit.
# Each time, the held server's process group must be empty, no process may
# still reference the work directory, the directory must be gone, and the
# disposable accounts must not exist. Last, a pre-existing account with a
# disposable name must make the test refuse, and must survive it.
#
# usage: scripts/isolation-cleanup-test.sh   (writes $ODYS_VERIFY_OUT/ISOLATION-CLEANUP.json if set)
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
skip() { echo "SKIPPED: $1"; exit 3; }
[[ "$(id -u)" == 0 ]] || skip "isolation-cleanup-test needs root (it runs isolation-test.sh)"

# shellcheck source=lib/privdir.sh
PRIVDIR_REPO="$(cd "$here/../.." && pwd -P)" . "$here/scripts/lib/privdir.sh"
scratch=""
private_dir scratch odys-cleanup-test || exit 1
trap 'safe_rm "$scratch"' EXIT
in_group() { # processes in process group $1
  local f st
  for f in /proc/[0-9]*/stat; do
    st="$(cat "$f" 2>/dev/null)" || continue
    [[ "$(awk '{print $3}' <<<"${st##*) }")" == "$1" ]] && { f="${f#/proc/}"; echo "${f%/stat}"; }
  done
}
refs() { # processes whose argv references $1
  local f pid
  for f in /proc/[0-9]*/cmdline; do
    pid="${f#/proc/}"; pid="${pid%/cmdline}"
    tr '\0' ' ' <"$f" 2>/dev/null | grep -qF -- "$1/" && echo "$pid"
  done
}

pass=0 fail=0 results=()
for how in INT TERM HUP EXIT; do
  log="$scratch/$how.log"
  hold=1; [[ "$how" == EXIT ]] && hold=exit
  # a background job of a non-interactive shell starts with SIGINT ignored,
  # which bash cannot trap; restore the default, as in a foreground run
  ODYS_ISOLATION_HOLD="$hold" env --default-signal=INT "$here/scripts/isolation-test.sh" >"$log" 2>&1 &
  pid=$!
  work="" group=""
  for _ in $(seq 1 600); do # build and fixture generation come first
    read -r work group < <(sed -n 's/^HOLD //p' "$log")
    [[ -n "$work" ]] && break
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.2
  done
  live=0
  if [[ -n "$work" && "$how" != EXIT ]]; then
    curl -fsS http://127.0.0.1:8791/api/v1/meta >/dev/null 2>&1 && live=1
    kill "-$how" "$pid"
  fi
  for _ in $(seq 1 150); do kill -0 "$pid" 2>/dev/null || break; sleep 0.1; done
  if kill -0 "$pid" 2>/dev/null; then kill -KILL "$pid"; fi
  wait "$pid"; rc=$?
  left="$( [[ -n "$work" ]] && refs "$work" ) $( [[ -n "$group" ]] && in_group "$group" )"
  left="${left// /}"
  ok=1 why=""
  [[ -z "$work" || -z "$group" ]] && { ok=0; why="never reached the hold point"; }
  [[ "$how" != EXIT && $live -ne 1 ]] && { ok=0; why="$why; server was not live before the signal"; }
  [[ -n "$left" ]] && { ok=0; why="$why; processes survived: $left"; }
  [[ -n "$work" && -e "$work" ]] && { ok=0; why="$why; work directory remains"; }
  getent passwd odys-t-intruder >/dev/null && { ok=0; why="$why; intruder account remains"; }
  getent group odys-t-stray >/dev/null && { ok=0; why="$why; stray group remains"; }
  grep -q "^CLEANUP: no disposable process left" "$log" || { ok=0; why="$why; cleanup did not confirm"; }
  name="isolation-test ended by $how (exit $rc): held server's process group empty; no disposable process, work directory or account left"
  if (( ok )); then
    pass=$((pass + 1)); results+=("{\"check\":\"$name\",\"result\":\"PASS\"}"); echo "PASS  $name"
  else
    fail=$((fail + 1)); results+=("{\"check\":\"$name\",\"result\":\"FAIL\"}"); echo "FAIL  $name:$why"; tail -5 "$log" | sed 's/^/      /'
    for p in $left; do kill -KILL "$p" 2>/dev/null; done
  fi
done

# a disposable name that already exists is refused, and left alone
name="pre-existing account named like a disposable one: refused and left in place"
if getent group odys-t-stray >/dev/null || getent passwd odys-t-stray >/dev/null; then
  fail=$((fail + 1)); results+=("{\"check\":\"$name\",\"result\":\"FAIL\"}"); echo "FAIL  $name: odys-t-stray already exists before this case"
else
  groupadd --system odys-t-stray
  "$here/scripts/isolation-test.sh" >"$scratch/collision.log" 2>&1; rc=$?
  if [[ $rc -ne 0 ]] && grep -q "^REFUSED: disposable account name collision: odys-t-stray" "$scratch/collision.log" && getent group odys-t-stray >/dev/null; then
    pass=$((pass + 1)); results+=("{\"check\":\"$name\",\"result\":\"PASS\"}"); echo "PASS  $name"
  else
    fail=$((fail + 1)); results+=("{\"check\":\"$name\",\"result\":\"FAIL\"}"); echo "FAIL  $name (exit $rc)"; tail -3 "$scratch/collision.log" | sed 's/^/      /'
  fi
  groupdel odys-t-stray
fi

if [[ -n "${ODYS_VERIFY_OUT:-}" ]]; then
  (IFS=,; echo "{\"schema\":\"odys.isolation-cleanup-test.v1\",\"pass\":$pass,\"fail\":$fail,\"checks\":[${results[*]}]}") >"$ODYS_VERIFY_OUT/ISOLATION-CLEANUP.json"
fi
echo "isolation-cleanup-test: $pass passed, $fail failed"
(( fail == 0 ))
