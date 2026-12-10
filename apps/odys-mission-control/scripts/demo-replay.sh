#!/usr/bin/env bash
# ODYS Mission Control replay demonstration (loopback only, offline).
#
#   scripts/demo-replay.sh up <run-dir>   stage the verified-record inputs of an integrated run, start both servers
#   scripts/demo-replay.sh synthetic      the same views over the labelled SYNTHETIC revision-2 test records
#   scripts/demo-replay.sh token          mint an evaluator session token (paste it at the evaluator, default http://127.0.0.2:8741)
#   scripts/demo-replay.sh approve-token  print the Brain server's approve/deny session token (paste it at "Unlock decisions")
#   scripts/demo-replay.sh down           stop both servers
#   scripts/demo-replay.sh clean          stop both servers, keep a copy of their logs, remove the runtime state (key)
#   scripts/demo-replay.sh stage <run-dir> <out-dir>   staging only (no server)
#
# Staging splits a run directory by plane, by record schema (never by file name):
#   <out>/brain/<ep>/       ODYS contract records (odys.model.features.v1, odys.model.score.v1, odys.decision.v2,
#                           odys.investigation.trace.v1, odys.decision.sequence.v1) found under ep-*/brain, ep-*/models,
#                           or directly in ep-* (sequence.json and dNNN/ decision directories)
#   <out>/governance/<ep>/  odys.governance.verdict.v1 records found under ep-*/governance*
#   <out>/eval/             the odys.decision.evaluation.v1 projection ("mission_control") of each evaluation record under
#                           ep-*/eval and ep-*/eval-*: given to the evaluator server only
#   <out>/science/          episode science (Q1/Q2) step records: recorded/ from <run>/episode-science (or, for a run/
#                           directory, from its parent's episode-science), and requalified-<reason>/ from each
#                           <reason>/episode-science under ODYS_REQUALIFIED (the `odys evaluate science` output of this
#                           campaign): given to the evaluator server only
# Nothing else in the run directory is copied: evaluator files never reach the Brain-safe server's inputs. Each server
# then verifies every record itself (schema, contract rules, seal, hash binding to a REPLAY BrainView listed by the
# replay index) and refuses what does not verify.
# The incident reports (odys.incident-report.v1, written by the detached report step of `odys run` and `odys replay` from
# Brain-safe inputs only) are read in place from the post-seal directory's reports/ (for a run/ directory, its parent's
# reports/), or from the directory ODYS_INCIDENT_REPORTS names: given to the Brain server only, which verifies each one and
# binds it to its decision. A report step still running when the servers start shows on the next `up`.
# The live remediation loop (`odys ui` sets these; dev.sh passes them to the Brain server only, which verifies every
# record and reads them again while an episode runs): ODYS_LIVE_OBSERVATIONS (the campaign's live root, <post-seal
# dir>/live), ODYS_LIVE_GOVERNANCE (the cluster's persistent governance state, projected by `odys govern operations`),
# ODYS_CONNECTOR_STATE (the cluster's connector state: its verified journal), ODYS_SELF_TELEMETRY and
# ODYS_APPROVALS_DIR (the one approvals root, below).
#
# The servers still need a labelled SYNTHETIC_TEST bundle to start (dev.sh generates it): the World, Brain, AI
# Observability and Evaluator perspectives show that labelled fixture, the ODYS Replay perspective (key 5) shows the
# verified records only. See README.md, "Serving ODYS records".
#
# Environment: ODYS_DEMO_HOME (default ~/odys-work/c-mission-control), ODYS_REPLAY_INDEX (default
# ~/odys-evidence/v1/brain/BRAIN-INDEX.json), ODYS_DEMO_PLANES (default "brain models @root": the ep-* sub-directories
# staged for the Brain plane; @root is ep-* itself with its dNNN/ directories), ODYS_INCIDENT_REPORTS (default: the
# reports/ of the post-seal directory; for `synthetic`, the labelled test fixture), ODYS_HEAVY_LOCK (default ~/odys-work/.heavy.lock, held while building and starting).
set -euo pipefail
umask 077
here="$(cd "$(dirname "$0")/.." && pwd)"
home="${ODYS_DEMO_HOME:-$HOME/odys-work/c-mission-control}"
lock="${ODYS_HEAVY_LOCK:-$HOME/odys-work/.heavy.lock}"
# dev.sh refuses a state directory below a group- or world-writable ancestor, so the default runtime state (binaries,
# the evaluator session key, logs, pids) lives directly in $HOME; staging and logs copies go to $home
export ODYS_STATE="${ODYS_STATE:-$HOME/.odys-mc-demo-state}"
export ODYS_START_WAIT_S="${ODYS_START_WAIT_S:-300}"

