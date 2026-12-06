#!/usr/bin/env bash
# Adversarial test of scripts/dev.sh runtime state (H-3), with disposable
# accounts: a victim (odys-t-dev) who runs dev.sh without root, and an
# intruder (odys-t-devx) who shares a world-writable sticky directory with
# it, like /tmp.
#
# 1. Reproduction: the previous dev.sh (from f18d0ec), whose state defaulted
#    to ${TMPDIR:-/tmp}/odys-dev, is exploitable from such a directory: a
#    planted binary runs as the victim on `token`, a planted pid file makes
#    `down` kill an unrelated victim process, and a planted log symlink makes
#    `up` truncate a victim file. Each must be reproduced, or the test fails
#    (a reproduction that stops working means the test proves nothing).
# 2. The same hostile states, and others (symlinked state, loose modes,
#    writable ancestors, foreign or special entries, loose key), are refused
#    by the current dev.sh before anything runs, is signalled or written;
#    nothing is repaired.
# 3. The legitimate path works without root: default private state, up,
#    token and evaluator sign-in, down, and a second up/down.
#
# usage: scripts/dev-state-test.sh   (root; writes $ODYS_VERIFY_OUT/DEV-STATE.json if set)
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repo="$(cd "$here/../.." && pwd)"
skip() { echo "SKIPPED: $1"; exit 3; }
[[ "$(id -u)" == 0 ]] || skip "dev-state-test needs root (it creates disposable accounts)"
command -v setpriv >/dev/null || skip "setpriv not available"
[[ -f "$here/web/dist/index.html" ]] || { echo "web/dist missing: build the web application first"; exit 1; }

victim=odys-t-dev intruder=odys-t-devx
for n in "$victim" "$intruder"; do
  if getent passwd "$n" >/dev/null || getent group "$n" >/dev/null; then
    echo "REFUSED: disposable account name collision: $n already exists on this host; this test never adopts or deletes an existing account"
    exit 1
  fi
done
made_victim=0 made_intruder=0

