#!/usr/bin/env bash
# OS-level isolation test (real uid separation, run as root in a disposable
# container). Every bundle used here is a LABELLED SYNTHETIC TEST FIXTURE:
#   A  the synthetic test bundle (SYNTHETIC_TEST)
#   B  the same bundle with only its descriptor relabelled SEALED_EXPORT and
#      created_by "TEST FIXTURE, NOT EVIDENCE: ...". B can never validate as
#      an export; it exists to prove that the SEALED_EXPORT enforcement runs
#      (and passes or refuses) BEFORE any bundle content is read.
#
# Asserts, as odys-brain:
#   - open/stat/readdir of evaluator/** fail with EACCES; the key is unreadable
#   - Brain server on A with --require-os-isolation starts and serves /meta
#   - Brain server on B WITHOUT any flag passes isolation, then refuses B as
#     an invalid bundle (enforcement ran; the fixture was never accepted)
#   - after loosening permissions, both A (flag) and B (no flag) are refused
#     by the isolation self-test
# as root: the Brain server on B is refused (root bypasses permissions)
# as odys-eval: custody of B passes before validation; loosened, refused.
#
# usage: scripts/isolation-test.sh            (writes $ODYS_VERIFY_OUT/ISOLATION.json if set)
#
# Processes and cleanup (G4 closure). Every command run under a test uid,
# and every server, is started by `setsid`, which execs setpriv, which execs
# the program: each is the leader of its own process group, and that group
# id is recorded. On EXIT, INT, TERM and HUP, cleanup sends TERM, then
# KILL, to every recorded group (never to its own), reaps its direct
# children, and checks that no process is left in a recorded group or
# references this run's unique work directory; otherwise the run fails.
# The disposable account and group names must not exist beforehand: a
# collision is refused, and cleanup removes only what this run created.
# ODYS_ISOLATION_HOLD=1|exit (scripts/isolation-cleanup-test.sh only) starts
# one server and blocks, or exits, so each way of ending can be tested.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# Not being able to run is never a pass: a skip always exits 3, which
# verify.sh reports as SKIP and turns into an INCOMPLETE (non-zero) gate.
skip() { echo "SKIPPED: $1"; exit 3; }
[[ "$(id -u)" == 0 ]] || skip "isolation-test needs root to switch uids"
command -v setpriv >/dev/null || skip "setpriv not available"

intruder=odys-t-intruder # disposable account
stray=odys-t-stray       # disposable unrelated group
for n in "$intruder" "$stray"; do
  if getent passwd "$n" >/dev/null || getent group "$n" >/dev/null; then
    echo "REFUSED: disposable account name collision: $n already exists on this host; this test never adopts or deletes an existing account"
    exit 1
  fi
done
made_intruder=0 made_stray=0

# The work directory is private to this run (scripts/lib/privdir.sh); the
# bookkeeping the cleanup relies on (process groups, the last log) lives in
# a root-only subdirectory, so a loosened fixture directory never exposes it.
# shellcheck source=lib/privdir.sh
PRIVDIR_REPO="$(cd "$here/../.." && pwd -P)" . "$here/scripts/lib/privdir.sh"
work=""
private_dir work odys-isolation || exit 1
chmod 0755 "$work"
priv="$work/.priv"
mkdir -m 0700 "$priv"
: >"$priv/pgids"
echo "WORKDIR $work"
pids=()
self_pg="$(ps -o pgid= -p $$ | tr -d ' ')"

# tracked runs a program as the leader of a new process group (setsid
# execs it in the forked child, so the child's pid is the group id),
# records the group, and waits for it.
tracked() { setsid "$@" & local p=$!; echo "$p" >>"$priv/pgids"; wait "$p"; }
# tracked_bg is tracked in the background; it returns at once.
tracked_bg() { setsid "$@" & local p=$!; echo "$p" >>"$priv/pgids"; pids+=("$p"); }
leader() { [[ "$(ps -o pgid= -p "$1" 2>/dev/null | tr -d ' ')" == "$1" ]]; }