stage() {
  local run="$1" out="$2"
  [[ -d "$run" ]] || { echo "demo-replay.sh: $run is not a directory" >&2; exit 2; }
  python3 -I - "$run" "$out" "${ODYS_DEMO_PLANES:-brain models @root}" <<'PY'
import hashlib, json, os, re, shutil, sys

run, out, planes = sys.argv[1], sys.argv[2], sys.argv[3].split()
CONTRACTS = {'odys.model.features.v1', 'odys.model.score.v1', 'odys.decision.v2', 'odys.investigation.trace.v1',
             'odys.decision.sequence.v1'}
EP = re.compile(r'^(ep-[0-9a-f]{20}|d9fx-[0-9a-f]{16}(-[a-z0-9]{1,16})?)$')
if os.path.lexists(out):
    marker = os.path.join(out, '.odys-demo-stage')
    if not os.path.isfile(marker):
        sys.exit('demo-replay.sh: refusing to replace %s: not a staging directory made by this script' % out)
    shutil.rmtree(out)
os.makedirs(out, mode=0o700)
open(os.path.join(out, '.odys-demo-stage'), 'w').close()


def records(root):
    for d, dirs, files in os.walk(root):
        dirs[:] = sorted(x for x in dirs if not x.startswith('.'))
        for f in sorted(files):
            if f.endswith('.json') and not f.startswith('.'):
                p = os.path.join(d, f)
                if os.path.islink(p) or not os.path.isfile(p) or os.path.getsize(p) > 32 << 20:
                    continue
                try:
                    with open(p, 'rb') as fh:
                        yield p, fh.read()
                except OSError:
                    continue


def schema(raw):
    try:
        v = json.loads(raw)
    except ValueError:
        return None, None
    return (v.get('schema') if isinstance(v, dict) else None), v


n = {'brain': 0, 'governance': 0, 'eval': 0, 'same': 0}
staged = set()  # seal (else sha256) of every staged Brain-plane record: a copy of the same record (models/samples) is staged once
for ep in sorted(os.listdir(run)):
    base = os.path.join(run, ep)
    if not EP.match(ep) or not os.path.isdir(base):
        continue
    for plane in planes:
        if plane == '@root':
            # records written directly in ep-*: sequence.json and the dNNN/ decision directories
            roots = [(p, raw) for p, raw in records(base) if os.path.dirname(p) == base or
                     re.match(r'^d[0-9]{3}$', os.path.basename(os.path.dirname(p))) and os.path.dirname(os.path.dirname(p)) == base]
        else:
            roots = list(records(os.path.join(base, plane)))
        for p, raw in roots:
            s, v = schema(raw)
            if s in CONTRACTS:
                seal = (v.get('seal') or {}).get('content_sha256') if isinstance(v.get('seal'), dict) else None
                h = seal if isinstance(seal, str) else hashlib.sha256(raw).hexdigest()
                if h in staged:
                    n['same'] += 1
                    continue
                staged.add(h)
                rel = os.path.relpath(p, base).replace(os.sep, '__')
                dst = os.path.join(out, 'brain', ep, rel)
                os.makedirs(os.path.dirname(dst), mode=0o700, exist_ok=True)
                with open(dst, 'wb') as fh:
                    fh.write(raw)
                n['brain'] += 1
    gov = [(g, p, raw) for g in sorted(os.listdir(base)) if g.startswith('governance') for p, raw in records(os.path.join(base, g))]
    for g, p, raw in gov:
        s, _ = schema(raw)
        if s == 'odys.governance.verdict.v1':
            dst = os.path.join(out, 'governance', ep, g + '__' + os.path.relpath(p, os.path.join(base, g)).replace(os.sep, '__'))
            os.makedirs(os.path.dirname(dst), mode=0o700, exist_ok=True)
            with open(dst, 'wb') as fh:
                fh.write(raw)
            n['governance'] += 1
    def projections(v):
        # every "mission_control" projection, also the per-decision rows of a sequence evaluation
        if isinstance(v, dict):
            mc = v.get('mission_control')
            if isinstance(mc, dict) and isinstance(mc.get('subject_sha256'), str):
                yield mc
            for k, x in v.items():
                if k != 'mission_control':
                    yield from projections(x)
        elif isinstance(v, list):
            for x in v:
                yield from projections(x)
    evs = [(p, raw) for g in sorted(os.listdir(base)) if g == 'eval' or g.startswith('eval-') for p, raw in records(os.path.join(base, g))]
    for p, raw in evs:
        _, v = schema(raw)
        for mc in projections(v):
            os.makedirs(os.path.join(out, 'eval'), mode=0o700, exist_ok=True)
            dst = os.path.join(out, 'eval', '%s.%s.evaluation.json' % (ep, mc['subject_sha256'][:16]))
            if os.path.exists(dst):
                continue
            with open(dst, 'w') as fh:
                json.dump(mc, fh, indent=1, sort_keys=True)
            n['eval'] += 1
for k in ('brain', 'governance', 'eval'):
    os.makedirs(os.path.join(out, k), mode=0o700, exist_ok=True)
print('staged %(brain)d Brain-plane contract records (%(same)d copies of an already staged record skipped), %(governance)d governance verdicts, '
      '%(eval)d evaluation projections' % n)
PY
  science "$run" "$out"
}

