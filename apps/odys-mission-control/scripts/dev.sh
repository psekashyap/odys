#!/usr/bin/env bash
# ODYS local launcher (loopback only). Never run this on the Day 9 factory VM.
#
#   scripts/dev.sh up     build, generate the LABELED SYNTHETIC bundles, start both servers
#   scripts/dev.sh down   stop both servers
#   scripts/dev.sh token  mint a fresh evaluator session token
#   scripts/dev.sh state  create (if needed) and validate the state directory, print its path
#
# ODYS_BUNDLE=<dir> serves another bundle (default: the generated
# synthetic-v1). Only a bundle whose BUNDLE.json is a well-formed
# SYNTHETIC_TEST descriptor is launched; anything else is refused.
#
# ODYS_RECORDS=<dir> (ODYS contract records), ODYS_REPLAY_INDEX="<index> ..."
# (replay indexes of sealed Factory BrainViews) and ODYS_EVAL_RECORDS=<dir>
# (decision evaluations, evaluator server only), ODYS_SCIENCE_RECORDS=<dir>
# (episode science Q1/Q2 records, evaluator server only) and ODYS_GOVERNANCE=<dir>
# (odys.governance.verdict.v1, both servers), ODYS_APPROVALS_DIR=<dir> (the one approvals root:
# listed by the Brain server, and approve/deny there for this session with a random token in
# $ODYS_STATE/brain-approval.token), ODYS_LIVE_OBSERVATIONS=<dir> (a live
# observer's output or a campaign's live root <post-seal dir>/live, Brain server only,
# read again while an episode runs), ODYS_LIVE_OPERATIONS=<dir> (governed
# operation records, `odys govern operations`; Brain server only, LIVE_NOT_VERIFIED,
# refused by the server in release mode) or ODYS_LIVE_GOVERNANCE=<dir> (a persistent
# governance state whose operations the Brain server projects again while asked),
# ODYS_CONNECTOR_STATE=<dir> (the connector Engine state: its verified journal),
# ODYS_SELF_TELEMETRY=<dir> (odys.self-telemetry.v1), ODYS_INCIDENT_REPORTS=<dir> (odys.incident-report.v1,
# <post-seal dir>/reports; Brain server only, refused by the server in release mode; a directory
# not written yet holds no reports) and ODYS_C13_CATALOGUE_DIR=<dir> (the private sealed
# C13 catalogue v0016 and its SHA256SUMS, evaluator server only; optional) are passed to the servers,
# which verify every record themselves (README.md, "ODYS records").
#
# All state (binaries, bundles, session key, logs, pids) lives in $ODYS_STATE,
# by default ${XDG_STATE_HOME:-$HOME/.local/state}/odys-dev: a private,
# user-owned directory, never a shared or predictable one, never under apps/.
# Before any binary runs, any key is read, any process is signalled or any
# file is written, validate_state proves it private (see below); anything
# else is refused, never repaired or adopted. No step needs root.
set -euo pipefail
umask 077
here="$(cd "$(dirname "$0")/.." && pwd)"
repo="$(cd "$here/../.." && pwd)"
if [[ -z "${ODYS_STATE:-}" ]]; then
  [[ "${HOME:-}" == /* ]] || { echo "dev.sh: HOME is not set to an absolute path; set ODYS_STATE" >&2; exit 2; }
  ODYS_STATE="${XDG_STATE_HOME:-$HOME/.local/state}/odys-dev"
fi
state="$ODYS_STATE"
# Distinct host identities (H-2): a browser sends a host-only cookie to every
# port of its host, so the evaluator, which sets the session cookie, gets a
# loopback address of its own; the Brain listener is unreachable under it.
# (On macOS, where 127.0.0.2 needs an alias, use ODYS_EVAL_ADDR='[::1]:8741'.)
brain_addr="${ODYS_BRAIN_ADDR:-127.0.0.1:8740}"
eval_addr="${ODYS_EVAL_ADDR:-127.0.0.2:8741}"
# compared by resolved address set, not by spelling (localhost, 127.1, an
# alias or a name resolving to the other loopback address all count)
resolved_hosts() { python3 -I - "$1" <<'PY'
import socket, sys
h = sys.argv[1].rsplit(":", 1)[0].strip("[]")
try:
    print(" ".join(sorted({a[4][0] for a in socket.getaddrinfo(h, None)})))
except OSError:
    print("unresolvable:" + h)
PY
}
if [[ "$(resolved_hosts "$brain_addr")" == "$(resolved_hosts "$eval_addr")" ]]; then
  echo "dev.sh: refusing ODYS_BRAIN_ADDR=$brain_addr and ODYS_EVAL_ADDR=$eval_addr: the Brain-safe and evaluator servers must not share a host (cookies ignore ports)" >&2
  exit 2
fi
bundle="${ODYS_BUNDLE:-$state/data/synthetic-v1}"

# validate_state proves $state private before it is used:
# - an absolute path outside the repository;
# - every ancestor (physical path) owned by root or the caller and not
#   writable by group or others, unless root-owned and sticky (like /tmp);
#   missing ancestors are created 0700 only inside a directory the caller owns;
# - the directory itself created 0700 if missing; otherwise it must already be
#   a real directory owned by the caller with no group or other access;
# - every entry below it: no symlink, no special file, owned by the caller,
#   not writable by group or others; the session key, pid files and logs not
#   readable by them either; pid files hold a number only.
# It never changes the mode or owner of anything that exists.
validate_state() {
  python3 -I - "$state" "$repo" <<'EOF'
import os, re, stat, sys

state, repo = sys.argv[1], sys.argv[2]
uid = os.geteuid()


def refuse(path, why):
    sys.exit(f"dev.sh: refusing {path}: {why}")


if not os.path.isabs(state):
    refuse(state, "ODYS_STATE must be an absolute path")
state = os.path.normpath(state)
real_repo = os.path.realpath(repo)


def inside(p, root):
    return p == root or p.startswith(root + os.sep)


def check_ancestor(p):
    st = os.lstat(p)
    if not stat.S_ISDIR(st.st_mode):
        refuse(p, "an ancestor of the state is not a directory")
    if st.st_uid not in (0, uid):
        refuse(p, "an ancestor of the state is owned by another user")
    if st.st_mode & 0o022 and not (st.st_uid == 0 and st.st_mode & stat.S_ISVTX):
        refuse(p, f"an ancestor of the state is writable by group or others (mode {stat.S_IMODE(st.st_mode):o}), so another "
                  f"user could replace the state. Nothing was changed. Either remove that access (chmod go-w {p}) or set "
                  f"ODYS_STATE to a new directory below directories that only you (or root) can write, such as a 700 "
                  f"directory of your own")


# the physical parent chain: resolve the nearest existing ancestor, check every
# component of its real path, then create what is missing below it
parent, missing = os.path.dirname(state), []
while not os.path.lexists(parent):
    missing.append(os.path.basename(parent))
    parent = os.path.dirname(parent)
real = os.path.realpath(parent)
if inside(real, real_repo) or inside(os.path.join(real, *reversed(missing), os.path.basename(state)), real_repo):
    refuse(state, "ODYS_STATE must be outside the repository")
path = os.sep
check_ancestor(path)
for part in filter(None, real.split(os.sep)):
    path = os.path.join(path, part)
    check_ancestor(path)
if missing:
    if os.lstat(real).st_uid != uid:
        refuse(real, "missing directories are only created inside a directory you own")
    for part in reversed(missing):
        real = os.path.join(real, part)
        os.mkdir(real, 0o700)
        check_ancestor(real)
state = os.path.join(real, os.path.basename(state))
if inside(state, real_repo):
    refuse(state, "ODYS_STATE must be outside the repository")

try:
    os.mkdir(state, 0o700)
except FileExistsError:
    pass
st = os.lstat(state)
if stat.S_ISLNK(st.st_mode) or not stat.S_ISDIR(st.st_mode):
    refuse(state, "the state is not a real directory (a symlink or a file)")
if st.st_uid != uid:
    refuse(state, "the state is owned by another user")
if st.st_mode & 0o077:
    refuse(state, f"the state has mode {stat.S_IMODE(st.st_mode):o}; it must be 700 (it is never repaired)")

secret = re.compile(r"^(eval\.key|[a-z]+\.pid|[a-z]+\.log)$")
for root, dirs, files in os.walk(state):
    for name in dirs + files:
        p = os.path.join(root, name)
        st = os.lstat(p)
        if stat.S_ISLNK(st.st_mode):
            refuse(p, "a symlink inside the state")
        if not (stat.S_ISDIR(st.st_mode) or stat.S_ISREG(st.st_mode)):
            refuse(p, "a special file inside the state")
        if st.st_uid != uid:
            refuse(p, "an entry owned by another user")
        if st.st_mode & 0o022:
            refuse(p, "an entry writable by group or others")
        if root == state and secret.match(name):
            if not stat.S_ISREG(st.st_mode) or st.st_mode & 0o077:
                refuse(p, "the session key, pid files and logs must be regular files readable by you only")
            if name.endswith(".pid"):
                with open(p, "rb") as f:
                    if not re.fullmatch(rb"[0-9]{1,10}\n?", f.read(16)):
                        refuse(p, "a pid file must hold a process id only")
print(state)
EOF
}

# validated state path (physical); every command needs it first
state="$(validate_state)" || exit 2

# bundle_kind prints the bundle_kind of <bundle>/BUNDLE.json when the
# descriptor is well formed: a regular file of at most 4 KiB holding exactly
# the odys.bundle.v1 fields, no duplicate key, a boolean synthetic flag that
# agrees with bundle_kind, and two partition seals. Anything else is refused.
# This only decides whether the launcher may pass --allow-synthetic; it
# authenticates nothing. Each server still verifies BUNDLE.json, both
# partition seals and the bundle kind itself, and refuses on any mismatch.
bundle_kind() {
  python3 -I - "$1/BUNDLE.json" <<'EOF'
import json, os, re, stat, sys

path = sys.argv[1]


def refuse(why):
    sys.exit(f"dev.sh: refusing {path}: {why}")


def unique(pairs):
    keys = [k for k, _ in pairs]
    if len(keys) != len(set(keys)):
        refuse("duplicate key")
    return dict(pairs)


try:
    st = os.lstat(path)
    if not stat.S_ISREG(st.st_mode):
        refuse("not a regular file")
    if st.st_size > 4096:
        refuse("larger than 4 KiB")
    with open(path, "rb") as f:
        d = json.loads(f.read().decode("utf-8"), object_pairs_hook=unique,
                       parse_constant=lambda c: refuse(f"non-JSON number {c}"))
except (OSError, UnicodeDecodeError, ValueError) as e:
    refuse(f"unreadable or malformed ({e})")
seal = re.compile(r"[0-9a-f]{64}")
if not isinstance(d, dict) or set(d) != {"schema", "bundle_kind", "synthetic", "created_by", "partitions"}:
    refuse("not exactly the odys.bundle.v1 fields")
if d["schema"] != "odys.bundle.v1":
    refuse("schema is not odys.bundle.v1")
if d["bundle_kind"] not in ("SYNTHETIC_TEST", "SEALED_EXPORT"):
    refuse("unknown bundle_kind")
if not isinstance(d["synthetic"], bool) or d["synthetic"] != (d["bundle_kind"] == "SYNTHETIC_TEST"):
    refuse("synthetic is not a boolean that agrees with bundle_kind")
if not isinstance(d["created_by"], str):
    refuse("created_by is not a string")
p = d["partitions"]
if not isinstance(p, dict) or set(p) != {"brain", "evaluator"} or \
        not all(isinstance(v, str) and seal.fullmatch(v) for v in p.values()):
    refuse("partition seals malformed")
print(d["bundle_kind"])
EOF
}

# ours tells whether pid is this state's running odys-<n>-server: 0 yes,
# 1 no such process (a stale pid file), 2 a live process that is not ours.
ours() {
  local n="$1" pid="$2" want exe owner
  want="$state/bin/odys-$n-server"
  kill -0 "$pid" 2>/dev/null || { [[ -d "/proc/$pid" ]] || ps -p "$pid" >/dev/null 2>&1 || return 1; }
  if [[ -d /proc/self ]]; then
    owner="$(stat -c %u "/proc/$pid" 2>/dev/null)" || return 1
    exe="$(readlink "/proc/$pid/exe" 2>/dev/null)" || return 2
    exe="${exe% (deleted)}"
  else
    read -r owner exe < <(ps -o uid= -o comm= -p "$pid" 2>/dev/null) || return 1
  fi
  [[ "$owner" == "$(id -u)" && "$exe" == "$want" ]] && return 0
  return 2
}

# stop signals only processes proven to be this state's servers; a stale pid
# file is removed; a pid naming any other live process is refused
stop() {
  local n pid rc refused=0
  for n in brain eval; do
    [[ -e "$state/$n.pid" ]] || continue
    pid="$(tr -d '\n' <"$state/$n.pid")"
    rc=0; ours "$n" "$pid" || rc=$?
    case "$rc" in
      0)
        kill "$pid" 2>/dev/null || true
        for _ in $(seq 1 50); do kill -0 "$pid" 2>/dev/null || break; sleep 0.1; done
        rm -f "$state/$n.pid" ;;
      1) rm -f "$state/$n.pid" ;;
      *)
        echo "dev.sh: refusing to signal pid $pid from $state/$n.pid: it is not this state's odys-$n-server (the file is left in place)" >&2
        refused=1 ;;
    esac
  done
  (( refused == 0 )) || exit 1
  rm -f "$state/brain-approval.token" # a session token dies with its server
}

up() {
  stop
  (cd "$here" && go build -trimpath -o "$state/bin/" ./cmd/odys-brain-server ./cmd/odys-eval-server)
  if [[ ! -d "$state/data/synthetic-v1" ]]; then
    (cd "$here" && go run ./testsrc/gen "$state/data")
  fi
  validate_state >/dev/null || exit 2 # what was just built and generated, before it runs
  [[ -e "$state/eval.key" ]] || "$state/bin/odys-eval-server" new-key --key-file "$state/eval.key"
  validate_state >/dev/null || exit 2
  if [[ ! -f "$here/web/dist/index.html" || "${ODYS_REBUILD_WEB:-1}" == 1 ]]; then
    (cd "$here/web" && npm run build --silent >/dev/null)
  fi
  # the descriptor, never the path name, decides --allow-synthetic; this
  # launcher serves labelled synthetic bundles only
  local kind synth=(--allow-synthetic)
  kind="$(bundle_kind "$bundle")" || { stop; exit 2; }
  if [[ "$kind" != SYNTHETIC_TEST ]]; then
    echo "dev.sh: $bundle is a $kind bundle; dev.sh serves labelled synthetic bundles only (sealed exports: docs/REPLAY-RUNBOOK.md)" >&2
    stop
    exit 2
  fi
  # optional ODYS contract records (both servers) and evaluator-only decision
  # evaluations; every record is verified by the servers themselves
  local odys=() evalrec=() ix
  [[ -z "${ODYS_RECORDS:-}" ]] || odys+=(--odys-records "$ODYS_RECORDS")
  [[ -z "${ODYS_GOVERNANCE:-}" ]] || odys+=(--governance "$ODYS_GOVERNANCE")
  for ix in ${ODYS_REPLAY_INDEX:-}; do odys+=(--replay-index "$ix"); done
  [[ -z "${ODYS_EVAL_RECORDS:-}" ]] || evalrec+=(--eval-records "$ODYS_EVAL_RECORDS")
  [[ -z "${ODYS_SCIENCE_RECORDS:-}" ]] || evalrec+=(--science-records "$ODYS_SCIENCE_RECORDS")
  # evaluator scorecards (<run>/<episode>/SCORECARD.json, evaluator-only): the post-seal verdict, the live block included
  [[ -z "${ODYS_SCORECARDS:-}" || -z "${ODYS_RECORDS:-}" ]] || evalrec+=(--scorecards "$ODYS_SCORECARDS")
  # the sealed C13 catalogue v0016 and its SHA256SUMS are private evaluator records, not in this repository: optional,
  # from the directory ODYS_C13_CATALOGUE_DIR names (as the evaluator tests); without it the catalogue route is refused
  local catalogue=()
  [[ -z "${ODYS_C13_CATALOGUE_DIR:-}" ]] || catalogue+=(--catalogue "$ODYS_C13_CATALOGUE_DIR/CATALOGUE-v0016.json"
    --catalogue-sums "$ODYS_C13_CATALOGUE_DIR/SHA256SUMS" --catalogue-repo-path c13-sealing/CATALOGUE-v0016.json)
  # odys-live-v1: a live observer's output or a campaign's live root, read again while an episode runs (Brain server
  # only; LIVE_NOT_VERIFIED; an executed decision is labelled LIVE only from the verified connector journal)
  local live=()
  [[ -z "${ODYS_LIVE_OBSERVATIONS:-}" ]] || live+=(--live-observations "$ODYS_LIVE_OBSERVATIONS")
  [[ -z "${ODYS_LIVE_OPERATIONS:-}" ]] || live+=(--live-operations "$ODYS_LIVE_OPERATIONS")
  [[ -z "${ODYS_LIVE_LANE:-}" ]] || live+=(--live-lane "$ODYS_LIVE_LANE")
  live+=(--remediation-policy "${ODYS_REMEDIATION_POLICY:-$repo/factory/policy/remediation-policy.json}")
  # the persistent live governance state of a cluster: its operations projected again (odys govern operations, as this
  # user, into $state/live-operations) while the route is asked
  [[ -z "${ODYS_LIVE_GOVERNANCE:-}" ]] ||
    live+=(--live-operations-state "$ODYS_LIVE_GOVERNANCE" --live-operations-producer "$repo/odys" --live-operations-work "$state/live-operations")
  # the connector Engine state of the cluster (its verified journal: the LIVE answers of /live-episode) and ODYS's own
  # telemetry of the post-seal output
  [[ -z "${ODYS_CONNECTOR_STATE:-}" ]] || live+=(--connector-state "$ODYS_CONNECTOR_STATE")
  [[ -z "${ODYS_SELF_TELEMETRY:-}" ]] || live+=(--self-telemetry "$ODYS_SELF_TELEMETRY")
  # odys.incident-report.v1 (Brain server only): a directory not written yet (the detached report step still running) is
  # left to the server's own reading of ODYS_INCIDENT_REPORTS, which serves it as no reports
  local reports=()
  [[ -z "${ODYS_INCIDENT_REPORTS:-}" || ! -d "$ODYS_INCIDENT_REPORTS" ]] || reports+=(--incident-reports "$ODYS_INCIDENT_REPORTS")
  # approve/deny in the UI for this session, with the approvals root (ODYS_APPROVALS_DIR): the brain server mints a random
  # token, writes it to $state/brain-approval.token (0600) and runs `odys approve|deny` as this user for each decision
  local decide=()
  [[ -z "${ODYS_APPROVALS_DIR:-}" ]] || decide+=(--approvals-writer "$repo/odys" --approval-token-file "$state/brain-approval.token")
  # security refusal counts (fixed reason code and minute only); judged by `odys status` and `odys security check`
  "$state/bin/odys-brain-server" --bundle "$bundle" --web-dir "$here/web/dist" --addr "$brain_addr" --peer-origin "http://$eval_addr" "${synth[@]}" "${odys[@]}" "${live[@]}" "${reports[@]}" "${decide[@]}" \
    --refusal-counts "$state/brain-REFUSALS.json" >"$state/brain.log" 2>&1 &
  echo $! >"$state/brain.pid"
  "$state/bin/odys-eval-server" serve --bundle "$bundle" --web-dir "$here/web/dist" --addr "$eval_addr" --key-file "$state/eval.key" --peer-origin "http://$brain_addr" "${synth[@]}" \
    "${catalogue[@]}" "${odys[@]}" "${evalrec[@]}" \
    --refusal-counts "$state/eval-REFUSALS.json" >"$state/eval.log" 2>&1 &
  echo $! >"$state/eval.pid"
  # ODYS_START_WAIT_S: how long to wait for both servers (verifying large
  # replay views before listening can take a while)
  for _ in $(seq 1 $(( ${ODYS_START_WAIT_S:-10} * 5 ))); do
    for n in brain eval; do
      if ! kill -0 "$(cat "$state/$n.pid")" 2>/dev/null; then
        echo "dev.sh: odys-$n-server exited; see $state/$n.log" >&2
        cat "$state/$n.log" >&2
        stop
        exit 1
      fi
    done
    if curl -sf "http://$brain_addr/api/v1/meta" >/dev/null && curl -sf "http://$eval_addr/api/v1/meta" >/dev/null; then
      echo "brain-safe : http://$brain_addr"
      echo "evaluator  : http://$eval_addr   (token: scripts/dev.sh token)"
      return 0
    fi
    sleep 0.2
  done
  echo "dev.sh: servers did not come up; see $state/*.log" >&2
  cat "$state"/*.log >&2 || true
  stop
  exit 1
}

case "${1:-up}" in
  up) up ;;
  down) stop ;;
  token)
    [[ -f "$state/eval.key" && -f "$state/bin/odys-eval-server" ]] || { echo "dev.sh: no session key yet; run scripts/dev.sh up first" >&2; exit 2; }
    "$state/bin/odys-eval-server" mint-session --key-file "$state/eval.key" --ttl "${ODYS_TTL:-2h}" ;;
  approve-token)
    # the Brain server's random approve/deny session token (0600, written when approve/deny is enabled): pasted at
    # "Unlock decisions" in a tab opened without the printed URL (an SSH tunnel to the same origin)
    [[ -s "$state/brain-approval.token" ]] || { echo "dev.sh: approve/deny is not enabled for this session (no $state/brain-approval.token)" >&2; exit 2; }
    tr -dc '0-9a-f' <"$state/brain-approval.token"; echo ;;
  state) echo "$state" ;;
  *) echo "usage: dev.sh up|down|token|approve-token|state" >&2; exit 2 ;;
esac