# shellcheck source=lib/privdir.sh
PRIVDIR_REPO="$(cd "$here/../.." && pwd -P)" . "$here/scripts/lib/privdir.sh"
work=""
private_dir work odys-devstate || exit 1
chmod 0755 "$work"
priv="$work/.priv"
mkdir -m 0700 "$priv"
: >"$priv/pgids"
self_pg="$(ps -o pgid= -p $$ | tr -d ' ')"
tracked() { setsid "$@" & local p=$!; echo "$p" >>"$priv/pgids"; wait "$p"; }
tracked_bg() { setsid "$@" </dev/null >/dev/null 2>&1 & local p=$!; echo "$p" >>"$priv/pgids"; } # detached stdio: a background process must not hold a caller's pipe
in_groups() {
  local f st pg
  for f in /proc/[0-9]*/stat; do
    st="$(cat "$f" 2>/dev/null)" || continue
    pg="$(awk '{print $3}' <<<"${st##*) }")"
    grep -qx -- "$pg" "$priv/pgids" 2>/dev/null && { f="${f#/proc/}"; echo "${f%/stat}"; }
  done
}
cleaned=0
cleanup() {
  local rc=$? g left
  (( cleaned )) && return
  cleaned=1
  trap '' INT TERM HUP
  local groups; groups="$(sort -u "$priv/pgids" 2>/dev/null)"
  for sig in TERM KILL; do
    for g in $groups; do
      [[ "$g" =~ ^[0-9]+$ && "$g" -gt 1 && "$g" != "$self_pg" ]] && kill -s "$sig" -- "-$g" 2>/dev/null
    done
    for _ in $(seq 1 50); do [[ -z "$(in_groups)" ]] && break; sleep 0.1; done
  done
  left="$(in_groups)"
  (( made_victim )) && { userdel "$victim" 2>/dev/null; getent group "$victim" >/dev/null && groupdel "$victim" 2>/dev/null; }
  (( made_intruder )) && { userdel "$intruder" 2>/dev/null; getent group "$intruder" >/dev/null && groupdel "$intruder" 2>/dev/null; }
  safe_rm "$work" || echo "CLEANUP: work directory not removed (see above)"
  [[ -z "$left" ]] || { echo "CLEANUP FAILED: processes survived: $left"; exit 1; }
  echo "CLEANUP: no disposable process, account or directory left"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

pass=0 fail=0 results=()
check() { # name, then a command whose success means the assertion holds
  local name="$1"; shift
  if "$@" >"$work/last.log" 2>&1; then
    pass=$((pass + 1)); results+=("{\"check\":\"$name\",\"result\":\"PASS\"}"); echo "PASS  $name"
  else
    fail=$((fail + 1)); results+=("{\"check\":\"$name\",\"result\":\"FAIL\"}"); echo "FAIL  $name"; sed 's/^/      /' "$work/last.log" | tail -12
  fi
}

# --- accounts, homes, shared sticky directory -------------------------------
for n in "$victim" "$intruder"; do
  useradd --system --user-group --no-create-home --home-dir "$work/home-$n" --shell /usr/sbin/nologin "$n" || exit 1
  [[ "$n" == "$victim" ]] && made_victim=1 || made_intruder=1
  install -d -m 0700 -o "$n" -g "$n" "$work/home-$n"
done
vhome="$work/home-$victim"
install -d -m 1777 "$work/shared" # like /tmp: root-owned, world-writable, sticky
install -d -m 0700 -o "$victim" -g "$victim" "$work/marks" # written only by what runs as the victim; no other local user can forge a mark (review F7)
echo "WORKDIR $work"

# --- toolchain for the non-root victim: offline module proxy, prebuilt web ---
(cd "$here" && GOMODCACHE="$work/gomod" GOFLAGS=-mod=mod GOSUMDB=off \
  GOPROXY="file://$(go env GOMODCACHE)/cache/download,$(go env GOPROXY)" go mod download) || { echo "module download failed"; exit 1; }
chmod -R a+rX "$work/gomod"
go_bin="$(dirname "$(command -v go)")"
venv=(HOME="$vhome" PATH="$go_bin:/usr/local/bin:/usr/bin:/bin" GOPROXY="file://$work/gomod/cache/download" GOSUMDB=off
  GOTOOLCHAIN=local GOFLAGS='-modcacherw -buildvcs=false' ODYS_REBUILD_WEB=0 ODYS_BRAIN_ADDR=127.0.0.1:8781 ODYS_EVAL_ADDR=127.0.0.2:8782)
# as USER CMD...: run as a disposable account, as a tracked process-group leader
as() { local u="$1"; shift; tracked setpriv --reuid "$u" --regid "$u" --init-groups --no-new-privs --reset-env -- env "${venv[@]}" "$@"; }
as_bg() { local u="$1"; shift; tracked_bg setpriv --reuid "$u" --regid "$u" --init-groups --no-new-privs --reset-env -- env "${venv[@]}" "$@"; }

# the previous dev.sh runs from a copy of the tree at the same commit, so its
# go build, generator and web build resolve as they did (the private C13
# catalogue it names is not in the repository: its evaluator starts without it)
old="$work/old"
mkdir -p "$old"
git -C "$repo" archive HEAD apps/odys-mission-control | tar -x -C "$old" || exit 1
git -C "$repo" show f18d0ecf089bbd366db442f91e9e6668ab804500:apps/odys-mission-control/scripts/dev.sh >"$old/apps/odys-mission-control/scripts/dev.sh"
cp -a "$here/web/dist" "$old/apps/odys-mission-control/web/dist"
chmod -R a+rX "$old"
old_dev="$old/apps/odys-mission-control/scripts/dev.sh" new_dev="$here/scripts/dev.sh"
chmod 0755 "$old_dev"

# alive: the process exists and is not a zombie (a killed child of this shell
# stays a zombie until reaped, and kill -0 still succeeds on it)
alive() { local st; st="$(ps -o stat= -p "$1" 2>/dev/null)" && [[ -n "$st" && "$st" != Z* ]]; }
dead() { [[ -n "$1" ]] && ! alive "$1"; }
# hostile_state DIR: an intruder-owned, world-writable state in the shared directory
hostile_state() { as "$intruder" sh -c "umask 0; mkdir -m 0777 '$1' '$1/bin'"; }
# victim_pid: an unrelated long-running victim process (its pid on stdout)
victim_pid() {
  local before p; before="$(pgrep -u "$victim" -x sleep | sort)"
  as_bg "$victim" sleep 600
  for _ in $(seq 1 100); do
    p="$(comm -13 <(echo "$before") <(pgrep -u "$victim" -x sleep | sort) | head -1)"
    [[ -n "$p" ]] && { echo "$p"; return 0; }
    sleep 0.1
  done
  echo "victim_pid: the unrelated victim process did not start" >&2; return 1
}

# --- 1. reproduction with the previous dev.sh --------------------------------
# R1 planted binary: `token` executes $state/bin/odys-eval-server as is
hostile_state "$work/shared/r1"
as "$intruder" sh -c "printf '#!/bin/sh\nid -u > $work/marks/r1-old\n' > '$work/shared/r1/bin/odys-eval-server'; chmod 0777 '$work/shared/r1/bin/odys-eval-server'"
as "$victim" "ODYS_STATE=$work/shared/r1" "$old_dev" token >"$work/r1-old.log" 2>&1
check "reproduced (previous dev.sh): a binary planted in shared state runs as the victim on token" \
  test "$(cat "$work/marks/r1-old" 2>/dev/null)" == "$(id -u "$victim")"

# R2 planted pid file: `down` signals whatever it names
hostile_state "$work/shared/r2"
p="$(victim_pid)"
as "$intruder" sh -c "echo $p > '$work/shared/r2/brain.pid'"
as "$victim" "ODYS_STATE=$work/shared/r2" "$old_dev" down >"$work/r2-old.log" 2>&1
sleep 0.3
check "reproduced (previous dev.sh): a planted pid file makes down kill an unrelated victim process" dead "$p"

# R3 planted log symlink: `up` truncates the file it points to
echo precious >"$vhome/precious"; chown "$victim:$victim" "$vhome/precious"
hostile_state "$work/shared/r3"
as "$intruder" ln -s "$vhome/precious" "$work/shared/r3/brain.log"
(cd "$old/apps/odys-mission-control" && as "$victim" "ODYS_STATE=$work/shared/r3" "$old_dev" up >"$work/r3-old.log" 2>&1)
as "$victim" "ODYS_STATE=$work/shared/r3" "$old_dev" down >/dev/null 2>&1
check "reproduced (previous dev.sh): a planted log symlink makes up truncate a victim file" \
  bash -c "[[ \"\$(cat '$vhome/precious')\" != precious ]]"

# --- 2. the current dev.sh refuses before acting ------------------------------
# attempt STATE CMD: run the current dev.sh as the victim; sets $out and $rc
attempt() { out="$(as "$victim" "ODYS_STATE=$1" "$new_dev" "$2" 2>&1)"; rc=$?; }
# refused NAME REASON: the last attempt failed and named REASON
refused() {
  local name="$1" why="$2"
  check "$name" bash -c "[[ $rc -ne 0 ]] && grep -qF -- $(printf '%q' "$why") <<<$(printf '%q' "$out") || { echo 'exit $rc'; echo $(printf '%q' "$out"); false; }"
}

# the same three hostile states
hostile_state "$work/shared/n1"
as "$intruder" sh -c "printf '#!/bin/sh\nid -u > $work/marks/n1\n' > '$work/shared/n1/bin/odys-eval-server'; chmod 0777 '$work/shared/n1/bin/odys-eval-server'"
attempt "$work/shared/n1" token
refused "fixed: token on the planted-binary state is refused" "owned by another user"
check "fixed: the planted binary never ran" test ! -e "$work/marks/n1"
hostile_state "$work/shared/n2"
p="$(victim_pid)"
as "$intruder" sh -c "echo $p > '$work/shared/n2/brain.pid'"
attempt "$work/shared/n2" down
refused "fixed: down on the planted-pid state is refused" "owned by another user"
check "fixed: the unrelated victim process survives" alive "$p"
echo precious >"$vhome/precious"; chown "$victim:$victim" "$vhome/precious"
hostile_state "$work/shared/n3"
as "$intruder" ln -s "$vhome/precious" "$work/shared/n3/brain.log"
attempt "$work/shared/n3" up
refused "fixed: up on the planted-symlink state is refused" "owned by another user"
check "fixed: the victim file is intact and nothing was started" bash -c "[[ \"\$(cat '$vhome/precious')\" == precious ]] && ! curl -sf -o /dev/null http://127.0.0.1:8781/api/v1/meta"
st="$(as "$victim" TMPDIR="$work/shared" "$new_dev" state 2>&1)"
check "fixed: TMPDIR no longer chooses the state; the default is private under HOME" test "$st" == "$vhome/.local/state/odys-dev"

# further hostile states, owned by the victim or planted by root
vstate() { as "$victim" sh -c "mkdir -p -m 0700 '$(dirname "$1")' && mkdir -m 0700 '$1'"; }
as "$victim" mkdir -m 0755 "$vhome/loose"
attempt "$vhome/loose" state
refused "refused: own state with mode 755" "it must be 700"
check "the refused 755 state is not repaired" test "$(stat -c %a "$vhome/loose")" == 755
vstate "$vhome/s/valid"; as "$victim" ln -s "$vhome/s/valid" "$vhome/s/link"
attempt "$vhome/s/link" state
refused "refused: a symlinked state" "not a real directory"
install -d -m 0777 "$work/open"; vstate "$work/open/st"
attempt "$work/open/st" state
refused "refused: an ancestor writable by others without the sticky bit" "writable by group or others"
vstate "$vhome/s/sym"; ln -s "$vhome/precious" "$vhome/s/sym/brain.log"
attempt "$vhome/s/sym" up
refused "refused: a symlink planted inside the state" "a symlink inside the state"
check "the symlink target is intact" test "$(cat "$vhome/precious")" == precious
vstate "$vhome/s/bin"; install -d -m 0700 -o "$victim" -g "$victim" "$vhome/s/bin/bin"
printf '#!/bin/sh\nid -u > %s/marks/root-bin\n' "$work" >"$vhome/s/bin/bin/odys-eval-server"; chmod 0755 "$vhome/s/bin/bin/odys-eval-server"
as "$victim" sh -c "umask 077; : > '$vhome/s/bin/eval.key'"
attempt "$vhome/s/bin" token
refused "refused: a foreign-owned binary inside the state" "owned by another user"
check "the planted binary did not run" test ! -e "$work/marks/root-bin"
vstate "$vhome/s/key"; as "$victim" sh -c "umask 022; : > '$vhome/s/key/eval.key'"
attempt "$vhome/s/key" token
refused "refused: a session key readable by others" "readable by you only"
vstate "$vhome/s/data"; as "$victim" sh -c "mkdir -m 0700 '$vhome/s/data/data' && umask 0 && : > '$vhome/s/data/data/x.json'"
attempt "$vhome/s/data" up
refused "refused: a group- or other-writable file" "writable by group or others"
vstate "$vhome/s/fifo"; as "$victim" mkfifo -m 0600 "$vhome/s/fifo/brain.log"
attempt "$vhome/s/fifo" up
refused "refused: a special file inside the state" "a special file"
vstate "$vhome/s/pid"; p="$(victim_pid)"; as "$victim" sh -c "umask 077; echo $p > '$vhome/s/pid/brain.pid'"
attempt "$vhome/s/pid" down
refused "refused: down with a pid file naming an unrelated live process" "is not this state's odys-brain-server"
check "the unrelated process survives" alive "$p"
check "its pid file is left in place" test -f "$vhome/s/pid/brain.pid"
vstate "$vhome/s/stale"; as "$victim" sh -c "umask 077; echo 4194303 > '$vhome/s/stale/brain.pid'"
attempt "$vhome/s/stale" down
check "a stale pid file (no such process) is removed by down" bash -c "[[ $rc == 0 && ! -e $vhome/s/stale/brain.pid ]]"

# --- 3. the legitimate path, without root --------------------------------------
dflt="$vhome/.local/state/odys-dev"
as "$victim" "$new_dev" up >"$work/up1.log" 2>&1; rc=$?
check "legitimate: up as a non-root user with the default private state" bash -c "[[ $rc == 0 ]] && curl -sf -o /dev/null http://127.0.0.1:8781/api/v1/meta && curl -sf -o /dev/null http://127.0.0.2:8782/api/v1/meta || { cat $work/up1.log; false; }"
check "legitimate: state 700, key 600, logs and pid files 600, binaries in a 700 directory" bash -c "
  [[ \$(stat -c %a $dflt) == 700 && \$(stat -c %a $dflt/eval.key) == 600 && \$(stat -c %a $dflt/brain.log) == 600 &&
     \$(stat -c %a $dflt/eval.pid) == 600 && \$(stat -c %a $dflt/bin) == 700 && \$(stat -c %U $dflt) == $victim ]]"
check "legitimate: the Brain server serves the bundle labelled synthetic" bash -c "curl -s http://127.0.0.1:8781/api/v1/meta | grep -q '\"synthetic\":true'"
tok="$(as "$victim" "$new_dev" token 2>/dev/null)"
code="$(curl -s -o /dev/null -w '%{http_code}' -c "$work/jar" -H 'Origin: http://127.0.0.2:8782' -H 'Content-Type: application/json' \
  --data "{\"token\":\"$tok\"}" http://127.0.0.2:8782/api/v1/auth/session)"
cat_code="$(curl -s -o /dev/null -w '%{http_code}' -b "$work/jar" http://127.0.0.2:8782/api/v1/evaluator/catalogue)"
unset tok; rm -f "$work/jar"
check "legitimate: a dev.sh token signs in to the evaluator (sign-in $code, evaluator route $cat_code)" bash -c "[[ $code == 204 && $cat_code == 200 ]]"
as "$victim" "$new_dev" down >"$work/down1.log" 2>&1; rc=$?
sleep 0.3
check "legitimate: down stops both servers" bash -c "[[ $rc == 0 ]] && ! curl -sf -o /dev/null http://127.0.0.1:8781/api/v1/meta && ! curl -sf -o /dev/null http://127.0.0.2:8782/api/v1/meta"
as "$victim" "$new_dev" up >"$work/up2.log" 2>&1 && as "$victim" "$new_dev" down >"$work/down2.log" 2>&1; rc=$?
check "legitimate: a second up and down reuse the private state" bash -c "[[ $rc == 0 ]] && ! curl -sf -o /dev/null http://127.0.0.1:8781/api/v1/meta"

if [[ -n "${ODYS_VERIFY_OUT:-}" ]]; then
  (IFS=,; echo "{\"schema\":\"odys.dev-state-test.v1\",\"pass\":$pass,\"fail\":$fail,\"checks\":[${results[*]}]}") >"$ODYS_VERIFY_OUT/DEV-STATE.json"
fi
echo "dev-state-test: $pass passed, $fail failed"
(( fail == 0 ))