science() {
  # copy the step record and the records it binds; nothing else of the science directories (logs, provider snapshot)
  local run="$1" out="$2" src d r
  mkdir -p -m 700 "$out/science"
  src="$run/episode-science"
  [[ -d "$src" || "$(basename "$run")" != run ]] || src="$(dirname "$run")/episode-science"
  copy_step() {
    [[ -f "$1/EPISODE-SCIENCE-STEP.json" && ! -L "$1/EPISODE-SCIENCE-STEP.json" ]] || return 0
    mkdir -p -m 700 "$2/science"
    cp -- "$1/EPISODE-SCIENCE-STEP.json" "$2/"
    [[ ! -f "$1/science/EPISODE-SCIENCE-RECORDS.jsonl" || -L "$1/science/EPISODE-SCIENCE-RECORDS.jsonl" ]] ||
      cp -- "$1/science/EPISODE-SCIENCE-RECORDS.jsonl" "$2/science/"
  }
  [[ ! -d "$src" ]] || copy_step "$src" "$out/science/recorded"
  if [[ -n "${ODYS_REQUALIFIED:-}" && -d "$ODYS_REQUALIFIED" ]]; then
    for d in "$ODYS_REQUALIFIED"/*/episode-science; do
      [[ -d "$d" ]] || continue
      r="$(basename "$(dirname "$d")")"
      [[ "$r" =~ ^[A-Za-z0-9._-]{1,100}$ ]] || continue
      copy_step "$d" "$out/science/requalified-$r"
    done
  fi
  echo "staged $(find "$out/science" -name EPISODE-SCIENCE-STEP.json | wc -l) episode science step record(s)"
}

up_with() {
  # $1 records, $2 governance, $3 eval records, $4 science records, $5 incident reports (Brain server only), $6.. replay
  # indexes; --allow-synthetic is decided by dev.sh from the bundle descriptor (the labelled synthetic bundle the servers
  # start with)
  local records="$1" gov="$2" evalrec="$3" sci="$4" reports="$5"
  shift 5
  if [[ ! -d "$(dirname "$lock")" ]]; then      # a fresh host: the default's directory is created; another one ODYS_HEAVY_LOCK names is not
    [[ -z "${ODYS_HEAVY_LOCK:-}" || "$(dirname "$lock")" -ef "$HOME/odys-work" || "$(dirname "$lock")" == "$HOME/odys-work" ]] || { echo "demo-replay.sh: the directory of ODYS_HEAVY_LOCK ($(dirname "$lock")) does not exist: create it (mkdir -m 700 DIR), or unset ODYS_HEAVY_LOCK" >&2; exit 2; }
    mkdir -p -m 700 "$(dirname "$lock")"
  fi
  # the one approvals root (governance.py approvals-root): the Brain server lists it and, for this session, approves or
  # denies through `odys approve|deny`, exactly where the CLI writes
  if [[ -z "${ODYS_APPROVALS_DIR:-}" ]]; then
    ODYS_APPROVALS_DIR="$("${ODYS_PYTHON:-python3}" -I -B "$here/../../factory/governance.py" approvals-root)" ||
      { echo "demo-replay.sh: the approvals root could not be resolved (governance.py approvals-root)" >&2; exit 2; }
  fi
  export ODYS_APPROVALS_DIR
  ODYS_RECORDS="$records" ODYS_GOVERNANCE="$gov" ODYS_EVAL_RECORDS="$evalrec" ODYS_SCIENCE_RECORDS="$sci" ODYS_REPLAY_INDEX="$*" \
    ODYS_INCIDENT_REPORTS="$reports" flock -o "$lock" nice -n 10 "$here/scripts/dev.sh" up
  # the random per-session token of approve/deny, written by the Brain server (0600) and printed only in this URL
  local token=""
  [[ ! -f "$ODYS_STATE/brain-approval.token" ]] || token="$(tr -dc '0-9a-f' <"$ODYS_STATE/brain-approval.token")"
  echo
  # the live episode (the newest episode directory of the live root): Mission Control opens on it
  local live_ep="" d
  for d in "${ODYS_LIVE_OBSERVATIONS:-/nonexistent}"/ep-*; do
    [[ -d "$d" && "$(basename "$d")" =~ ^ep-[0-9a-f]{20}$ ]] || continue
    [[ -z "$live_ep" || "$d" -nt "${ODYS_LIVE_OBSERVATIONS}/$live_ep" ]] && live_ep="$(basename "$d")"
  done
  local view="view=replay"
  [[ -z "$live_ep" ]] || view="view=live&live=$live_ep"
  if [[ ${#token} -eq 64 ]]; then
    echo "Open http://${ODYS_BRAIN_ADDR:-127.0.0.1:8740}/?$view&token=$token"
    echo "     (Brain-safe: no evaluator data. The token lets this browser session approve or deny HIGH actions: keep the URL private)"
  else
    echo "Open http://${ODYS_BRAIN_ADDR:-127.0.0.1:8740}/?$view   (Brain-safe: no evaluator data; approvals are decided with 'odys approve|deny')"
  fi
  echo "     http://${ODYS_EVAL_ADDR:-127.0.0.2:8741}/?view=replay   (evaluator: run './odys ui token' and paste the token)"
  echo "Server logs and refusals: $ODYS_STATE/brain.log, $ODYS_STATE/eval.log ('clean' stops, copies them and removes the state)"
}

case "${1:-}" in
  stage)
    [[ $# -eq 3 ]] || { echo "usage: demo-replay.sh stage <run-dir> <out-dir>" >&2; exit 2; }
    stage "$2" "$3" ;;
  up)
    [[ $# -eq 2 ]] || { echo "usage: demo-replay.sh up <run-dir>" >&2; exit 2; }
    run="$(cd "$2" && pwd -P)"
    out="$home/demo/$(basename "$run")"
    mkdir -p -m 700 "$home/demo"
    stage "$run" "$out"
    reports="$run/reports"
    [[ "$(basename "$run")" != run ]] || reports="$(dirname "$run")/reports"
    export ODYS_SCORECARDS="${ODYS_SCORECARDS:-$run}"
    up_with "$out/brain" "$out/governance" "$out/eval" "$out/science" "${ODYS_INCIDENT_REPORTS:-$reports}" "${ODYS_REPLAY_INDEX:-$HOME/odys-evidence/v1/brain/BRAIN-INDEX.json}" ;;
  synthetic)
    td="$here/internal/odysrec/testdata"
    up_with "$td/records/synthetic-incident" "$td/governance/synthetic-incident" "" "$td/science/synthetic-incident" \
      "${ODYS_INCIDENT_REPORTS:-$td/incident-reports-test-fixture}" "${ODYS_REPLAY_INDEX:-$here/../../factory/tests/fixtures/brainview_episodes/PROVENANCE.json}" ;;
  token) "$here/scripts/dev.sh" token ;;
  approve-token) "$here/scripts/dev.sh" approve-token ;;
  down) "$here/scripts/dev.sh" down ;;
  clean)
    "$here/scripts/dev.sh" down
    if [[ -d "$ODYS_STATE/bin" && -f "$ODYS_STATE/bin/odys-brain-server" ]]; then
      mkdir -p -m 700 "$home/demo-logs"
      for n in brain eval; do [[ -f "$ODYS_STATE/$n.log" ]] && cp "$ODYS_STATE/$n.log" "$home/demo-logs/$n-$(date -u +%Y%m%dT%H%M%SZ).log"; done
      rm -rf -- "$ODYS_STATE"
      echo "removed $ODYS_STATE (logs copied to $home/demo-logs)"
    fi ;;
  *) sed -n '2,8p' "$0" >&2; exit 2 ;;
esac