# in_groups lists the processes in a recorded group; ours, those whose argv
# references this run's work directory.
in_groups() {
  local f st pg
  for f in /proc/[0-9]*/stat; do
    st="$(cat "$f" 2>/dev/null)" || continue
    pg="$(awk '{print $3}' <<<"${st##*) }")"
    grep -qx -- "$pg" "$priv/pgids" 2>/dev/null && { f="${f#/proc/}"; echo "${f%/stat}"; }
  done
}
ours() {
  local f pid
  for f in /proc/[0-9]*/cmdline; do
    pid="${f#/proc/}"; pid="${pid%/cmdline}"
    [[ "$pid" == "$$" ]] && continue
    tr '\0' ' ' <"$f" 2>/dev/null | grep -qF -- "$work/" && echo "$pid"
  done
}
cleaned=0
cleanup() {
  local rc=$? g p left
  (( cleaned )) && return
  cleaned=1
  trap '' INT TERM HUP
  local groups; groups="$(sort -u "$priv/pgids" 2>/dev/null)"
  for sig in TERM KILL; do
    for g in $groups; do
      # never the script's own group, init or a non-number
      [[ "$g" =~ ^[0-9]+$ && "$g" -gt 1 && "$g" != "$self_pg" ]] && kill -s "$sig" -- "-$g" 2>/dev/null
    done
    for p in $(ours); do kill -s "$sig" "$p" 2>/dev/null; done
    for _ in $(seq 1 50); do [[ -z "$(in_groups)$(ours)" ]] && break; sleep 0.1; done
  done
  for p in "${pids[@]}"; do wait "$p" 2>/dev/null; done
  left="$(in_groups) $(ours)"; left="${left// /}"
  (( made_intruder )) && { userdel "$intruder" 2>/dev/null; getent group "$intruder" >/dev/null && groupdel "$intruder" 2>/dev/null; }
  (( made_stray )) && groupdel "$stray" 2>/dev/null
  [[ -n "${realuid:-}" && -d "${realuid:-}" ]] && { safe_rm "$realuid" || echo "CLEANUP: $realuid not removed (see above)"; }
  safe_rm "$work" || echo "CLEANUP: work directory not removed (see above)"
  if [[ -n "$left" ]]; then echo "CLEANUP FAILED: processes survived: $(in_groups 2>/dev/null) $left"; exit 1; fi
  echo "CLEANUP: no disposable process left (recorded process groups: $(echo $groups | wc -w))"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

pass=0 fail=0 results=()
check() { # name, then a command whose success means the assertion holds
  local name="$1"; shift
  if "$@" >"$priv/last.log" 2>&1; then
    pass=$((pass + 1)); results+=("{\"check\":\"$name\",\"result\":\"PASS\"}"); echo "PASS  $name"
  else
    fail=$((fail + 1)); results+=("{\"check\":\"$name\",\"result\":\"FAIL\"}"); echo "FAIL  $name"; sed 's/^/      /' "$priv/last.log" | tail -8
  fi
}

(cd "$here" && go build -o "$work/bin/" ./cmd/odys-brain-server ./cmd/odys-eval-server ./cmd/odys-approve ./testsrc/gen) || { echo "build failed"; exit 1; }
chmod -R 0755 "$work/bin"
"$work/bin/gen" "$work/gen" >/dev/null || { echo "gen failed"; exit 1; }
cp -a "$work/gen/synthetic-v1" "$work/A"
cp -a "$work/gen/synthetic-v1" "$work/B"
python3 - "$work/B/BUNDLE.json" <<'EOF'
import json, sys
p = sys.argv[1]
d = json.load(open(p))
d["bundle_kind"], d["synthetic"] = "SEALED_EXPORT", False
d["created_by"] = "TEST FIXTURE, NOT EVIDENCE: " + d["created_by"]
open(p, "w").write(json.dumps(d, indent=1) + "\n")
EOF
"$work/bin/odys-eval-server" new-key --key-file "$work/key" >/dev/null
# TEST trust anchor (public key only; the TEST signing key is discarded):
# B carries no approval, so the evaluator server must still refuse it.
mkdir -m 0755 "$work/trust"
"$work/bin/odys-approve" keygen --operator "TEST FIXTURE" --purpose TEST --key-out "$work/test-signing-key.json" \
  --anchor-out "$work/trust/anchor.json" >/dev/null && rm -f "$work/test-signing-key.json"
pin="$(sha256sum "$work/trust/anchor.json" | cut -d' ' -f1)" # the operator's pinned anchor identity
"$here/scripts/isolate-bundle.sh" "$work/A" "$work/key" >/dev/null
"$here/scripts/isolate-bundle.sh" "$work/B" >/dev/null

as() { local user="$1"; shift; tracked setpriv --reuid "$user" --regid "$user" --init-groups --no-new-privs --reset-env -- "$@"; }
as_bg() { local user="$1"; shift; tracked_bg setpriv --reuid "$user" --regid "$user" --init-groups --no-new-privs --reset-env -- "$@"; }
# run with an explicit supplementary group list instead of the account's own
as_groups() { local user="$1" groups="$2"; shift 2; tracked setpriv --reuid "$user" --regid "$user" --groups "$groups" --no-new-privs --reset-env -- "$@"; }
denied() { local out; out="$(as odys-brain "$@" 2>&1)"; [[ $? -ne 0 && "$out" == *"Permission denied"* ]]; }

check "brain uid: readdir evaluator/ denied" denied ls "$work/A/evaluator"
check "brain uid: stat evaluator/SHA256SUMS denied" denied stat "$work/A/evaluator/SHA256SUMS"
check "brain uid: open evaluator/SHA256SUMS denied" denied cat "$work/A/evaluator/SHA256SUMS"
check "brain uid: session key unreadable" denied cat "$work/key"
check "brain uid: brain/ partition readable" as odys-brain cat "$work/A/brain/SHA256SUMS"
check "eval uid: evaluator/ readable" as odys-eval cat "$work/A/evaluator/SHA256SUMS"

if [[ "${ODYS_ISOLATION_HOLD:-}" != "" ]]; then
  # test hook: one live disposable server, then block (interruptible) or exit
  as_bg odys-brain "$work/bin/odys-brain-server" --bundle "$work/A" --addr 127.0.0.1:8791 --allow-synthetic --require-os-isolation >"$work/hold.log" 2>&1
  for _ in $(seq 1 100); do curl -fsS http://127.0.0.1:8791/api/v1/meta >/dev/null 2>&1 && break; sleep 0.1; done
  leader "${pids[-1]}" || { echo "hold server is not its own process-group leader"; exit 1; }
  echo "HOLD $work ${pids[-1]}"
  [[ "$ODYS_ISOLATION_HOLD" == exit ]] && exit 0
  while :; do sleep 1 & wait $!; done
fi

serves() { # bundle dir, port, extra flags...
  local b="$1" port="$2"; shift 2
  as_bg odys-brain "$work/bin/odys-brain-server" --bundle "$b" --addr "127.0.0.1:$port" "$@" >"$work/srv-$port.log" 2>&1
  local pid="${pids[-1]}"
  leader "$pid" || { echo "server $pid is not its own process-group leader"; return 1; }
  for _ in $(seq 1 50); do
    if curl -fsS "http://127.0.0.1:$port/api/v1/meta" >/dev/null 2>&1; then kill "$pid"; return 0; fi
    kill -0 "$pid" 2>/dev/null || { cat "$work/srv-$port.log"; return 1; }
    sleep 0.1
  done
  kill "$pid"; return 1
}
# spawn runs a test command: a helper (which launches through tracked) or a
# program, launched through tracked
spawn() { if declare -F "$1" >/dev/null; then "$@"; else tracked "$@"; fi; }
refused_by() { # pattern, then command; must exit non-zero with stderr matching
  local pat="$1"; shift; local out
  out="$(spawn "$@" 2>&1)"; local rc=$?
  echo "$out"
  [[ $rc -ne 0 && "$out" == *"$pat"* ]]
}
# passed isolation/custody and was then refused by bundle validation
not_isolation() {
  local out; out="$(spawn "$@" 2>&1)"; local rc=$?; echo "$out"
  [[ $rc -ne 0 && "$out" != *"isolation"* && "$out" != *"custody"* ]] && grep -Eq 'brainplane|evalplane|bundle: ' <<<"$out"
}
# Both servers (H-1 R-3/R-4): passed isolation or custody, then refused
# because a SEALED_EXPORT bundle is served only under a verified deployment
# release; the evaluator server also refuses a CLI-selected approval anchor
# in release mode (the anchor is pinned by the deployment).
release_refused() {
  local out; out="$(spawn "$@" 2>&1)"; local rc=$?; echo "$out"
  [[ $rc -ne 0 && "$out" != *"isolation"* && "$out" != *"custody"* &&
     "$out" == *"a SEALED_EXPORT bundle requires a verified deployment release: --deployment"* ]]
}
anchor_flag_refused() {
  local out; out="$(spawn "$@" 2>&1)"; local rc=$?; echo "$out"
  [[ $rc -ne 0 && "$out" != *"isolation"* && "$out" != *"custody"* &&
     "$out" == *"the approval anchor is pinned by the deployment"* ]]
}

check "brain uid: server on A (--require-os-isolation) starts and serves" serves "$work/A" 8791 --allow-synthetic --require-os-isolation
check "brain uid: SEALED_EXPORT fixture B passes isolation, then is refused without a verified deployment release" \
  release_refused as odys-brain "$work/bin/odys-brain-server" --bundle "$work/B" --addr 127.0.0.1:8792
check "root: SEALED_EXPORT fixture B refused by the isolation self-test" \
  refused_by "isolation self-test failed" "$work/bin/odys-brain-server" --bundle "$work/B" --addr 127.0.0.1:8793
check "eval uid: SEALED_EXPORT fixture B passes custody, then is refused without a verified deployment release" \
  release_refused as odys-eval "$work/bin/odys-eval-server" serve --bundle "$work/B" --key-file "$work/key" --addr 127.0.0.1:8798
check "eval uid: SEALED_EXPORT fixture B with a CLI-selected trust anchor refused (the anchor is pinned by the deployment)" \
  anchor_flag_refused as odys-eval "$work/bin/odys-eval-server" serve --bundle "$work/B" --key-file "$work/key" --trust-anchor "$work/trust/anchor.json" --trust-anchor-sha256 "$pin" --addr 127.0.0.1:8794

# ---- complete trust model (G3.2): each case breaks one condition of the
# isolated SEALED_EXPORT fixture B, asserts refusal, then re-isolates B.
reiso() { "$here/scripts/isolate-bundle.sh" "$work/B" >/dev/null; chown odys-eval:odys-eval "$work/key"; chmod 0400 "$work/key"; chmod 0755 "$work"; }
eval_b() { as odys-eval "$work/bin/odys-eval-server" serve --bundle "$work/B" --key-file "$work/key" --trust-anchor "$work/trust/anchor.json" --trust-anchor-sha256 "$pin" --addr 127.0.0.1:8799; }
eval_b_plain() { as odys-eval "$work/bin/odys-eval-server" serve --bundle "$work/B" --key-file "$work/key" --addr 127.0.0.1:8799; }
brain_b() { as odys-brain "$work/bin/odys-brain-server" --bundle "$work/B" --addr 127.0.0.1:8800 "$@"; }
eval_b_policy() { as odys-eval "$work/bin/odys-eval-server" serve --bundle "$work/B" --key-file "$work/key" --trust-anchor "$work/trust/anchor.json" --trust-anchor-sha256 "$pin" --addr 127.0.0.1:8808 --isolation-policy "$1"; }
groupadd --system "$stray" && made_stray=1

check "brain uid: --assert-unreadable on the session key passes, then B is refused without a verified deployment release" \
  release_refused brain_b --assert-unreadable "$work/key"
check "brain uid: --assert-unreadable on a readable file refused" \
  refused_by "readable by the Brain server" brain_b --assert-unreadable "$work/B/brain/SHA256SUMS"
check "brain process holding the evaluator group refused" \
  refused_by "evaluator group" as_groups odys-brain odys-brainread,odys-eval "$work/bin/odys-brain-server" --bundle "$work/B" --addr 127.0.0.1:8801
check "eval process without the Brain read group refused" \
  refused_by "lacks group" as_groups odys-eval odys-eval "$work/bin/odys-eval-server" serve --bundle "$work/B" --key-file "$work/key" --trust-anchor "$work/trust/anchor.json" --trust-anchor-sha256 "$pin" --addr 127.0.0.1:8802
check "eval server as the Brain account refused" \
  refused_by "custody" as odys-brain "$work/bin/odys-eval-server" serve --bundle "$work/B" --key-file "$work/key" --trust-anchor "$work/trust/anchor.json" --trust-anchor-sha256 "$pin" --addr 127.0.0.1:8803

# kernel credentials, not names: capabilities and stray groups fail closed
as_caps() { local user="$1"; shift; tracked setpriv --reuid "$user" --regid "$user" --init-groups --inh-caps +dac_read_search --ambient-caps +dac_read_search --reset-env -- "$@"; }
check "brain process holding ambient CAP_DAC_READ_SEARCH refused" \
  refused_by "capabilities" as_caps odys-brain "$work/bin/odys-brain-server" --bundle "$work/B" --addr 127.0.0.1:8804
check "eval process holding ambient CAP_DAC_READ_SEARCH refused" \
  refused_by "capabilities" as_caps odys-eval "$work/bin/odys-eval-server" serve --bundle "$work/B" --key-file "$work/key" --trust-anchor "$work/trust/anchor.json" --trust-anchor-sha256 "$pin" --addr 127.0.0.1:8805
check "brain process holding an unrelated supplementary group refused" \
  refused_by "does not allow" as_groups odys-brain odys-brainread,$stray "$work/bin/odys-brain-server" --bundle "$work/B" --addr 127.0.0.1:8806
check "eval process holding an unrelated supplementary group refused" \
  refused_by "does not allow" as_groups odys-eval odys-eval,odys-brainread,$stray "$work/bin/odys-eval-server" serve --bundle "$work/B" --key-file "$work/key" --trust-anchor "$work/trust/anchor.json" --trust-anchor-sha256 "$pin" --addr 127.0.0.1:8807
# numeric policy: the explicit numbers govern, names are not trusted
numeric="owner=0,brain-uid=$(id -u odys-brain),eval-uid=$(id -u odys-eval),brainread-gid=$(getent group odys-brainread | cut -d: -f3),eval-gid=$(getent group odys-eval | cut -d: -f3)"
check "explicit numeric policy matching the accounts: passes, then B is refused without a verified deployment release" \
  release_refused brain_b --isolation-policy "$numeric"
check "numeric policy naming another Brain uid refused" \
  refused_by "not $(( $(id -u odys-brain) + 7000 ))" brain_b --isolation-policy "${numeric/brain-uid=$(id -u odys-brain)/brain-uid=$(( $(id -u odys-brain) + 7000 ))}"
check "numeric policy naming another trusted owner refused" \
  refused_by "trusted owner" eval_b_policy "${numeric/owner=0/owner=$(( $(id -u odys-eval) + 7000 ))}"

useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin --user-group "$intruder" && made_intruder=1
usermod --append --groups odys-eval "$intruder"
check "intruder account in the evaluator group: eval server refused" refused_by "not an authorized principal" eval_b
check "intruder account in the evaluator group: brain server refused" refused_by "not an authorized principal" brain_b
userdel "$intruder"; getent group "$intruder" >/dev/null && groupdel "$intruder"; made_intruder=0

chown odys-brain "$work/B/evaluator/SHA256SUMS"
check "evaluator file owned by an untrusted account refused" refused_by "trusted owner" eval_b; reiso
chgrp odys-brainread "$work/B/evaluator/SHA256SUMS"
check "evaluator file in the Brain read group refused" refused_by "has group" eval_b; reiso
chmod g+w "$work/B/evaluator/SHA256SUMS"
check "group-writable evaluator file refused" refused_by "group write" eval_b; reiso
# a loosened (world-writable, non-sticky) parent for the two rows below, under a
# traversable but unlistable root 0711 directory with a random name, so no other
# local user can find it during the window (review F7)
mkdir -m 0711 "$work/lb"
loose="$(mktemp -d "$work/lb/l.XXXXXX")" && chmod 0777 "$loose" && cp -a "$work/B" "$loose/B"
eval_loose() { as odys-eval "$work/bin/odys-eval-server" serve --bundle "$loose/B" --key-file "$work/key" --addr 127.0.0.1:8799; }
brain_loose() { as odys-brain "$work/bin/odys-brain-server" --bundle "$loose/B" --addr 127.0.0.1:8800; }
check "world-writable bundle parent: eval server refused" refused_by "writable by group or others" eval_loose
check "world-writable bundle parent: brain server refused" refused_by "writable by group or others" brain_loose
chmod 0700 "$loose"
chown root:root "$work/key"
check "session key not owned by the evaluator account refused" refused_by "not owned" eval_b; reiso
chmod 0440 "$work/key"
check "session key readable by its group refused" refused_by "group or others" eval_b; reiso
check "re-isolated fixture B passes custody again, then is refused without a verified deployment release" release_refused eval_b_plain

chmod -R o+rX "$work/A/evaluator" "$work/B/evaluator"
check "loosened: brain server on A (--require-os-isolation) refused" \
  refused_by "isolation self-test failed" as odys-brain "$work/bin/odys-brain-server" --bundle "$work/A" --allow-synthetic --require-os-isolation --addr 127.0.0.1:8795
check "loosened: brain server on SEALED_EXPORT fixture B (no flag) refused" \
  refused_by "isolation self-test failed" as odys-brain "$work/bin/odys-brain-server" --bundle "$work/B" --addr 127.0.0.1:8796
check "loosened: eval server on SEALED_EXPORT fixture B refused by custody" \
  refused_by "custody" as odys-eval "$work/bin/odys-eval-server" serve --bundle "$work/B" --key-file "$work/key" --trust-anchor "$work/trust/anchor.json" --trust-anchor-sha256 "$pin" --addr 127.0.0.1:8797

# isolate-bundle.sh never adopts an existing account whose groups are not the
# expected ones (T-4): with odys-brain briefly in an unrelated group, it
# refuses and changes nothing
usermod -aG "$stray" odys-brain
check "isolate-bundle refuses to adopt an account with unexpected groups" \
  refused_by "refusing to adopt the existing account odys-brain" "$here/scripts/isolate-bundle.sh" "$work/B"
gpasswd -d odys-brain "$stray" >/dev/null
check "isolate-bundle accepts the account once its groups are the expected ones again" "$here/scripts/isolate-bundle.sh" "$work/B"

# ---- isolate-bundle validates its key argument before touching the bundle (F-3)
# A fresh, not yet isolated copy C: every refused key leaves its ownership
# as it was (root, no odys group), and a valid key is isolated with it.
cp -a "$work/gen/synthetic-v1" "$work/C"
ln -s "$work/key" "$work/key-link"
mkdir -m 0777 "$work/shared" && cp "$work/key" "$work/shared/key" && chmod 0600 "$work/shared/key"
cp "$work/key" "$work/C/evaluator/key" && chmod 0600 "$work/C/evaluator/key"
c_unchanged() { [[ "$(stat -c %G "$work/C/evaluator")" != odys-eval && "$(stat -c %G "$work/C/brain")" != odys-brainread && "$(stat -c %U "$work/key-link" 2>/dev/null)" == root ]]; }
check "isolate-bundle refuses a symlinked key before any ownership change" refused_by "a symbolic link" "$here/scripts/isolate-bundle.sh" "$work/C" "$work/key-link"
check "isolate-bundle refuses a missing key before any ownership change" refused_by "not an existing regular file" "$here/scripts/isolate-bundle.sh" "$work/C" "$work/no-such-key"
check "isolate-bundle refuses a key inside the bundle" refused_by "inside the bundle" "$here/scripts/isolate-bundle.sh" "$work/C" "$work/C/evaluator/key"
check "isolate-bundle refuses a key under a directory writable by others" refused_by "writable by group or others" "$here/scripts/isolate-bundle.sh" "$work/C" "$work/shared/key"
check "isolate-bundle refuses a relative key path" refused_by "not an absolute path" "$here/scripts/isolate-bundle.sh" "$work/C" "key"
check "every refused key left the bundle's ownership unchanged" c_unchanged
rm -f "$work/C/evaluator/key"
"$work/bin/odys-eval-server" new-key --key-file "$work/key2" >/dev/null
c_isolated() { [[ "$(stat -c %G "$work/C/evaluator")" == odys-eval && "$(stat -c '%U %G %a' "$work/key2")" == "odys-eval odys-eval 400" ]]; }
check "isolate-bundle with a valid key isolates the bundle and the key" "$here/scripts/isolate-bundle.sh" "$work/C" "$work/key2"
check "  the bundle and the key carry the isolated ownership" c_isolated

# ---- session continuity witness under real identities (CC-CP8-1) ----------
# The evaluator account owns its revocation store (a 0700 directory of its
# own). The continuity witness lives in a SEPARATE root-owned directory the
# evaluator can read and never write (root:odys-eval, mode 2750; the setgid
# bit gives the files root writes the odys-eval group, mode 0640), which is
# what checkWitness requires. A witness placed beneath the evaluator-owned
# directory fails that custody check and the restart cutoff applies.
install -d -m 0700 -o odys-eval -g odys-eval "$work/state"
install -d -m 2750 -o root -g odys-eval "$work/witness"
wport=8820 wpid="" wn=0
eval_start() { # extra flags; starts the evaluator as odys-eval and waits for it
  wn=$((wn + 1))
  as_bg odys-eval "$work/bin/odys-eval-server" serve --bundle "$work/A" --key-file "$work/key" --allow-synthetic --addr "127.0.0.2:$wport" \
    --revocation-file "$work/state/revocations" "$@" >"$work/witness-run-$wn.log" 2>&1
  wpid="${pids[-1]}"
  for _ in $(seq 1 100); do
    curl -fsS "http://127.0.0.2:$wport/api/v1/meta" >/dev/null 2>&1 && return 0
    kill -0 "$wpid" 2>/dev/null || { cat "$work/witness-run-$wn.log"; return 1; }
    sleep 0.1
  done
  cat "$work/witness-run-$wn.log"; return 1
}
eval_stop() { # SIGTERM: the server shuts down and closes its store cleanly
  kill -TERM "$wpid" 2>/dev/null
  for _ in $(seq 1 100); do kill -0 "$wpid" 2>/dev/null || { wait "$wpid" 2>/dev/null; return 0; }; sleep 0.1; done
  return 1
}
wtok="" wjar="$priv/witness-cookies"
# a token must be minted after the server start it is used under: every start revokes earlier tokens
w_mint() { wtok="$(as odys-eval "$work/bin/odys-eval-server" mint-session --key-file "$work/key" --ttl 1h)" && [[ -n "$wtok" ]]; }
w_signin() {
  local code; code="$(curl -s -o /dev/null -w '%{http_code}' -c "$wjar" -H 'Content-Type: application/json' -H "Origin: http://127.0.0.2:$wport" --data "{\"token\":\"$wtok\"}" "http://127.0.0.2:$wport/api/v1/auth/session")"
  echo "sign-in: $code"; [[ "$code" == 204 ]]
}
w_status() { curl -s -o /dev/null -w '%{http_code}' -b "$wjar" "http://127.0.0.2:$wport/api/v1/evaluator/cases"; }
w_authed() { local code; code="$(w_status)"; echo "evaluator route with the cookie: $code"; [[ "$code" == 200 ]]; }
w_cutoff() { local code; code="$(w_status)"; echo "evaluator route with the cookie: $code"; [[ "$code" == 401 ]]; }
wit="$work/witness/session-witness.json"
w_witness_shape() { [[ "$(stat -c '%U %G %a' "$wit")" == "root odys-eval 640" && "$(stat -c '%U %G %a' "$work/witness")" == "root odys-eval 2750" ]]; }
w_continuity() { eval_start --session-witness "$wit" && w_authed; local rc=$?; eval_stop || rc=1; return $rc; }
w_eval_owned() {
  eval_start --session-witness "$work/state/witness-eval-owned.json" && w_cutoff && grep -q "witness" "$work/witness-run-$wn.log"; local rc=$?
  eval_stop || rc=1; return $rc
}
w_no_witness() {
  # a fresh session signed in during one run, then a restart without any witness: the restart cutoff ends it
  eval_start && w_mint && w_signin && w_authed && eval_stop && eval_start && w_cutoff; local rc=$?
  eval_stop || rc=1; return $rc
}
if eval_start --reset-sessions; then
  w_signed_in() { w_mint && w_signin && w_authed; }
  check "witness: as odys-eval with its own store, sign-in is 204 and the session is valid (200)" w_signed_in
  check "witness: clean stop (SIGTERM) of the evaluator" eval_stop
  check "witness: root writes the witness of the evaluator-owned store into the root-owned directory" "$work/bin/odys-eval-server" witness --revocation-file "$work/state/revocations" --out "$wit"
  check "witness: the witness is root:odys-eval 0640 in a root:odys-eval 2750 directory (never evaluator-writable)" w_witness_shape
  check "witness: restarted under the root-owned witness, the session continues (200)" w_continuity
  # the witness is now stale (the store gained a start and a clean stop); root rewrites it, and a copy is placed
  # beneath the evaluator-owned directory: that copy fails custody and the restart cutoff applies
  install -m 0640 -o odys-eval -g odys-eval "$wit" "$work/state/witness-eval-owned.json"
  check "witness: a witness beneath the evaluator-owned directory is refused; the restart cutoff signs the session out (401)" w_eval_owned
  check "witness: a restart without a witness signs every earlier session out (401)" w_no_witness
else
  check "witness: evaluator (odys-eval) starts with its own store" false
fi

# ---- Real-uid TEST-authority exercise (review R-6) -------------------------
# Root prepares, under a root-owned directory below /var/lib (trustconfig
# custody allows no sticky ancestor), a sealed-shaped TEST FIXTURE bundle, a
# web build, a session key and TEST trust directories for each scenario, with
# the tagged generator test (TEST keys in memory only). Then:
#   (a) the PRODUCTION server binaries, as the disposable accounts, refuse the
#       TEST authority outright (test_authority): no server binary ever
#       accepts TEST authority, under real uids and real custody;
#   (b) the tagged test binaries (the only place the TEST policy exists), as
#       the disposable accounts with the real identity, isolation and custody
#       checks, serve the fixture under trust-serve and refuse a validly signed
#       release installed under the pinned name, a rollback pin, a revoked key
#       and a tampered brain chunk.
realuid="$(mktemp -d /var/lib/odys-realuid.XXXXXX)" || { echo "mktemp /var/lib failed"; exit 1; }
privdir_own "$realuid"
chmod 0755 "$realuid"
realuid_cleanup() { safe_rm "$realuid" || echo "CLEANUP: $realuid not removed (see above)"; }
(cd "$here" && go test -c -tags odys_testpolicy -o "$work/bin/evalserve.test" ./internal/evalserve &&
  go test -c -tags odys_testpolicy -o "$work/bin/brainserve.test" ./internal/brainserve) || { echo "test binaries failed to build"; realuid_cleanup; exit 1; }
chmod 0755 "$work/bin/evalserve.test" "$work/bin/brainserve.test"
install -d -m 0700 -o odys-brain "$work/tmp-brain"
install -d -m 0700 -o odys-eval "$work/tmp-eval"
if ! (cd "$here" && ODYS_REALUID_OUT="$realuid" TMPDIR="$priv" "$work/bin/evalserve.test" -test.run '^TestRealUIDGenerate$' >"$priv/realuid-gen.log" 2>&1); then
  echo "FAIL  real uid: fixture generator"; cat "$priv/realuid-gen.log" | tail -20; fail=$((fail + 1)); results+=("{\"check\":\"real uid: fixture generator\",\"result\":\"FAIL\"}")
else
  chown odys-eval:odys-eval "$realuid/key"; chmod 0600 "$realuid/key"
  "$here/scripts/isolate-bundle.sh" "$realuid/bundle" >/dev/null
  "$here/scripts/isolate-bundle.sh" "$realuid/bundle-tampered" >/dev/null
  rb="$realuid/bundle" rw="$realuid/web" rk="$realuid/key"
  check "real uid: PRODUCTION brain server refuses TEST authority under a verified-shaped deployment" \
    refused_by test_authority as odys-brain "$work/bin/odys-brain-server" --bundle "$rb" --web-dir "$rw" --deployment "$realuid/trust-serve" --addr 127.0.0.1:8811
  check "real uid: PRODUCTION eval server refuses TEST authority under a verified-shaped deployment" \
    refused_by test_authority as odys-eval "$work/bin/odys-eval-server" serve --bundle "$rb" --web-dir "$rw" --deployment "$realuid/trust-serve" --key-file "$rk" --addr 127.0.0.2:8812
  realuid_test() { # role expect trust bundle
    local role="$1" expect="$2" trust="$3" b="$4" user="odys-$1" out
    out="$(as "$user" env ODYS_REALUID_TRUST="$trust" ODYS_REALUID_BUNDLE="$b" ODYS_REALUID_WEB="$rw" ODYS_REALUID_KEY="$rk" ODYS_REALUID_EXPECT="$expect" \
      TMPDIR="$work/tmp-$role" HOME="$work/tmp-$role" "$work/bin/${role}serve.test" -test.run '^TestRealUID$' -test.v 2>&1)"; local rc=$?
    echo "$out"
    [[ $rc -eq 0 && "$out" == *"--- PASS: TestRealUID"* && "$out" != *"SKIP"* ]]
  }
  for role in brain eval; do
    check "real uid ($role account, TEST policy test binary): serves under trust-serve" realuid_test "$role" serve "$realuid/trust-serve" "$rb"
    check "real uid ($role account): validly signed release under the pinned name refused" realuid_test "$role" release_pin "$realuid/trust-unpinned" "$rb"
    check "real uid ($role account): rollback pin refused" realuid_test "$role" rollback "$realuid/trust-rollback" "$rb"
    check "real uid ($role account): revoked key refused" realuid_test "$role" revoked "$realuid/trust-revoked" "$rb"
    check "real uid ($role account): tampered brain chunk refused at open" realuid_test "$role" integrity "$realuid/trust-serve" "$realuid/bundle-tampered"
  done
fi
realuid_cleanup

if [[ -n "${ODYS_VERIFY_OUT:-}" ]]; then
  (IFS=,; echo "{\"schema\":\"odys.isolation-test.v1\",\"fixtures\":\"SYNTHETIC TEST FIXTURES ONLY\",\"pass\":$pass,\"fail\":$fail,\"checks\":[${results[*]}]}") >"$ODYS_VERIFY_OUT/ISOLATION.json"
fi
echo "isolation-test: $pass passed, $fail failed"
(( fail == 0 ))
