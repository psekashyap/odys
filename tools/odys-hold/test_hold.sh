#!/usr/bin/env bash
# Self-test of the hold protocol on scratch hold paths (never the real ones).
set -u
D=$(cd "$(dirname "$0")" && pwd)
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
export HOLD_FILES="$T/A:$T/B" HOLD_POLL_S=1 HOLD_GRACE_S=2
fail=0
ok() { echo "ok   $1"; }
bad() { echo "FAIL $1"; fail=1; }

# hold-check: none, only A, only B (the old `ls A B && break` form missed these), both.
bash "$D/hold-check.sh" >/dev/null && ok "check: no hold -> 0" || bad "check: no hold"
touch "$T/A"; bash "$D/hold-check.sh" >/dev/null; [ $? -eq 9 ] && ok "check: only A -> 9" || bad "check: only A"
rm "$T/A"; touch "$T/B"; bash "$D/hold-check.sh" >/dev/null; [ $? -eq 9 ] && ok "check: only B -> 9" || bad "check: only B"
touch "$T/A"; bash "$D/hold-check.sh" >/dev/null; [ $? -eq 9 ] && ok "check: both -> 9" || bad "check: both"
rm -f "$T/A" "$T/B"

# hold-run passes the exit code through.
bash "$D/hold-run.sh" bash -c 'exit 3' 2>/dev/null; [ $? -eq 3 ] && ok "run: rc passthrough" || bad "run: rc passthrough"

# hold-run refuses to start under a hold and never runs the command.
touch "$T/B"
bash "$D/hold-run.sh" bash -c "touch $T/ran" 2>/dev/null; rc=$?
[ $rc -eq 9 ] && [ ! -e "$T/ran" ] && ok "run: refuses under hold (rc 9, command not run)" || bad "run: refuse rc=$rc"
rm -f "$T/B"

# hold-run aborts a running job, including a grandchild that ignores TERM, within poll + grace.
cat > "$T/job.sh" <<EOF
#!/usr/bin/env bash
( trap '' TERM; while true; do date +%s > "$T/beat"; sleep 0.2; done ) &
echo \$! > "$T/grandchild"
wait
EOF
# A killed process that its parent has not reaped yet is a zombie: `kill -0` still succeeds for it. Where PID 1 does not
# reap orphans (a container without an init), a zombie would read as "still alive". It computes nothing: it is dead.
alive() {
  kill -0 "$1" 2>/dev/null || return 1
  case "$(ps -o stat= -p "$1" 2>/dev/null)" in Z*) return 1 ;; esac
  return 0
}
start=$(date +%s)
( sleep 2; touch "$T/A" ) &
bash "$D/hold-run.sh" bash "$T/job.sh" 2>"$T/err"; rc=$?
end=$(date +%s)
gc=$(cat "$T/grandchild" 2>/dev/null)
sleep 1
# the bound: the hold appears after 2 s, one poll (1 s), the grace (2 s), plus scheduling slack on a loaded host
if [ $rc -eq 8 ] && ! alive "$gc" && [ $((end-start)) -le 12 ]; then ok "run: abort on hold (rc 8, grandchild dead, $((end-start)) s)"
else bad "run: abort rc=$rc grandchild_alive=$(alive "$gc" && echo yes || echo no) t=$((end-start))"; kill -9 "$gc" 2>/dev/null; fi
b1=$(cat "$T/beat"); sleep 1; b2=$(cat "$T/beat"); [ "$b1" = "$b2" ] && ok "run: no computation after abort" || bad "run: still beating"
# lock_run.py: the flock(1) stand-in passes the exit status through, excludes a second holder, and never creates a lock file.
PYT=${ODYS_PYTHON:-python3}
: > "$T/lock"
"$PYT" -I -B "$D/lock_run.py" "$T/lock" bash -c 'exit 5'; [ $? -eq 5 ] && ok "lock_run: rc passthrough" || bad "lock_run: rc passthrough"
"$PYT" -I -B "$D/lock_run.py" "$T/lock" bash -c "echo in > $T/order; sleep 2; echo out >> $T/order" &
sleep 0.7
"$PYT" -I -B "$D/lock_run.py" "$T/lock" bash -c "echo second >> $T/order"
wait
[ "$(tr '\n' ' ' < "$T/order")" = "in out second " ] && ok "lock_run: the second holder waits" || bad "lock_run: order $(tr '\n' ' ' < "$T/order")"
"$PYT" -I -B "$D/lock_run.py" "$T/absent-lock" true 2>/dev/null; [ $? -eq 64 ] && [ ! -e "$T/absent-lock" ] && ok "lock_run: a missing lock file is refused, not created" || bad "lock_run: missing lock"
exit $fail
