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
start=$(date +%s)
( sleep 2; touch "$T/A" ) &
bash "$D/hold-run.sh" bash "$T/job.sh" 2>"$T/err"; rc=$?
end=$(date +%s)
gc=$(cat "$T/grandchild" 2>/dev/null)
sleep 1
if [ $rc -eq 8 ] && ! kill -0 "$gc" 2>/dev/null && [ $((end-start)) -le 8 ]; then ok "run: abort on hold (rc 8, grandchild dead, $((end-start)) s)"
else bad "run: abort rc=$rc grandchild_alive=$(kill -0 "$gc" 2>/dev/null && echo yes || echo no) t=$((end-start))"; kill -9 "$gc" 2>/dev/null; fi
b1=$(cat "$T/beat"); sleep 1; b2=$(cat "$T/beat"); [ "$b1" = "$b2" ] && ok "run: no computation after abort" || bad "run: still beating"
exit $fail
