"""Deterministic world, seed and target selection for the one-command Factory (odys.factory.v2.factory-planner.v1).

The operator names a family; the planner decides the technical details by a published rule, explains every rejected
candidate in plain words, and writes the episode inputs (spec, targets, world) that the unchanged shared path prepares,
admits, preflights and runs.

Facts come only from the production Go packages, through `factory-plan` (arena/cmd/factory-plan): world generation, the
executor's static deploy admission, composition, the healthy load profile and the nine-family static target facts. The
planner binary is built reproducibly (pinned toolchain image, no network) from committed source whose arena/internal,
go.mod and go.sum are byte-identical to the approved release revision, so its judgments are the release's judgments.

Selection rule (SELECTION_RULE): candidate keys <family>.1, <family>.2, ... under the campaign id
odys-factory/<cluster uid prefix>/<family>; seed = campaign.entry_seed(campaign id, key) (outcome-blind, fixed before any
world exists); a seed already consumed by any run is skipped; the FIRST candidate passing every check in order wins:
  1 the world generates and its HEALTHY_LOW load profile is ELIGIBLE
  2 the executor's static deploy admission passes
  3 the family has a static target fact (first in service order; for slot families the fact names its slot)
  4 the front-door rate the executor will drive is at most INGRESS_SHARE of the guard ingress ceiling: the larger of the
    world's load-profile target and the executor's episode traffic (the scenario's steady plan rate clamped to the world's
    execution capacity, factory-plan episode_traffic); a world without that fact is refused (fails closed)
  5 the world's projected internal HTTP peak, cumulative HTTP requests and trace spans stay within TRAFFIC_SHARE of the
    adopted guard ceilings (traffic_projection: executed rate x the world's HTTP amplification, calibrated on the valid
    live episodes in CALIBRATION_EVIDENCE)
  6 the family's own safety rule holds for the chosen target (first fact in service order that passes; FAMILY_RULES):
    latency families keep latency + the target's worst healthy call latency below every caller's timeout; any target that
    consumes a world queue keeps the worst-case backlog (consumption fully stopped for the whole fault) within
    TRAFFIC_SHARE of the guard queue ceiling and drained within the recovery grace; the target carries enough executed
    traffic for its effect to be observable (MIN_TARGET_OPS in the fault window)
  7 physical-host capacity admits the world (host_capacity.admit) with SELECTION_MARGIN_GIB less memory than now
Provider families (F07 Kafka, F08 RabbitMQ, F09 MinIO: IMPLEMENTED_UNVERIFIED actuators) are offered only when the operator
names themselves as the provider opt-in for this invocation (--provider-opt-in <name>); nothing here supplies one.
"""
import contextlib
import copy
import fcntl
import hashlib
import json
import os
import re
import subprocess
import tempfile
import threading
import time

from . import campaign as cm, common, families as fam, family_inputs as fi, host_capacity as hc, profile as prof, safety_policy, spec as specmod
from .rules import f02_lane, f02_mta1, f02_path_a, f02_path_b, f04_bounded_lock

SCHEMA = common.schema('factory-planner')
REPO = os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..', '..'))
GOLANG_IMAGE = 'golang@sha256:3d699e4d15d0f8f13c9195c0632a16702b8cbdece2955af1c23b37ae5d55a253'   # the release toolchain pin
INGRESS_SHARE = 2.0 / 3.0
SELECTION_MARGIN_GIB = 1.0   # host memory headroom kept between selection and the preflight's re-check
CANDIDATES = 128           # bounded deterministic search (provider worlds are rarer: F07 first eligible at f07.41)
STEP_DURATION_S = 240
SELECTION_RULE = 'odys.factory.v2.selection-rule.v1 (planner.py docstring)'
# The family table of the one-command Factory. params: the most severe predeclared rung inside the actuator bounds
#   F01 pod_count [1,1]; F03/F05: last ladder entry of production/configs/D7F4_CONTINUOUS_PRODUCTION_V1.json;
#   F07 partition -1 (the whole topic of the consumer slot; actuator bound [-1, 2^20]);
#   F08 delay_ms 1000 (top of the V1 C13 ladder [500, 1000]; actuator bound [1, 10000]);
#   F09 latency_ms 300 (V1 lr-d4-p10 rung; actuator bound [1, 10000]).
# V1 references are comparative only; the FAMILY_RULES below are what makes a parameter safe on a given world.
FAMILIES = {
    'F01': {'fact': 'POD_CRASH_RESTART', 'actuator': 'F-POD-CRASH', 'kind': 'kubernetes', 'params': {'pod_count': 1}},
    'F03': {'fact': 'SERVICE_ERROR', 'actuator': 'F-ERROR-RATE', 'kind': 'workload_control', 'params': {'error_ppm': 500000}},
    'F05': {'fact': 'REDIS_SLOW', 'actuator': 'F-REDIS-LATENCY', 'kind': 'redis', 'params': {'latency_ms': 400},
            'latency_param': 'latency_ms', 'technology': 'cache.redis'},
    'F07': {'fact': 'KAFKA_CONSUMER_SLOWDOWN', 'actuator': 'F-KAFKA-CONSUMER-SLOWDOWN', 'kind': 'kafka', 'params': {'partition': -1},
            'provider': True, 'technology': 'queue.kafka', 'topic': True},
    'F08': {'fact': 'RABBIT_CONSUMER_SLOWDOWN', 'actuator': 'F-RABBIT-CONSUMER-SLOWDOWN', 'kind': 'rabbitmq', 'params': {'delay_ms': 1000},
            'provider': True, 'technology': 'queue.amqp'},
    'F09': {'fact': 'MINIO_LATENCY', 'actuator': 'F-MINIO-LATENCY', 'kind': 'minio', 'params': {'latency_ms': 300},
            'latency_param': 'latency_ms', 'provider': True, 'technology': 'objectstore.s3'},
    # F02: the LOWEST V1 ladder rung (conservative); held by F02-MTA-1 (offer_problem), L2-screened in-episode by the executor
    'F02': {'fact': 'LATENCY_DEGRADATION', 'actuator': 'F-SERVICE-LATENCY', 'kind': 'workload_control', 'params': {'latency_ms': 100},
            'latency_param': 'latency_ms', 'hold': 'F02-MTA-1'},
    # F04: one row, the E2 TTL, a world lock_timeout on every postgres datastore of the target (rules/f04_bounded_lock.py)
    'F04': {'fact': 'DB_LOCK_CONTENTION', 'actuator': 'F-PG-LOCK-CONTENTION', 'kind': 'postgresql',
            'params': {'hold_ms': f04_bounded_lock.HOLD_MS, 'lock_rows': f04_bounded_lock.LOCK_ROWS}, 'hold': 'F04-BOUNDED-LOCK',
            # families.py F04 requires db.postgres: the target's PostgreSQL datastore is a fact of the generated world
            # (factory-plan DB_LOCK_CONTENTION target fact), attached as technology_evidence like F05's cache.redis
            'technology': 'db.postgres'},
    # F06: DEF-010 strict image swap to the verified bad-v1 build and back (needs IMAGE-VERIFY + NODES-VERIFY records)
    'F06': {'fact': 'BAD_DEPLOY', 'actuator': 'F-BAD-DEPLOY', 'kind': 'kubernetes', 'params': {'bad_variant': 1, 'restore_on_recover': 1},
            'needs_bad_image': True},
}
LIVE_VERIFIED_FAMILIES = ('F01', 'F03')   # sealed VALID/OBSERVED/CLEAN episodes on this lab (odys factory status)
UNVERIFIED_TRAFFIC_SHARE = 0.5             # tighter projected-load budget for every family never live-verified here
NOT_OFFERED = {}   # every registered family is now judged by offer_problem from its governing evidence (holds, records, opt-ins)
F06_DIR = 'f06'    # <store>/f06/IMAGE-VERIFY.json and NODES-VERIFY.json (ops/factory/v2/f06_image_verify.py outputs)
F06_RECIPE = os.path.join(REPO, 'arena', 'Dockerfile.bad-deploy-v1')
F06_VARIANT = 'bad-v1'
F06_NO_NODE_IDENTITY = ('the lab node identity is unavailable (`kubectl get nodes` failed or listed no node): NODES-VERIFY '
                        'cannot be checked against the lab, so F06 is refused (never offered on unverified nodes)')
# Compounds: explicit, versioned scenario identities (families.COMPOUND_QUALIFIED_IDS names the V2 registry ones; the Go
# catalogue's own IC-1 is F02+F05, see families.GO_CATALOGUE_COMPOUNDS). IC-2 is new: both members live-verified here.
# (regime, first candidate key index): every regime's candidate list is fixed in advance under the compound's own campaign
# id, in disjoint key ranges, so the experiment id format is unchanged (ic-2.N; small_dense keys start at 100001)
INDEPENDENT_REGIMES = (('small_sparse', 1), ('small_dense', 100001))
COMPOUNDS = {
    # Independent compounds also search small_dense: in small_sparse NO world has two structurally independent non-entry
    # services (0 of 1024 IC-2 and 0 of 1024 IC-1 candidates, 2026-11-12), so the contract can never be met there. Ceilings,
    # the compound reserve and every member rule are unchanged; only the generator regime of the candidate list differs.
    'IC-2': {'id': 'V2-IC-2:F03+F01/v1', 'scenario': 'E3', 'relationship': 'independent', 'members': ('F03', 'F01'),
             'regimes': INDEPENDENT_REGIMES,
             # ep-5e0001865e5e5e5e5e5e (sealed, VALID, both members OBSERVED, F03 RECOVERED): the F01 member is not adaptive
             # in an overlapping compound, so its recovery read sums the effect target's callers from the clearance instant;
             # the crash's own transient failed calls (svc-023 -> svc-004: 3 errors, +0..13 s, cleared at +3 s) sit inside
             # every recovery window -> RECOVERY_NOT_OBSERVED by construction (the DEF-033 mechanism), independent of the
             # other member. The release's member rule (C13 adaptive + anchored recovery) covers DC-1 only.
             'contract_hold': 'RELEASE_CHANGE_REQUIRED: under V2-IC-2:F03+F01/v1 (release c4328fd) the overlapping F01 '
                              'member\'s recovery read starts at its clearance and counts the crash\'s own transient failed '
                              'calls, so F01 recovery can never be observed (ep-5e0001865e5e5e5e5e5e: F01 '
                              'RECOVERY_NOT_OBSERVED); the F01 compound member rule must be extended to E3 in a new release'},
    # DC-2 is new: both members live-verified here; cause F03 on a caller, effect F01 on a DISTINCT direct callee (E4)
    'DC-2': {'id': 'V2-DC-2:F03>F01/v1', 'scenario': 'E4', 'relationship': 'causal_chain', 'members': ('F03', 'F01'),
             'distinct': True,    # distinct: neither member a traffic entry, effect on a distinct direct callee
             # ep-5e0000b55e5e5e5e5e5e (sealed): the release's E4 schedule (episodeharness.NewE4, cause [2m, 8m), effect
             # [4m, 7m)) puts the whole F01 recovery window inside the active F03 cause on the effect's only caller, so the
             # F01 member's recovery cannot be observed (RECOVERY_NOT_OBSERVED, PHASE_TIMEOUT). A corrected contract is a
             # new scenario version in arena/internal (a release change), not a control-plane setting.
             'contract_hold': 'RELEASE_CHANGE_REQUIRED: under V2-DC-2:F03>F01/v1 the E4 schedule keeps the F03 cause active '
                              'through the whole F01 recovery window (ep-5e0000b55e5e5e5e5e5e: F01 RECOVERY_NOT_OBSERVED); '
                              'a corrected, versioned DC-2 contract needs a new release'},
    'DC-1': {'id': 'V2-DC-1:F02>F01/v1', 'scenario': 'E4', 'relationship': 'causal_chain', 'members': ('F02', 'F01'),
             'distinct': True},   # families.COMPOUND_CLASSES: F02 on the caller, F01 on its direct sync callee
    'IC-1': {'id': 'V2-IC-1:F03+F06/v1', 'scenario': 'E3', 'relationship': 'independent', 'members': ('F03', 'F06'),
             'regimes': INDEPENDENT_REGIMES},
    'QW-1': {'id': 'V2-QW-1:F07>F01/v1', 'scenario': 'E4', 'relationship': 'causal_chain', 'members': ('F07', 'F01')},
    # Versioned successors (release candidate v10, docs/factory-v2/RELEASE-CANDIDATE-V10.md section 7). Each runs under an
    # exact executor scenario token and is offered ONLY when the lab's installed release implements that token
    # (family_inputs.RELEASE_SCENARIO_TOKENS; the pinned c4328fd does not: RELEASE_NOT_INSTALLED). Distinct keys, so their
    # campaign ids, candidate key lists (ic-2v2.N, ...), experiment ids and family-status credit never meet the v1 ones;
    # the v1 entries, their holds and their evidence stay as they are and are never re-credited. Members stay ordered
    # (non-F01, F01): both tokens require the F01 member second.
    'IC-2v2': {'id': 'V2-IC-2:F03+F01/v2', 'scenario': 'E3/v10', 'relationship': 'independent', 'members': ('F03', 'F01'),
               'regimes': INDEPENDENT_REGIMES, 'supersedes': 'V2-IC-2:F03+F01/v1'},
    'DC-2v2': {'id': 'V2-DC-2:F03>F01/v2', 'scenario': 'E4/v11', 'relationship': 'causal_chain', 'members': ('F03', 'F01'),
               'distinct': True, 'supersedes': 'V2-DC-2:F03>F01/v1'},
    'QW-1v2': {'id': 'V2-QW-1:F07>F01/v2', 'scenario': 'E4/v11', 'relationship': 'causal_chain', 'members': ('F07', 'F01'),
               'supersedes': 'V2-QW-1:F07>F01/v1'},
    # DC-1 v2 (release candidate Path A af2ad14, rules/f02_path_a.py): the E4/v11 causal chain F02 > F01 behind the run-level
    # pre-injection gate. Offered only when the installed release implements the gate for E4/v11
    # (family_inputs.release_gate_problem: dd843a6 does not -> RELEASE_NOT_INSTALLED), DC-1 v2 is adopted (decision point D-2)
    # and the Path A lane is CLOSED; worlds whose D-2 pre-sign B_pred x A x K x stress >= ceiling are skipped offline
    # (failure_retry_bound, the release's K). The v1 entry DC-1 stays as it is (refused) and is never re-credited.
    'DC-1v2': {'id': f02_path_a.DC1_ID, 'scenario': 'E4/v11', 'relationship': 'causal_chain', 'members': ('F02', 'F01'),
               'distinct': True, 'supersedes': f02_path_a.DC1_SUPERSEDES, 'gate': True},
}


def scenario_shape(compound):
    """The executor scenario shape (E3 / E4) of a compound, whatever its exact token (E3/v10 -> E3)."""
    return COMPOUNDS[compound]['scenario'].split('/', 1)[0]


def installed_release_revision(store_root):
    """The source revision of the lab's installed release candidate (<store>/releases/CANDIDATE.json), or None."""
    try:
        return common.read_json(os.path.join(store_root, 'releases', 'CANDIDATE.json'))['source']['revision']
    except (OSError, ValueError, KeyError, TypeError):
        return None


def compound_key(name):
    """The COMPOUNDS / FAMILIES key for a case-insensitive name (experiment ids are lowercase), or None."""
    return {k.lower(): k for k in list(COMPOUNDS) + list(FAMILIES)}.get(str(name or '').lower())


PROVIDER_OPT_IN_RE = fi.OPERATOR_RE
TRAFFIC_SHARE = 2.0 / 3.0          # projected load kept below this share of every guard ceiling
# Calibration of traffic_projection on the three VALID live episodes (2026-11-11, ep-5e0001665e5e5e5e5e5e,
# ep-5e0001235e5e5e5e5e5e, ep-5e0001255e5e5e5e5e5e): cumulative HTTP / (executed rps x HTTP per request) = 1050, 1024, 791 s;
# spans per HTTP request 3.20, 2.86, 3.62; internal peak / predicted 1.09, 1.11, 1.56 (F03's post-fault catch-up).
CALIBRATION_EVIDENCE = ('ep-5e0001665e5e5e5e5e5e', 'ep-5e0001235e5e5e5e5e5e', 'ep-5e0001255e5e5e5e5e5e')
EPISODE_HTTP_SECONDS = 1100.0      # > the largest observed 1050 s
SPANS_PER_HTTP = 3.62              # the largest observed
INTERNAL_PEAK_FACTOR = 1.6         # > the largest observed 1.56
FAULT_WINDOW_S = 240               # E2 fault TTL
RECOVERY_GRACE_S = 180             # E2 recovery grace
MIN_TARGET_OPS = 20                # V1 effect receipts need 10-20 affected operations
# DC-1 v2 D-2 pre-sign baseline bound (docs/factory-v2/DC1V2-PRESIGN-CACHE-BOUND.md). B_pred = executed rps x HTTP per request
# uses each cache-aside origin call's CONFIGURED miss fraction (worldgen request_amplification: factor 1 - hit_ratio); the
# measured miss fraction is a random draw around it. Evidence (sealed baseline telemetry of 21 worlds, one single-caller
# cache-aside edge each, all configured 0.10; review DC1V2-PRESIGN-CACHE-BOUND-REVIEW-1): realized 0.044-0.198, median excess ~0,
# max excess +0.098 (dc-1v2.12, ep-5e0000495e5e5e5e5e5e, whose release gate refused at B 15.08 vs B_pred 10.6). The pre-sign
# raises every cached target's sync inflow by this absolute miss margin (the largest observed excess plus a 0.05 allowance for
# the sampling tail of worlds with few cache-owner calls; capped at all-miss) before B x A x K x stress < ceiling. It only
# narrows selection: the release gate stays authoritative on the measured B. Re-derive the margin as cache-edge evidence accrues.
DC1_CACHE_MISS_MARGIN = 0.15
DC1_CACHE_MISS_MAX_OBSERVED_EXCESS = 0.098
DC1_CACHE_MISS_EVIDENCE = ('ep-5e0000495e5e5e5e5e5e', 'ep-5e00000f5e5e5e5e5e5e', 'ep-5e00017e5e5e5e5e5e5e', 'ep-5e0001035e5e5e5e5e5e',
                           'ep-5e0001545e5e5e5e5e5e', 'ep-5e0000705e5e5e5e5e5e')


class PlannerRefused(ValueError):
    pass


# ---------------------------------------------------------------- the read-only planner binary
def _git(*a):
    return subprocess.run(['git', '-C', REPO] + list(a), capture_output=True, text=True, check=True).stdout.strip()


def planner_identity(release_revision):
    """(source tree, problems): the planner must judge exactly like the release: arena/internal, go.mod and go.sum at HEAD
    equal the release revision, and the planner command is committed."""
    why = []
    if subprocess.run(['git', '-C', REPO, 'diff', '--quiet', release_revision, 'HEAD', '--', 'arena/internal', 'arena/go.mod',
                       'arena/go.sum']).returncode != 0:
        why.append('arena/internal or go.mod/go.sum differ from the release revision %s' % release_revision[:12])
    if _git('status', '--porcelain', '--', 'arena/cmd/factory-plan'):
        why.append('arena/cmd/factory-plan has uncommitted changes')
    return _git('rev-parse', 'HEAD:arena'), why


def ensure_planner(store_root, release_revision, modcache, sh=subprocess.run):
    """Path of the planner binary for the current arena source tree, building it once (pinned image, --network none)."""
    tree, why = planner_identity(release_revision)
    if why:
        raise PlannerRefused('planner identity: %s' % '; '.join(why))
    d = os.path.join(store_root, 'planner')
    os.makedirs(d, mode=0o700, exist_ok=True)
    exe = os.path.join(d, 'factory-plan-' + tree[:16])
    if os.path.exists(exe):
        return exe, tree
    with tempfile.TemporaryDirectory(dir=d) as tmp:
        src = os.path.join(tmp, 'src')
        subprocess.run(['git', '-C', REPO, 'archive', '--format=tar', '-o', os.path.join(tmp, 'a.tar'), 'HEAD', 'arena'], check=True)
        os.makedirs(src)
        subprocess.run(['tar', '-xf', os.path.join(tmp, 'a.tar'), '-C', src], check=True)
        out = os.path.join(tmp, 'out')
        os.makedirs(out)
        cmd = ['docker', 'run', '--rm', '--network', 'none', '--read-only', '--memory', '6g', '--tmpfs', '/tmp:rw,exec,size=4g',
               '--tmpfs', '/gocache:rw,exec,size=4g', '--user', '%d:%d' % (os.getuid(), os.getgid()), '-e', 'HOME=/tmp',
               '-e', 'GOCACHE=/gocache', '-e', 'GOMODCACHE=/gomod', '-e', 'GOFLAGS=-mod=readonly', '-e', 'GOPROXY=off',
               '-e', 'GOTOOLCHAIN=local', '-e', 'CGO_ENABLED=0', '-v', '%s/arena:/src:ro' % src, '-v', '%s:/gomod:ro' % modcache,
               '-v', '%s:/out' % out, GOLANG_IMAGE, 'bash', '-c',
               'cp -r /src /tmp/a && cd /tmp/a && go build -trimpath -buildvcs=false -o /out/factory-plan ./cmd/factory-plan']
        p = sh(cmd, capture_output=True, text=True)
        if p.returncode != 0:
            raise PlannerRefused('planner build failed: %s' % (p.stderr or '')[-400:])
        os.chmod(os.path.join(out, 'factory-plan'), 0o555)
        os.replace(os.path.join(out, 'factory-plan'), exe)
    return exe, tree


# ---------------------------------------------------------------- candidates
def campaign_id(cluster_uid, family):
    return 'odys-factory/%s/%s' % (cluster_uid[:8], family)


def _started_runs(store_root):
    """{seed: [run dir, ...]} of every run directory in the store whose runner GO exists (the runner may have started),
    whether it ran before the seed ledger existed (the manual F01 attempts), through the CLI or inside a campaign. An
    unreadable started run raises PlannerRefused: selection and the GO fail closed rather than risk reusing its seed."""
    import glob
    out = {}
    pats = [os.path.join(store_root, 'runs', '*'), os.path.join(store_root, 'factory', '*', 'campaign', 'episodes', '*', '*', 'run')]
    for rd in sorted(set(d for p in pats for d in glob.glob(p))):
        if not os.path.lexists(os.path.join(rd, 'OPERATOR-GO.json')):
            continue
        t = os.path.join(rd, 'inputs', 'targets.json')
        try:
            seed = common.read_json(t)['episode']['world']['seed']
            if not _is_seed(seed):
                raise TypeError('seed %r is not a non-negative integer' % (seed,))
        except (OSError, ValueError, KeyError, TypeError) as e:
            raise PlannerRefused('started run %s has no readable world seed (%s): refusing to select' % (rd, e))
        out.setdefault(seed, []).append(rd)
    return out


def started_run_seeds(store_root):
    return set(_started_runs(store_root))


def _is_seed(v):
    return isinstance(v, int) and not isinstance(v, bool) and v >= 0


def consumed_seeds(store_root):
    """Every seed that must never be offered again: the seed ledger, every stream's CONSUMED record and the seed of every
    started run on record. Any torn, malformed or unreadable record raises PlannerRefused (fails closed)."""
    led = {x['seed'] for x in _ledger_lines(store_root)}
    for _, st in _all_states(store_root):
        led |= {c['seed'] for c in st['consumed'].values()}
    return led | started_run_seeds(store_root)


def _ledger_lines(store_root):
    """The legacy seed ledger, every line a JSON object with a non-negative integer seed; anything else (torn line, other
    JSON, unreadable file) raises PlannerRefused SEED_LEDGER_CORRUPT. Repair: docs/factory-v2/SEED-STREAM-V1.md section 3.1."""
    p = os.path.join(store_root, 'seeds', 'CONSUMED.jsonl')
    try:
        with open(p, 'rb') as f:
            data = f.read()
    except FileNotFoundError:
        return []
    except OSError as e:
        raise PlannerRefused('SEED_LEDGER_UNREADABLE: %s (%s): refusing to select or to write a runner GO' % (p, e))
    out = []
    for i, ln in enumerate(data.decode('utf-8', 'replace').splitlines(), 1):
        if not ln.strip():
            continue
        try:
            rec = json.loads(ln)
        except ValueError:
            rec = None
        if not isinstance(rec, dict) or not _is_seed(rec.get('seed')):
            raise PlannerRefused('SEED_LEDGER_CORRUPT: %s line %d is torn or not a seed record: refusing to select or to write a '
                                 'runner GO until an operator repairs it (SEED-STREAM-V1.md section 3.1)' % (p, i))
        out.append(rec)
    if data and not data.endswith(b'\n'):
        raise PlannerRefused('SEED_LEDGER_CORRUPT: %s ends in a torn line: refusing until an operator repairs it' % p)
    return out


def _ledger_append(store_root, rec):
    """One fsync'd line of the legacy seed ledger (caller holds seed_lock). Kept for every consumption so every reader of
    CONSUMED.jsonl stays correct; the hash-chained record of a streamed seed is its stream's CONSUMED event."""
    d = os.path.join(store_root, 'seeds')
    os.makedirs(d, mode=0o700, exist_ok=True)
    fd = os.open(os.path.join(d, 'CONSUMED.jsonl'), os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o600)
    try:
        os.write(fd, (json.dumps(rec, sort_keys=True) + '\n').encode())
        os.fsync(fd)
    finally:
        os.close(fd)


def consume_seed(store_root, seed, episode_id, reason):
    """Record a consumption in the legacy ledger (locked, fsync'd, idempotent per seed and episode). The runner GO path
    (record_go_consumption) has normally recorded it already; the post-run calls are a reconciliation. Raises
    PlannerRefused (never another exception) when the seed records cannot be read or written."""
    try:
        with seed_lock(store_root):
            if any(x.get('seed') == seed and x.get('episode_id') == episode_id for x in _ledger_lines(store_root)):
                return
            _ledger_append(store_root, {'seed': seed, 'episode_id': episode_id, 'reason': reason, 'at': common.utcnow()})
    except OSError as e:
        raise PlannerRefused('SEED_LEDGER_UNWRITABLE: %s' % e)


# ---------------------------------------------------------------- the seed stream (docs/factory-v2/SEED-STREAM-V1.md)
# One durable stream per (campaign id, regime, first key index): <store>/seeds/streams/<stream id[:16]>/STREAM.jsonl, an
# append-only, sha256-chained, fsync'd event log written only under <store>/seeds/SEEDS.lock (flock), plus CURSOR.json, a
# stamped checkpoint of the replayed state and the log offset it covers. Readers trust a checkpoint only when its stamp
# verifies and the log line ending at its offset is exactly its head (hash re-computed); they then read only the tail since
# that offset (bounded cost). Otherwise they verify and replay the whole log. Keys, seeds and campaign ids are unchanged
# (<family>.<i>, campaign.entry_seed); only the order in which indices are judged changes: forward-only bounded batches from
# the cursor, never from 1. Events: OPENED, JUDGED, RESERVED, RELEASED, CONSUMED, DROPPED, REFUSED, EXHAUSTED.
STREAM_VERSION = 'odys.factory.v2.seed-stream.v1'
STREAM_SCHEMA = common.schema('seed-stream-cursor', 2)
MAX_BATCHES = 8                # fresh batches of n keys per regime per invocation (8 x 128 = 1024 worlds: bounded runtime/disk)
INDEX_CEILING = 2 ** 40        # finite, stated: the last key index of a stream (a regime that starts later ends before it)
TRANSIENT_RETRIES = 3          # host-dependent rejections are re-judged at most this many times, then DROPPED (STALE_TRANSIENT)
TRANSIENT_QUEUE_MAX = CANDIDATES
STRUCTURAL_MIN_JUDGED = 2048   # 0 eligible among >= this many release-deterministic judgments -> STRUCTURALLY_EMPTY
REJECTED_KEEP = CANDIDATES     # rejected candidates carried in a selection record (the total is always given)
TRANSIENT_REASONS = ('does not fit this host', 'no planner output')   # judge_candidate's host-capacity rule; a missing record
RULES_SHA256 = common.sha256_file(os.path.abspath(__file__))   # the selection rule's code identity (stats basis only)
LEASE_S = 6 * 3600             # a reservation held by a process on another host counts as live for this long
CHECKPOINT_BACKSCAN = 1 << 20  # bytes searched backwards for the checkpoint's head line (longer: full verification instead)
# reason categories (docs/factory-v2/analysis seed_capacity_analyze.CATS), for the refusal histogram
REASON_CATEGORIES = (
    ('could not be generated', 'generate_error'), ('load profile is not eligible', 'load_profile'),
    ('executor would refuse', 'static_admission'), ('it has no ', 'no_target'), ('front-door rate is unknown', 'front_door_unknown'),
    ('its front door would carry', 'front_door_ceiling'), ('request amplification is unknown', 'amplification_unknown'),
    ('its projected', 'traffic_projection_ceiling'), ('does not fit this host', 'host_capacity'), ('no planner output', 'no_output'),
    ('lock_timeout override', 'f04_regeneration'), ('target passes the family rule', 'family_rule'),
    ('the compound world projects', 'compound_traffic'), ('no two services', 'no_independent_pair'),
    ('member pair satisfies', 'relation_contract'), ('seed already consumed', 'consumed'), ('already consumed experiment', 'duplicate'),
    ('reserved by a live plan', 'duplicate'))
_LOCKS = threading.local()


class StreamRefused(PlannerRefused):
    """An explicit stream refusal: STREAM_NO_ELIGIBLE_IN_BATCHES, STREAM_STRUCTURALLY_EMPTY or STREAM_EXHAUSTED, with stats."""

    def __init__(self, code, message, stats=None):
        super().__init__('%s: %s' % (code, message))
        self.code, self.stats = code, stats or {}


def reason_category(why):
    return next((c for p, c in REASON_CATEGORIES if p in (why or '')), 'other')


def fold(seed):
    """The Go math/rand topology stream of a seed (rngSource.Seed: seed mod 2^31-1, 0 -> 89482311): equal folds share every
    topology draw (analysis B.1), so it is recorded; it is not an identity (providers hash the full seed)."""
    f = seed % 2147483647
    return f or 89482311


def stream_id(cid, regime, start):
    return hashlib.sha256(('%s|%s|%s|%d' % (STREAM_VERSION, cid, regime, start)).encode()).hexdigest()


def _streams_root(store_root):
    return os.path.join(store_root, 'seeds', 'streams')


@contextlib.contextmanager
def seed_lock(store_root, create=True):
    """The store-wide seed lock (flock on <store>/seeds/SEEDS.lock), re-entrant within one thread (keyed by the store's real
    path, so a symlinked store path never self-deadlocks). create=False (read-only callers) never creates the seeds
    directory or the lock file: with none there is no stream state to protect."""
    held = getattr(_LOCKS, 'held', None)
    if held is None:
        held = _LOCKS.held = {}
    key = os.path.realpath(store_root)
    if held.get(key):
        held[key] += 1
        try:
            yield
        finally:
            held[key] -= 1
        return
    d = os.path.join(store_root, 'seeds')
    path = os.path.join(d, 'SEEDS.lock')
    if not create and not os.path.exists(path):
        yield
        return
    os.makedirs(d, mode=0o700, exist_ok=True)
    fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        held[key] = 1
        try:
            yield
        finally:
            held[key] = 0
            fcntl.flock(fd, fcntl.LOCK_UN)
    finally:
        os.close(fd)


@contextlib.contextmanager
def _select_lock(store_root, cid, persist):
    """One persisted selection per campaign id at a time (flock, held across the whole judging): two concurrent plans of one
    family never judge the same batch twice. Short seed_lock sections nest inside it; the runner GO takes only seed_lock."""
    if not persist:
        yield
        return
    d = _streams_root(store_root)
    os.makedirs(d, mode=0o700, exist_ok=True)
    fd = os.open(os.path.join(d, 'SELECT-%s.lock' % hashlib.sha256(cid.encode()).hexdigest()[:16]), os.O_RDWR | os.O_CREAT, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        yield
    finally:
        fcntl.flock(fd, fcntl.LOCK_UN)
        os.close(fd)


def _check_event(e, prev, seq):
    try:
        return isinstance(e, dict) and e.get('prev') == prev and e.get('seq') == seq + 1 and isinstance(e.get('kind'), str) and \
            common.sha256_obj({k: v for k, v in e.items() if k != 'sha256'}) == e.get('sha256')
    except (TypeError, ValueError):
        return False


def _parse_chain(path, data, prev, seq, first_line=1):
    """Events of a byte range that must continue the chain (prev, seq); a torn end or a broken link raises."""
    if data and not data.endswith(b'\n'):
        raise PlannerRefused('STREAM_LOG_CORRUPT: %s ends in a torn line (an interrupted append): refusing to select until an '
                             'operator repairs it (SEED-STREAM-V1.md section 3.1)' % path)
    out = []
    for i, ln in enumerate(data.decode('utf-8', 'replace').splitlines(), first_line):
        try:
            e = json.loads(ln)
        except ValueError:
            e = None
        if not _check_event(e, prev, seq):
            raise PlannerRefused('STREAM_LOG_CORRUPT: %s line %d breaks the hash chain: refusing to select (SEED-STREAM-V1.md '
                                 'section 3.1)' % (path, i))
        prev, seq = e['sha256'], e['seq']
        out.append(e)
    return out


def _read_bytes(path, offset=0):
    try:
        with open(path, 'rb') as f:
            f.seek(offset)
            return f.read()
    except OSError as e:
        raise PlannerRefused('STREAM_LOG_UNREADABLE: %s (%s): refusing to select or to write a runner GO' % (path, e))


def read_stream(path):
    """Every event of a stream log, the whole hash chain verified; a torn last line or a broken chain raises (fails closed)."""
    if not os.path.lexists(path):
        return []
    return _parse_chain(path, _read_bytes(path), '0' * 64, 0)


def _stream_dirs(store_root):
    import glob
    return sorted(os.path.dirname(p) for p in glob.glob(os.path.join(_streams_root(store_root), '*', 'STREAM.jsonl')))


def _new_state():
    return {'schema': STREAM_SCHEMA, 'stream_id': None, 'campaign_id': None, 'family': None, 'regime': None, 'start': None,
            'next_index': None, 'reserved': {}, 'transient': {}, 'consumed': {}, 'verdicts': {}, 'categories': {}, 'basis': {},
            'judged': 0, 'released': 0, 'dropped': 0, 'refusals': 0, 'same_world': 0, 'exhausted': False, 'events': 0,
            'head': '0' * 64}


def _apply(st, e):
    """Apply one event to a replayed state (the only state transition; full replay and tail replay share it)."""
    k, i = e['kind'], str(e.get('index'))
    st['events'] = e.get('seq', st['events'] + 1)
    st['head'] = e.get('sha256', st['head'])
    if k == 'OPENED':
        st.update({x: e[x] for x in ('stream_id', 'campaign_id', 'family', 'regime', 'start')}, next_index=e['start'])
    elif k == 'JUDGED':
        st['judged'] += 1
        st['verdicts'][e['verdict']] = st['verdicts'].get(e['verdict'], 0) + 1
        st['categories'][e['category']] = st['categories'].get(e['category'], 0) + 1
        if e['verdict'] != 'CONSUMED':   # a seed consumed elsewhere says nothing about this regime's eligibility
            b = st['basis'].setdefault(e['basis'], {'eligible': 0, 'static': 0, 'host': 0})
            b['eligible' if e['verdict'] in ('ELIGIBLE', 'DUPLICATE') else e['reason_class']] += 1
        if e['index'] >= st['next_index']:          # a fresh index: the cursor only moves forward
            st['next_index'] = e['index'] + 1
            if e['verdict'] == 'INELIGIBLE' and e['reason_class'] == 'host':
                st['transient'][i] = {'key': e['key'], 'seed': e['seed'], 'tries': 0}
        elif i in st['transient']:                    # a re-check of a queued host-dependent rejection
            if e['verdict'] == 'INELIGIBLE' and e['reason_class'] == 'host':
                st['transient'][i]['tries'] += 1
            elif e['verdict'] != 'ELIGIBLE':
                del st['transient'][i]
    elif k == 'RESERVED':
        st['transient'].pop(i, None)
        st['reserved'][i] = {x: e.get(x) for x in ('key', 'seed', 'holder', 'lease', 'world_identity', 'scoped_world_identity',
                                                   'experiment_identity')}
        st['same_world'] += 1 if e.get('same_world_as') else 0
    elif k == 'RELEASED':
        st['reserved'].pop(i, None)
        st['released'] += 1
    elif k == 'CONSUMED':
        st['reserved'].pop(i, None)
        n = (st['consumed'].get(i) or {}).get('count', 0) + 1
        st['consumed'][i] = dict({x: e.get(x) for x in ('key', 'seed', 'episode_id', 'run_dir', 'world_identity', 'scoped_world_identity',
                                                         'experiment_identity', 'campaign_approval_sha256', 'campaign_dir',
                                                         'item_key')}, count=n)
    elif k == 'DROPPED':
        st['transient'].pop(i, None)
        st['dropped'] += 1
    elif k == 'REFUSED':
        st['refusals'] += 1
    elif k == 'EXHAUSTED':
        st['exhausted'] = True


def replay(events):
    """The stream state derived from its events alone (deterministic)."""
    st = _new_state()
    for e in events:
        _apply(st, e)
    return st


def _checkpoint(d, size):
    """The trusted state of CURSOR.json, or None: stamp verified, schema and stream directory match, and the log line ending
    exactly at its offset is its head (hash re-computed, seq equal)."""
    try:
        cur = common.read_json(os.path.join(d, 'CURSOR.json'))
        if not (isinstance(cur, dict) and common.verify_stamp(cur) and cur.get('schema') == STREAM_SCHEMA and
                str(cur.get('stream_id') or '')[:16] == os.path.basename(d)):
            return None
        off, head, seq = cur['log_bytes'], cur['head'], cur['events']
        if not (isinstance(off, int) and 0 < off <= size and isinstance(seq, int) and seq > 0):
            return None
        lo = max(0, off - CHECKPOINT_BACKSCAN)
        with open(os.path.join(d, 'STREAM.jsonl'), 'rb') as f:
            f.seek(lo)
            chunk = f.read(off - lo)
        if not chunk.endswith(b'\n'):
            return None
        body = chunk[:-1]
        cut = body.rfind(b'\n')
        if cut < 0 and lo > 0:
            return None
        e = json.loads(body[cut + 1:].decode())
        if not (isinstance(e, dict) and e.get('sha256') == head and e.get('seq') == seq and
                common.sha256_obj({k: v for k, v in e.items() if k != 'sha256'}) == head):
            return None
        return {k: v for k, v in cur.items() if k != 'content_sha256'}
    except (OSError, ValueError, KeyError, TypeError, AttributeError):
        return None


def load_stream(d):
    """(state, log size) of one stream directory: the trusted checkpoint plus the verified tail since it (bounded cost), or a
    full verified replay. Missing log: (None, 0). Torn, broken, malformed or unreadable: PlannerRefused."""
    p = os.path.join(d, 'STREAM.jsonl')
    try:
        size = os.path.getsize(p)
    except FileNotFoundError:
        return None, 0
    except OSError as e:
        raise PlannerRefused('STREAM_LOG_UNREADABLE: %s (%s)' % (p, e))
    try:
        st = _checkpoint(d, size)
        if st is not None:
            for e in _parse_chain(p, _read_bytes(p, st['log_bytes']), st['head'], st['events'], first_line=st['events'] + 1):
                _apply(st, e)
        else:
            st = replay(_parse_chain(p, _read_bytes(p), '0' * 64, 0))
    except (KeyError, TypeError, AttributeError, ValueError) as e:
        raise PlannerRefused('STREAM_LOG_CORRUPT: %s holds a malformed event (%s: %s): refusing to select' % (p, type(e).__name__, e))
    st['log_bytes'] = size
    return st, size


def _all_states(store_root):
    out = []
    for d in _stream_dirs(store_root):
        st, _ = load_stream(d)
        if st is not None:
            out.append((d, st))
    return out


def _write_cursor(d, st):
    """CURSOR.json, stamped, atomically (tmp + fsync + rename), only when it differs."""
    p = os.path.join(d, 'CURSOR.json')
    data = (json.dumps(common.stamp(dict(st)), indent=1, sort_keys=True) + '\n').encode()
    try:
        with open(p, 'rb') as f:
            if f.read() == data:
                return
    except OSError:
        pass
    tmp = p + '.tmp'
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    try:
        os.write(fd, data)
        os.fsync(fd)
    finally:
        os.close(fd)
    os.replace(tmp, p)


def rebuild_cursor(d):
    """Verify the whole log and rewrite CURSOR.json from it (the operator's repair step and the tests' reproduction check)."""
    p = os.path.join(d, 'STREAM.jsonl')
    data = _read_bytes(p)
    st = replay(_parse_chain(p, data, '0' * 64, 0))
    st['log_bytes'] = len(data)
    _write_cursor(d, st)
    return st


def _append(store_root, sid, items):
    """Append [(kind, data)] to one stream log under the seed lock; returns the new state. Cost: the checkpoint plus the tail
    since it, never the whole log (the checkpoint is rewritten after every append)."""
    d = os.path.join(_streams_root(store_root), sid[:16])
    p = os.path.join(d, 'STREAM.jsonl')
    with seed_lock(store_root):
        new = not os.path.lexists(p)
        os.makedirs(d, mode=0o700, exist_ok=True)
        st, size = (None, 0) if new else load_stream(d)
        st = st or dict(_new_state(), log_bytes=0)
        prev, seq = st['head'], st['events']
        lines = []
        for kind, data in items:
            seq += 1
            e = dict(data, seq=seq, kind=kind, prev=prev, at=common.utcnow())
            e['sha256'] = prev = common.sha256_obj(e)
            _apply(st, e)
            lines.append(json.dumps(e, sort_keys=True) + '\n')
        blob = ''.join(lines).encode()
        fd = os.open(p, os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o600)
        try:
            os.write(fd, blob)
            os.fsync(fd)
        finally:
            os.close(fd)
        if new:
            dfd = os.open(d, os.O_RDONLY)
            try:
                os.fsync(dfd)
            finally:
                os.close(dfd)
        st['log_bytes'] = size + len(blob)
        _write_cursor(d, st)
    return st


def world_identity(rec):
    """L, the labelled structural projection of a factory-plan record (analysis section B.3): service count, entries, async
    provider, every WorldSpec edge (from, to, kind, retry, timeout, backoff), datastores (name, kind, services), queues and the
    per-call worst latency. Equal L = the same world apart from seed, generator SHA and bundle framing. Limits: labelled, so
    two isomorphic but relabelled worlds count as distinct; workload parameters are not part of it (they are part of the
    experiment identity)."""
    a = rec.get('amplification') or {}
    comp = rec.get('composition') or {}
    return common.sha256_obj({
        'n': comp.get('services'), 'entries': sorted(comp.get('entry_services') or []), 'prov': comp.get('async_provider'),
        'edges': sorted((e['from'], e['to'], e['kind'], e.get('retry_count'), e.get('timeout_ms'), e.get('backoff_ms'))
                        for e in a.get('world_edges') or []),
        'ds': sorted((d['name'], d['kind'], tuple(sorted(d.get('services') or []))) for d in a.get('datastores') or []),
        'q': sorted((q['queue'], q['producer'], q['consumer']) for q in a.get('queue_links') or []),
        'lat': sorted((c['caller'], c['target'], c.get('worst_latency_ms')) for c in a.get('calls') or [])})


def identity_scope(cid, block):
    """What a duplicate is scoped to: the release generator and the cluster (the campaign id's uid prefix). A new release
    or a new cluster never inherits 'already used' structures."""
    return {'generator_sha': block.get('generator_sha'), 'cluster': cid.split('/')[1] if cid.count('/') >= 2 else cid}


def scoped_world_identity(scope, world_id):
    return common.sha256_obj({'scope': scope, 'world': world_id})


def experiment_identity(family, world_id, choice, scope=None, rec=None):
    """World identity + release/cluster scope + scenario version + target placement + fault parameters + the world's
    workload (healthy load profile and executed episode traffic) + the F04 world overrides."""
    if family in COMPOUNDS:
        scen = [COMPOUNDS[family]['id'], COMPOUNDS[family]['scenario']]
        members = list(zip(COMPOUNDS[family]['members'], choice.get('members') or []))
    else:
        scen = [family, (choice.get('executor_contract') or {}).get('scenario_identity')
                or scenario_identity(family).get('scenario_identity') or 'E2']
        members = [(family, choice)]
    rec = rec or {}
    return common.sha256_obj({'world': world_id, 'scope': scope, 'scenario': scen, 'world_overrides': choice.get('world_overrides'),
                              'workload': {'load_profile': rec.get('load_profile'), 'episode_traffic': rec.get('episode_traffic')},
                              'targets': [[m, ch['fact']['service'], ch['fact'].get('slot') or '', ch.get('params')] for m, ch in members]})


def _proc_start(pid):
    """The kernel start time of a process (field 22 of /proc/<pid>/stat), or None where unavailable."""
    try:
        with open('/proc/%d/stat' % pid) as f:
            return int(f.read().rsplit(')', 1)[1].split()[19])
    except (OSError, ValueError, IndexError):
        return None


def _lease():
    import socket
    now = time.time()
    return {'pid': os.getpid(), 'host': socket.gethostname(), 'proc_start': _proc_start(os.getpid()), 'at': round(now, 3),
            'expires_at': round(now + LEASE_S, 3)}


def _lease_live(lease):
    """Is the holder of a reservation still alive? Same host: its process exists (and started when the lease says). Another
    host: until the lease expires. No lease (a v1 reservation): not live."""
    import socket
    if not isinstance(lease, dict) or not isinstance(lease.get('pid'), int):
        return False
    if lease.get('host') != socket.gethostname():
        return isinstance(lease.get('expires_at'), (int, float)) and time.time() < lease['expires_at']
    try:
        os.kill(lease['pid'], 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        pass
    ps = _proc_start(lease['pid'])
    return lease.get('proc_start') is None or ps is None or ps == lease['proc_start']


def _mine(res, holder):
    lease = res.get('lease') or {}
    return res.get('holder') == holder and lease.get('pid') == os.getpid()


def _used_identities(store_root, holder):
    """(experiment identities consumed or reserved by another live plan, {scoped world identity: episode})."""
    exp, worlds = set(), {}
    for _, st in _all_states(store_root):
        for c in st['consumed'].values():
            if c.get('experiment_identity'):
                exp.add(c['experiment_identity'])
            if c.get('scoped_world_identity'):
                worlds.setdefault(c['scoped_world_identity'], c.get('episode_id'))
        for r in st['reserved'].values():
            if r.get('experiment_identity') and not _mine(r, holder) and _lease_live(r.get('lease')):
                exp.add(r['experiment_identity'])
    return exp, worlds


def _stream_pick(family, cid, regimes, judge, planner_fn, exe, store_root, n, persist, holder, basis, max_batches, rejected,
                 tag=False):
    """The stream rule shared by single families and compounds. regimes: [{'regime', 'start', 'ceiling', 'block', 'wd'}].
    Order: keys still reserved by this holder or by a holder that is no longer alive (re-offered), then queued
    host-dependent rejections, then up to max_batches rounds of fresh batches (one per regime per round, from each cursor).
    A key reserved by another live holder is never re-offered. Returns (stream dict, index, key, seed, rec, why, choice)."""
    prefix = cid.rsplit('/', 1)[1].lower()
    consumed = consumed_seeds(store_root)
    used_exp, used_worlds = _used_identities(store_root, holder)
    for r in regimes:
        r['sid'] = stream_id(cid, r['regime'], r['start'])
        r['scope'] = identity_scope(cid, r['block'])
        d = os.path.join(_streams_root(store_root), r['sid'][:16])
        with seed_lock(store_root, create=persist):
            st, _ = load_stream(d)
        opened = {'stream_id': r['sid'], 'campaign_id': cid, 'family': family, 'regime': r['regime'], 'start': r['start'],
                  'version': STREAM_VERSION}
        if st is None:
            if persist:
                st = _append(store_root, r['sid'], [('OPENED', opened)])
            else:
                st = _new_state()
                _apply(st, dict(opened, kind='OPENED'))
        r['state'] = st
        r['before'] = st['next_index']

    def commit(r, items):
        if not items:
            return
        if not persist:
            for k, d in items:
                _apply(r['state'], dict(d, kind=k))
            return
        r['state'] = _append(store_root, r['sid'], items)
        tr = r['state']['transient']
        drops = [('DROPPED', {'index': int(i), 'seed': t['seed'], 'why': 'STALE_TRANSIENT: %d host-dependent re-checks' % t['tries']})
                 for i, t in sorted(tr.items(), key=lambda x: int(x[0])) if t['tries'] >= TRANSIENT_RETRIES]
        over = len(tr) - len(drops) - TRANSIENT_QUEUE_MAX
        if over > 0:
            left = [i for i in sorted(tr, key=int) if tr[i]['tries'] < TRANSIENT_RETRIES]
            drops += [('DROPPED', {'index': int(i), 'seed': tr[i]['seed'],
                                   'why': 'STALE_TRANSIENT: re-check queue full (%d)' % TRANSIENT_QUEUE_MAX}) for i in left[:over]]
        if drops:
            r['state'] = _append(store_root, r['sid'], drops)

    def run_group(r, indices, origin):
        cands = [(i, '%s.%d' % (prefix, i)) for i in indices]
        cands = [(i, k, cm.entry_seed(cid, k)) for i, k in cands]
        gen = [s for _, _, s in cands if s not in consumed]
        recs = planner_fn(exe, r['block'], gen, r['wd']) if gen else {}
        items = []
        for i, key, seed in cands:
            base = {'index': i, 'key': key, 'seed': seed, 'basis': basis}
            if seed in consumed:
                items.append(('JUDGED', dict(base, verdict='CONSUMED', reason_class='static', category='consumed',
                                             reason='seed already consumed')))
                if origin == 'reserved':
                    items.append(('RELEASED', {'index': i, 'seed': seed, 'holder': None, 'why': 'seed already consumed'}))
                continue
            ok, why, choice, rec = judge(recs.get(seed, {'error': 'no planner output'}), seed, r)
            wid = None if rec.get('error') else world_identity(rec)
            if ok:
                eid = experiment_identity(family, wid, choice, r['scope'], rec)
                if eid in used_exp:
                    why = ('already consumed experiment, or reserved by a live plan (world %s, same release, cluster, scenario, '
                           'workload, targets and parameters)' % wid[:16])
                    items.append(('JUDGED', dict(base, verdict='DUPLICATE', reason_class='static', category='duplicate', reason=why,
                                                 world_identity=wid, experiment_identity=eid)))
                    if origin == 'reserved':
                        items.append(('RELEASED', {'index': i, 'seed': seed, 'holder': None, 'why': 'duplicate experiment'}))
                    rejected.append({'key': key, 'seed': seed, 'why': ('%s [%s]' % (why, r['regime'])) if tag else why})
                    continue
                swid = scoped_world_identity(r['scope'], wid)
                items.append(('JUDGED', dict(base, verdict='ELIGIBLE', reason_class='static', category='eligible', reason=why[:300],
                                             world_identity=wid, experiment_identity=eid)))
                items.append(('RESERVED', {'index': i, 'key': key, 'seed': seed, 'holder': holder, 'lease': _lease() if persist else None,
                                           'world_identity': wid, 'scoped_world_identity': swid, 'experiment_identity': eid,
                                           'fold': fold(seed), 'same_world_as': used_worlds.get(swid),
                                           'world_bundle_sha256': rec.get('world_bundle_sha256')}))
                commit(r, items)
                return i, key, seed, rec, why, choice
            cls = 'host' if any(m in why for m in TRANSIENT_REASONS) else 'static'
            items.append(('JUDGED', dict(base, verdict='INELIGIBLE', reason_class=cls, category=reason_category(why), reason=why[:300],
                                         world_identity=wid)))
            if origin == 'reserved':
                items.append(('RELEASED', {'index': i, 'seed': seed, 'holder': None, 'why': 're-judged ineligible: %s' % why[:200]}))
            rejected.append({'key': key, 'seed': seed, 'why': ('%s [%s]' % (why, r['regime'])) if tag else why})
        commit(r, items)
        return None

    def empty(r):
        b = r['state']['basis'].get(basis) or {}
        return not b.get('eligible') and b.get('static', 0) >= STRUCTURAL_MIN_JUDGED

    for origin in ('reserved', 'transient'):
        for r in regimes:
            pool = r['state'][origin]
            idx = sorted(int(i) for i, x in pool.items()
                         if origin != 'reserved' or _mine(x, holder) or not _lease_live(x.get('lease')))
            if idx:
                got = run_group(r, idx, origin)
                if got:
                    return (r,) + got
    for _ in range(max_batches):
        live = [r for r in regimes if r['state']['next_index'] <= r['ceiling'] and not empty(r)]
        if not live:
            break
        for r in live:
            lo = r['state']['next_index']
            got = run_group(r, range(lo, min(lo + n, r['ceiling'] + 1)), 'fresh')
            if got:
                return (r,) + got
    return None, None, None, None, None, None, None


def _stream_refusal(family, regimes, store_root, persist, basis, rejected, extra=''):
    """The explicit refusal (with statistics) when no regime of the stream offered an eligible key in this invocation."""
    stats = []
    for r in regimes:
        st = r['state']
        b = st['basis'].get(basis) or {}
        judged = sum(b.values())
        stats.append({'regime': r['regime'], 'stream_id': r['sid'][:16], 'keys_judged_this_invocation_from': r['before'],
                      'next_index': st['next_index'], 'ceiling': r['ceiling'], 'judged_under_this_basis': judged,
                      'eligible_under_this_basis': b.get('eligible', 0), 'static': b.get('static', 0), 'host': b.get('host', 0),
                      'measured_eligibility': round(b.get('eligible', 0) / judged, 4) if judged else None,
                      'transient_queue': len(st['transient']), 'categories': dict(st['categories']),
                      'exhausted': st['next_index'] > r['ceiling'],
                      'structurally_empty': not b.get('eligible') and b.get('static', 0) >= STRUCTURAL_MIN_JUDGED})
    if all(s['exhausted'] and not s['transient_queue'] for s in stats):
        code = 'STREAM_EXHAUSTED'
        msg = ('every key index of the %s stream up to its stated ceiling has been judged (%s); no further world exists under '
               'this campaign id' % (family, ', '.join('%s <= %d' % (s['regime'], s['ceiling']) for s in stats)))
    elif all(s['exhausted'] or s['structurally_empty'] for s in stats):
        code = 'STREAM_STRUCTURALLY_EMPTY'
        msg = ('%s has measured eligibility 0 over >= %d release-deterministic judgments in every open regime (%s): the contract '
               'cannot be met by worlds of these regimes under this release, policy and rule' % (
                   family, STRUCTURAL_MIN_JUDGED, ', '.join('%s %d judged' % (s['regime'], s['static']) for s in stats)))
    else:
        code = 'STREAM_NO_ELIGIBLE_IN_BATCHES'
        msg = ('no eligible %s world among %d candidates judged in this invocation (%s)%s; the stream continues from %s on the '
               'next invocation. First reasons: %s' % (
                   family, len(rejected),
                   '; '.join('%s keys %d..%d: %d judged under this basis, %d eligible, %d release-deterministic, %d host-dependent '
                             '(queue %d)' % (s['regime'], s['keys_judged_this_invocation_from'], s['next_index'] - 1,
                                             s['judged_under_this_basis'], s['eligible_under_this_basis'], s['static'], s['host'],
                                             s['transient_queue']) for s in stats),
                   extra, ', '.join('%s %d' % (s['regime'], s['next_index']) for s in stats),
                   '; '.join('%s: %s' % (x['key'], x['why']) for x in rejected[:4])))
    if persist:
        for r, s in zip(regimes, stats):
            items = [('REFUSED', {'code': code, 'stats': s})]
            if s['exhausted'] and not r['state']['exhausted']:
                items.append(('EXHAUSTED', {'next_index': s['next_index'], 'ceiling': s['ceiling']}))
            _append(store_root, r['sid'], items)
    raise StreamRefused(code, msg, {'family': family, 'regimes': stats})


def _ceilings(regime_starts):
    """[(regime, start, ceiling)]: a regime whose keys are followed by another regime's range ends just before it, so the
    disjoint key ranges of independent compounds (1..100000 small_sparse, 100001.. small_dense) never meet."""
    out = []
    for j, (rg, start) in enumerate(regime_starts):
        nxt = [s for _, s in regime_starts if s > start]
        out.append((rg, start, (min(nxt) - 1) if nxt else INDEX_CEILING))
    return out


def stream_basis(block, policy):
    return '%s|%s|%s' % (str(block.get('generator_sha') or '')[:12], common.sha256_obj(policy)[:16], RULES_SHA256[:16])


def release_seed(store_root, selection, why):
    """A plan refused before its runner GO: RELEASED for the selection's reservation (only if this holder still holds it and
    the seed is not consumed); the key is not re-offered. A selection without a persisted stream is a no-op."""
    s = (selection or {}).get('stream') or {}
    if not s.get('persisted'):
        return False
    d = os.path.join(_streams_root(store_root), s['stream_id'][:16])
    with seed_lock(store_root):
        st, _ = load_stream(d)
        res = (st or {}).get('reserved', {}).get(str(s['index']))
        if not res or res.get('holder') != s.get('holder'):
            return False
        _append(store_root, s['stream_id'], [('RELEASED', {'index': s['index'], 'seed': selection['seed'], 'holder': s['holder'],
                                                           'why': str(why)[:300]})])
    return True


def campaign_item(run_dir):
    """(campaign directory, item key) of a campaign attempt's run directory (<campaign>/episodes/<key>/a<n>/run), else None."""
    if not isinstance(run_dir, str):
        return None
    parts = os.path.normpath(os.path.abspath(run_dir)).split(os.sep)
    if len(parts) < 5 or parts[-1] != 'run' or not re.match(r'^a[0-9]+$', parts[-2]) or parts[-4] != 'episodes':
        return None
    return os.sep.join(parts[:-4]) or os.sep, parts[-3]


def _approval_unexpired(doc, now):
    try:
        return (time.time() if now is None else now) < calendar_epoch(doc['expires_at'])
    except (KeyError, TypeError, ValueError):
        return False


def calendar_epoch(iso):
    import calendar
    return calendar.timegm(time.strptime(iso, '%Y-%m-%dT%H:%M:%SZ'))


def seed_go_problems(store_root, seed, approval=None, run_dir=None, now=None):
    """Why the runner GO must not consume this seed (caller holds seed_lock): any earlier record holds it (ledger, stream
    CONSUMED, or a started run directory). Every unreadable or malformed record is a refusal reason, never an exception.
    The one exception is a bounded retry inside ONE campaign item: approval = {'sha256', 'doc'} of the campaign approval
    the GO is based on, run_dir = <campaign>/episodes/<key>/a<n>/run; admitted only when the approval is unexpired, every
    earlier consumption (and every started run directory) of the seed is that same approval, campaign directory and item
    key, and their number is below the approval's max_attempts."""
    if not _is_seed(seed):
        return ['the spec seed %r is not a non-negative integer' % (seed,)]
    try:
        prior = {}
        for x in _ledger_lines(store_root):
            if x['seed'] == seed:
                prior[(x.get('episode_id'), x.get('run_dir'))] = x
        for _, st in _all_states(store_root):
            for c in st['consumed'].values():
                if c['seed'] == seed:
                    prior.setdefault((c.get('episode_id'), c.get('run_dir')), c)
        started = _started_runs(store_root).get(seed, [])
    except PlannerRefused as e:
        return ['the seed records cannot be read (%s)' % e]
    except OSError as e:
        return ['the seed records cannot be read (%s: %s)' % (type(e).__name__, e)]
    if not prior and not started:
        return []
    eps = sorted({str(k[0]) for k in prior}) or ['a started run directory']
    why = 'seed %s is already consumed by %s: a seed runs once (two plans of one seed never both run)' % (seed, ', '.join(eps))
    if not approval or not run_dir:
        return [why]
    item = campaign_item(run_dir)
    doc = approval.get('doc') if isinstance(approval.get('doc'), dict) else {}
    try:
        max_attempts = int(doc.get('max_attempts', 1))
    except (TypeError, ValueError):
        max_attempts = 1
    same = item is not None and all(x.get('campaign_approval_sha256') == approval.get('sha256') and
                                    (x.get('campaign_dir'), x.get('item_key')) == item for x in prior.values()) and \
        all(campaign_item(d) == item for d in started)
    if not same:
        return [why + ' (a campaign retry is admitted only for the same approval, campaign directory and item key)']
    if not _approval_unexpired(doc, now):
        return [why + ' (the campaign approval has expired)']
    if len(prior) >= max_attempts:
        return [why + ' (%d attempt(s) already consumed it; the approval allows max_attempts %d)' % (len(prior), max_attempts)]
    return []


def record_go_consumption(store_root, seed, episode_id, run_dir, campaign_approval_sha256=None):
    """CONSUMED, written at the runner GO before the GO file exists (caller holds seed_lock and has checked
    seed_go_problems): the stream that reserved the seed gets a chained CONSUMED event, and the legacy ledger a line. A seed
    no stream reserved (a plan made outside the stream) is recorded in the ledger only."""
    hit = None
    for _, st in _all_states(store_root):
        for i, r in st['reserved'].items():
            if r['seed'] == seed:
                hit = (st, int(i), r)
        if hit:
            break
    item = campaign_item(run_dir)
    rec = {'seed': seed, 'episode_id': episode_id, 'run_dir': run_dir, 'campaign_approval_sha256': campaign_approval_sha256,
           'campaign_dir': item[0] if item else None, 'item_key': item[1] if item else None}
    if hit:
        st, i, r = hit
        rec.update(stream=st['stream_id'][:16], index=i)
        _append(store_root, st['stream_id'], [('CONSUMED', dict(rec, key=r.get('key'), world_identity=r.get('world_identity'),
                                                                scoped_world_identity=r.get('scoped_world_identity'),
                                                                experiment_identity=r.get('experiment_identity')))])
    _ledger_append(store_root, dict(rec, reason='runner GO (planner.record_go_consumption, before the GO file)', at=common.utcnow()))
    return rec


def ledger_consumed_without_go(store_root):
    """Read-only: ledger consumptions with a run directory whose runner GO file does not exist (a failure between CONSUMED
    and the GO file), streamed or ledger-only alike. Unreadable ledger: PlannerRefused."""
    return [{'seed': x['seed'], 'episode_id': x.get('episode_id'), 'run_dir': x['run_dir'], 'stream': x.get('stream')}
            for x in _ledger_lines(store_root)
            if isinstance(x.get('run_dir'), str) and not os.path.lexists(os.path.join(x['run_dir'], 'OPERATOR-GO.json'))]


def stream_report(store_root):
    """Read-only: every stream's cursor, verdicts, eligibility, queue, reservations, consumption (incl. CONSUMED without a GO
    file), duplicates and world diversity, each log's WHOLE hash chain verified (the GO and selection paths verify only the
    checkpoint boundary and the tail). Never writes (no lock file is created)."""
    out = []
    for d in _stream_dirs(store_root):
        p = os.path.join(d, 'STREAM.jsonl')
        try:
            data = _read_bytes(p)
            st = replay(_parse_chain(p, data, '0' * 64, 0))
            st['log_bytes'] = len(data)
        except (PlannerRefused, KeyError, TypeError, AttributeError, ValueError) as e:
            out.append({'dir': d, 'status': 'CORRUPT', 'error': str(e)})
            continue
        cur_ok = _checkpoint(d, st['log_bytes']) == json.loads(json.dumps(st))
        worlds = [c.get('world_identity') for c in st['consumed'].values() if c.get('world_identity')]
        no_go = [c['episode_id'] for c in st['consumed'].values()
                 if c.get('run_dir') and not os.path.lexists(os.path.join(c['run_dir'], 'OPERATOR-GO.json'))]
        elig = sum(b['eligible'] for b in st['basis'].values())
        judged = sum(sum(b.values()) for b in st['basis'].values())
        status = 'EXHAUSTED' if st['exhausted'] else ('STRUCTURALLY_EMPTY' if any(
            not b['eligible'] and b['static'] >= STRUCTURAL_MIN_JUDGED for b in st['basis'].values()) else 'OPEN')
        out.append({'dir': d, 'stream_id': st['stream_id'], 'campaign_id': st['campaign_id'], 'family': st['family'],
                    'regime': st['regime'], 'start': st['start'], 'next_index': st['next_index'], 'status': status,
                    'judged': st['judged'], 'verdicts': st['verdicts'], 'measured_eligibility': round(elig / judged, 4) if judged else None,
                    'reserved': sorted(int(i) for i in st['reserved']),
                    'reserved_live': sorted(int(i) for i, r in st['reserved'].items() if _lease_live(r.get('lease'))),
                    'transient_queue': len(st['transient']),
                    'consumed': len(st['consumed']), 'consumed_without_go': no_go, 'duplicates_skipped': st['verdicts'].get('DUPLICATE', 0),
                    'distinct_consumed_worlds': len(set(worlds)), 'same_world_selections': st['same_world'],
                    'released': st['released'], 'dropped': st['dropped'], 'refusals': st['refusals'], 'cursor_checkpoint_current': cur_ok,
                    'events': st['events']})
    return out


def candidate_seeds(cluster_uid, family, skip, n=CANDIDATES, start=1):
    cid = campaign_id(cluster_uid, family)
    out = []
    for i in range(start, start + 10 * n):
        key = '%s.%d' % (family.lower(), i)
        s = cm.entry_seed(cid, key)
        if s not in skip:
            out.append((key, s))
        if len(out) == n:
            break
    return cid, out


def world_block(release_candidate, image_repository, image_digest, authority):
    """The episode.world block every candidate shares (only the seed differs): the release generator, the approved
    runtime image, and the judge authority's deployment profile."""
    d = common.read_json(authority)['deployment']
    return {'arena_image_digest': image_digest, 'arena_image_repository': image_repository,
            'cluster_cpu_milli': d['cluster_cpu_milli'], 'cluster_memory_mib': d['cluster_memory_mib'], 'cluster_pods': d['cluster_pods'],
            'generation_config_version': 'v4', 'generator_sha': release_candidate['source']['revision'], 'load_profile': 'HEALTHY_LOW',
            'profile_name': d['profile_name'], 'regime': 'small_sparse', 'seed': 0, 'world_schema_version': 'v1'}


def run_planner(exe, block, seeds, workdir, sh=subprocess.run):
    path = os.path.join(workdir, 'world-block.json')
    with open(path, 'w') as f:
        json.dump(block, f, sort_keys=True)
    argv = [exe, '-world', path, '-episode-prefix', 'ep-plan']
    for s in seeds:
        argv += ['-seed', str(s)]
    p = sh(argv, capture_output=True, text=True, env={'PATH': '/usr/bin:/bin', 'HOME': os.environ.get('HOME', '/tmp')})
    if p.returncode != 0:
        raise PlannerRefused('factory-plan failed: %s' % (p.stderr or '')[-300:])
    return {r['seed']: r for r in (json.loads(ln) for ln in p.stdout.splitlines() if ln.strip())}


# ---------------------------------------------------------------- the rule
def front_door_rps(rec):
    """(rps, explanation) the executor will drive at the world's front door, or (None, why). The executor deploys an E2
    episode at the scenario's steady plan rate clamped to the world's execution capacity, not at the world's own
    load-profile rate (ep-5e00006a5e5e5e5e5e5e: load profile 1.03 rps, executed 4 rps, guard abort at 4.08 rps)."""
    et = rec.get('episode_traffic') or {}
    if et.get('error') or not et.get('effective_milli_rps'):
        return None, et.get('error') or 'the planner reported no episode traffic'
    lp = ((rec.get('load_profile') or {}).get('target_milli_rps') or 0) / 1000.0
    ep = et['effective_milli_rps'] / 1000.0
    return max(lp, ep), 'plan %s rps clamped to %.2f rps by %s' % (et.get('planned_rps'), ep, et.get('limiting_cause') or 'capacity')


def traffic_projection(rec, rps):
    """Projected guard-visible load of one episode of this world at the executed front-door rate (None: no model)."""
    a = rec.get('amplification') or {}
    if a.get('error') or not isinstance(a.get('http_per_request'), (int, float)):
        return None
    internal = rps * a['http_per_request']
    cumulative = internal * EPISODE_HTTP_SECONDS
    return {'internal_peak_rps': round(internal * INTERNAL_PEAK_FACTOR, 2), 'cumulative_http': round(cumulative),
            'trace_spans': round(cumulative * SPANS_PER_HTTP)}


def _queue_bound(rec, svc, rps, ceiling):
    """None when every queue consumed by svc stays bounded with its consumption fully stopped for the fault window, else
    the reason: backlog lambda x FAULT_WINDOW_S <= TRAFFIC_SHARE x the guard queue ceiling, and it drains within
    RECOVERY_GRACE_S at the consumer's spare rate (1000 / service_ms - lambda)."""
    for q, v in sorted(((rec.get('amplification') or {}).get('queues') or {}).items()):
        if v.get('consumer') != svc:
            continue
        lam = rps * float(v.get('records_per_request') or 0)
        mu = 1000.0 / float(v['service_ms']) if v.get('service_ms') else 0.0
        backlog = lam * FAULT_WINDOW_S
        if backlog > ceiling * TRAFFIC_SHARE:
            return 'its queue %s could hold %.0f records if consumption stopped (limit %.0f of the %.0f guard ceiling)' % (
                q, backlog, ceiling * TRAFFIC_SHARE, ceiling)
        if backlog and (mu <= lam or backlog / (mu - lam) > RECOVERY_GRACE_S):
            return 'its queue %s would not drain within the %d s recovery grace (%.0f records at %.2f/s spare)' % (
                q, RECOVERY_GRACE_S, backlog, max(0.0, mu - lam))
    return None


def _fact_problem(family, f, rec, rps, scale, lim):
    """None when this target fact satisfies the family's safety and observability rule, else the reason."""
    spec = FAMILIES[family]
    lp = spec.get('latency_param')
    if lp:
        lat, worst, tmo = spec['params'][lp], float(f.get('worst_call_latency_ms') or 0), int(f.get('min_caller_timeout_ms') or 0)
        if not tmo or lat + worst >= tmo:
            return '%s %s: %d ms + worst healthy call %.0f ms is not below its callers\' %d ms timeout' % (
                f['service'], f.get('slot') or '', lat, worst, tmo)
    if family in ('F07', 'F08'):
        q = (((rec.get('amplification') or {}).get('slot_queues') or {}).get(f['service']) or {}).get(f.get('slot') or '')
        v = ((rec.get('amplification') or {}).get('queues') or {}).get(q or '') or {}
        msgs = rps * float(v.get('records_per_request') or 0) * FAULT_WINDOW_S
        if not q:
            return '%s %s: no world queue is bound to the slot' % (f['service'], f.get('slot'))
        if msgs < MIN_TARGET_OPS:
            return '%s %s: only %.0f messages on %s in the fault window (an effect needs %d)' % (f['service'], f['slot'], msgs, q, MIN_TARGET_OPS)
    else:
        ops = float(f.get('expected_rps') or 0) * scale * FAULT_WINDOW_S
        if ops < MIN_TARGET_OPS:
            return '%s: only %.0f requests in the fault window at the executed rate (an effect needs %d)' % (f['service'], ops, MIN_TARGET_OPS)
    if family == 'F02':
        # the executor's L2 screen (B x A x stress < internal ceiling) evaluated on the predicted baseline with the rule's
        # raise-only floors: a world that cannot pass L2 even at the floor is never offered
        a, st = f02_mta1.RULE['amplification']['a_floor']['value'], f02_mta1.RULE['stress_floor']['value']
        b = rps * float((rec.get('amplification') or {}).get('http_per_request') or 0)
        cap = float(lim.get('guard.ceilings.internal', 300))
        if b * a * st >= cap:
            return 'F02 L2 at the floor: baseline %.1f rps x A %.2f x stress %.2f = %.1f >= %.0f rps' % (b, a, st, b * a * st, cap)
    if family == 'F04':
        _, probs = f04_bounded_lock.derive(f, rec, rps, scale)
        if probs:
            return '%s: %s' % (f['service'], '; '.join(probs))
    why = _queue_bound(rec, f['service'], rps, float(lim.get('guard.ceilings.queue', 500)))
    if why and family not in ('F01', 'F03'):
        return '%s: %s' % (f['service'], why)
    return None


def traffic_share(family):
    """Projected-load budget share: 2/3 for live-verified families, UNVERIFIED_TRAFFIC_SHARE for the rest (uncertainty)."""
    return TRAFFIC_SHARE if family in LIVE_VERIFIED_FAMILIES else UNVERIFIED_TRAFFIC_SHARE


def judge_candidate(family, rec, policy, store_root, host, accept_balloon_risk=False, f02_route=None):
    """(ok, reason, choice): one candidate world under the published rule; reasons are for a human. f02_route 'A': F02 as the
    ordinary E2 behind the release gate (rules/f02_path_a.py: the executed front door, no v8 overlay); else Path B."""
    spec = FAMILIES[family]
    lim = safety_policy.effective_limits(policy)['limits']
    if rec.get('error'):
        return False, 'the world could not be generated (%s)' % rec['error'][:120], None
    lp = rec.get('load_profile') or {}
    if lp.get('eligibility') != 'ELIGIBLE':
        return False, 'its healthy load profile is not eligible (%s)' % (lp.get('ineligible_reason') or lp.get('eligibility')), None
    if rec.get('static_admission_error'):
        return False, 'the executor would refuse to deploy it (%s)' % rec['static_admission_error'][:140], None
    facts = [f for f in rec.get('target_facts') or [] if f.get('fault_family') == spec['fact']]
    if not facts:
        return False, 'it has no %s target for %s' % (spec['fact'].lower().replace('_', ' '), family), None
    ceiling = float(lim.get('guard.ceilings.ingress', 3.0))
    rps, why = front_door_rps(rec)
    if rps is None:
        return False, 'its executed front-door rate is unknown (%s)' % why, None
    v8 = None
    if family == 'F02' and f02_route != 'A':
        # every F02 factory-run is a version-8 E2 on this release (rules/f02_path_b.py): its front door is the world's
        # load-profile plan (v2FrontDoor -> WithFactoryLoadTraffic, LoadProfileSpec). Judge at the larger of that rate and the
        # current projection; a world without a v8 plan, or above the release's 3.0 rps v8 bound, is refused.
        v8, why8 = f02_path_b.v8_front_door_rps(rec)
        if v8 is None:
            return False, 'its F02 v8 front-door rate is unknown or refused (%s)' % why8, None
        rps, why = max(rps, v8), '%s; %s' % (why, why8)
    if rps > ceiling * INGRESS_SHARE:
        return False, 'its front door would carry %.2f rps (%s), too close to the %.1f rps guard ceiling (limit %.2f)' % (
            rps, why, ceiling, ceiling * INGRESS_SHARE), None
    proj = traffic_projection(rec, rps)
    if proj is None:
        return False, 'its request amplification is unknown (the planner reported none)', None
    for k, key, label in (('internal_peak_rps', 'guard.ceilings.internal', 'internal HTTP peak %.1f rps'),
                          ('cumulative_http', 'guard.ceilings.cumulative', 'cumulative HTTP %.0f requests'),
                          ('trace_spans', 'guard.ceilings.trace', 'trace volume %.0f spans')):
        c = float(lim.get(key) or 0)
        share = traffic_share(family)
        if not c or proj[k] > c * share:
            return False, 'its projected %s exceeds %.0f%% of the guard ceiling %.0f' % (label % proj[k], share * 100, c), None
    lp_rps = (lp.get('target_milli_rps') or 0) / 1000.0
    scale = (rps / lp_rps) if lp_rps else 0.0   # facts' expected_rps are at the load-profile rate
    problems, f = [], None
    for cand in facts:
        p = _fact_problem(family, cand, rec, rps, scale, lim)
        if not p:
            f = cand
            break
        problems.append(p)
    if f is None:
        return False, 'no %s target passes the family rule (%s)' % (family, '; '.join(problems[:3])), None
    services = (rec.get('composition') or {}).get('services') or 0
    # select with a margin so the chosen world still fits when the preflight re-probes the host minutes later
    margin_host = dict(host, mem_available_gib=host['mem_available_gib'] - SELECTION_MARGIN_GIB)
    sa = rec.get('static_admission') or {}
    cap = hc.admit(services, policy, store_root, host=margin_host, accept_balloon_risk=accept_balloon_risk,
                   requested_memory_mib=sa.get('requested_memory_mib'), requested_cpu_milli=sa.get('requested_cpu_milli'))
    if cap['status'] != hc.VERIFIED:
        return False, 'it does not fit this host (%d services): %s' % (services, cap['reason']), None
    topic = None
    if spec.get('topic'):
        topic = (((rec.get('amplification') or {}).get('slot_queues') or {}).get(f['service']) or {}).get(f.get('slot'))
    return True, 'eligible: %d services, front door %.2f rps, target %s%s, projected %.1f GiB, %.0f HTTP / %.0f spans' % (
        services, rps, f['service'], (' slot ' + f['slot']) if f.get('slot') else '', cap['world_projected_gib'],
        proj['cumulative_http'], proj['trace_spans']), {
        'fact': f, 'actuator': spec['actuator'], 'provider_kind': spec['kind'], 'params': dict(spec['params']), 'services': services,
        'front_door_rps': rps, 'capacity': cap, 'traffic': proj, 'topic': topic,
        'world_overrides': (f04_bounded_lock.derive(f, rec, rps, scale)[0]['world_overrides'] if family == 'F04' else None),
        'executor_contract': (f02_path_a.projection(rps) if f02_route == 'A' else f02_path_b.projection(v8, rps))
        if family == 'F02' else None}


def f06_problems(store_root, runtime_image=None, revision=None, nodes=None, nodes_required=False, cluster_uid=None):
    """(binding or None, problems): the DEF-010 bad-image records the operator produced with f06_image_verify.py after an
    approved build and load. Every value is re-checked: PASS verdicts, the recipe file's current sha256, the variant, the
    source revision and good image of this release, and every lab node holding both images. An executable admission
    passes nodes_required=True: without the lab's node names and kube-system UID there is nothing to check NODES-VERIFY
    against, so F06 is refused; the records-only precondition (catalogue, preview) keeps the default."""
    p = []
    d = os.path.join(store_root or '', F06_DIR)
    try:
        iv_raw = open(os.path.join(d, 'IMAGE-VERIFY.json'), 'rb').read()
        iv, nv = json.loads(iv_raw), common.read_json(os.path.join(d, 'NODES-VERIFY.json'))
    except (OSError, ValueError) as e:
        return None, ['no verified bad-deploy image on this lab (%s): build it from arena/Dockerfile.bad-deploy-v1 at the release '
                      'revision, load it on every node and record IMAGE-VERIFY/NODES-VERIFY under %s (an operator-approved '
                      'infrastructure step)' % (e.__class__.__name__, d)]
    import hashlib
    if iv.get('verdict') != 'PASS' or nv.get('verdict') != 'PASS':
        p.append('IMAGE-VERIFY %s / NODES-VERIFY %s (both must PASS)' % (iv.get('verdict'), nv.get('verdict')))
    if nv.get('image_verify_sha256') != hashlib.sha256(iv_raw).hexdigest():
        p.append('NODES-VERIFY was made from another IMAGE-VERIFY')
    if iv.get('recipe_sha256') != common.sha256_file(F06_RECIPE):
        p.append('the recipe sha256 %s is not the current arena/Dockerfile.bad-deploy-v1' % str(iv.get('recipe_sha256'))[:12])
    if iv.get('variant') != F06_VARIANT:
        p.append('variant %r is not %s' % (iv.get('variant'), F06_VARIANT))
    if revision and iv.get('source_revision') != revision:
        p.append('source revision %s is not the release revision %s' % (iv.get('source_revision'), revision))
    if runtime_image and iv.get('good_image') != runtime_image:
        p.append('good image %s is not the pinned runtime image %s' % (iv.get('good_image'), runtime_image))
    if nodes_required and not nodes:
        p.append(F06_NO_NODE_IDENTITY)
    elif nodes and sorted(nv.get('nodes') or {}) != sorted(nodes):
        p.append('NODES-VERIFY covers %s, the lab nodes are %s' % (sorted(nv.get('nodes') or {}), sorted(nodes)))
    # node names repeat across clusters (kind names them after the cluster): the record binds the cluster it was made on, and
    # an executable admission without the lab's kube-system UID (absent or unreadable) is refused, never a names-only check
    if nodes_required and not cluster_uid:
        p.append('the lab kube-system uid is unavailable, so NODES-VERIFY cannot be bound to this cluster (refused)')
    elif cluster_uid and nv.get('cluster_uid') != cluster_uid:
        p.append('NODES-VERIFY was made on the cluster with kube-system uid %s, this lab is %s' % (nv.get('cluster_uid'), cluster_uid))
    if p:
        return None, p
    bad = iv['bad_image']
    return {'bad_image': bad, 'bad_digest': bad.split('@', 1)[1], 'good_image': iv['good_image'], 'variant': iv['variant'],
            'recipe_sha256': iv['recipe_sha256'], 'source_revision': iv['source_revision']}, []


# Why the one-command path does not compile F02's sealed options (F02-MTA-1-BOOTSTRAP-AMENDMENT-DOSSIER section 6, release
# c4328fd): factory-run needs experiment-options.v2 for F02, and any options file makes the run a different E2 than every
# other family's factory-run E2 -- a load-profile front door instead of the default steady plan, an onset range that cannot
# reach the default's, and a phase policy recorded under another version. A release change or an explicit operator decision
# is required; nothing here compiles a divergent schedule.
F02_E2_PARITY = ('RELEASE_CHANGE_REQUIRED: the release accepts F02 in factory-run only under sealed '
                 'arena.episodeharness.experiment-options.v2, and any such file changes the E2 experiment the other families run '
                 '(arena-gate applyExperimentOptions -> v2FrontDoor and episodeSpec: the world load-profile front door instead of the '
                 'default 10 rps steady plan; checkExperiment: onset >= baseline_s + 60 s >= 180 s, while the default E2 onset '
                 'ranges over [120 s, 300 s]; phase_policy version arena.phase-policy.v2, not v1); the one-command path compiles '
                 'no options (F02-MTA-1-BOOTSTRAP-AMENDMENT-DOSSIER section 6)')


def f02_route(store_root):
    """'A' when F02 Path A (rules/f02_path_a.py: ordinary E2 behind the release gate) is adopted in the lab store, else 'B'
    (the historical route: Path B, V2-F02:E2v8/v1). Nothing is adopted on the installed release, so it is 'B' there."""
    approved = os.path.join(store_root, 'approved') if store_root else None
    # review r1 MINOR-4: Path A is the route only with its contract AND its lane control adopted (f02_lane.activation(A))
    return 'A' if approved and not f02_lane.activation(approved, path='A') else 'B'


def hold_problems(family, store_root, revision=None):
    """[] only when the family's governed lift verifies AND nothing else in the shared path still refuses it."""
    h = FAMILIES[family].get('hold')
    approved = os.path.join(store_root, 'approved') if store_root else None
    if not approved:
        return ['no lab store: the %s lift cannot be verified' % h]
    if family == 'F02':
        probs = f02_mta1.adoption(approved_root=approved)[1]
        if not probs and not f02_path_a.activation(approved) and f02_route(store_root) != 'A':
            # Path A adopted without its lane control (review r1 MINOR-4): never offered or planned
            return ['the %s lift verifies, but: Path A lane: %s' % (h, x) for x in f02_lane.activation(approved, path='A')]
        if not probs and f02_route(store_root) == 'A':
            # Path A adopted: F02 runs as the ORDINARY E2 V2-F02:E2/v1 behind the release's run-level gate, only on a
            # release that implements it; what remains is that release and the Path A lane's screen
            rt = f02_path_a.release_problem(revision or installed_release_revision(store_root), 'E2')
            if rt:
                return ['the %s lift verifies, but: %s' % (h, rt)]
            return ['the %s lift verifies, but: %s' % (h, x) for x in f02_lane.effective(store_root, approved, 'A')[2]]
        if not probs and not f02_path_b.activation(approved):
            # Path B adopted (the lift's decision carries f02_path_b.DECISION_LINE): F02 runs as the distinct contract
            # V2-F02:E2v8/v1, never as ordinary E2; what remains is the bootstrap lane's screen
            return ['the %s lift verifies, but: %s' % (h, x) for x in f02_path_b.effective(store_root, approved)[2]]
        rest = ['the FACTORY episode needs sealed experiment options carrying pre_injection_screen with a derived A '
                '(executor_config.build), and A needs >= %d MEASURED F02 amplification observations on the world regime '
                '(there are 0 V2 F02 episodes)' % f02_mta1.RULE['amplification']['min_evidence_n'], F02_E2_PARITY]
    else:
        probs = f04_bounded_lock.adoption(approved)
        if probs and not fi.f04_activation(approved)[1]:
            # no verified lift, but the catalog F04 route activates (family_inputs.f04_activation -> catalog.f04_route: an
            # in-force authorization listing F04 with the same bounded-lock rule digest); the four F04 refusals all consult
            # f04_activation, so nothing else is held
            return []
        # the four section-6 refusals (family_inputs.REFUSED_ACTUATORS, V2 admission's unqualified mechanism, the campaign
        # runner's SAFETY_BLOCKED, the executor approval env) all consult family_inputs.f04_activation: what remains is its
        # own problems (e.g. a decision without an operator name the executor accepts); [] only when all four activate
        rest = fi.f04_activation(approved)[1] if not probs else [
            'family_inputs.REFUSED_ACTUATORS, V2 admission (unqualified mechanism) and the campaign runner (SAFETY_BLOCKED) '
            'still refuse F-PG-LOCK-CONTENTION; lifting them is the reviewed change named in F04-BOUNDED-LOCK-READINESS',
            'the executor needs ARENA_FACTORY_F04_BOUNDED_LOCK_APPROVAL=<operator> for the episode']
    return ['HOLD_IN_FORCE %s: %s' % (h, x) for x in probs] + (['the %s lift verifies, but: %s' % (h, x) for x in rest] if not probs else rest)


def offer_problem(family, provider_opt_in=None, store_root=None, lab_identity=None, _member=False):
    """None when the family (or compound) is offered to this invocation, else the precise refusal. A scenario listed by an
    in-force catalog authorization (catalog.route) is also refused by its catalog checks (budget, cooldown, validity, ...);
    with no catalog authorization for the installed release nothing here changes. Members of a compound are judged by their
    own rules only (_member): a compound launch counts against the compound's catalog budget, never a member's."""
    cat = {'state': 'NONE', 'problems': []}
    if store_root and not _member:
        pb = fi.pending_build_problem((lab_identity or {}).get('revision') or installed_release_revision(store_root))
        if pb:
            return '%s is not offered: %s' % (family, pb)
        from . import catalog
        cat = catalog.route(store_root, family)
        if cat['state'] == catalog.REFUSED:
            return '%s is refused by the catalog authorization: %s' % (family, '; '.join(cat['problems']))
        co = catalog.catalog_only_problem(store_root, family, cat)
        if co:
            return '%s is not offered: %s' % (family, co)
    if family in COMPOUNDS:
        if COMPOUNDS[family].get('contract_hold'):
            return '%s %s is held: %s' % (family, COMPOUNDS[family]['id'], COMPOUNDS[family]['contract_hold'])
        if COMPOUNDS[family]['scenario'] in fi.VERSIONED_SCENARIOS:
            # the installed release's identity: the one the lab context loaded (lab_identity revision), else the store's
            rev = (lab_identity or {}).get('revision') or (installed_release_revision(store_root) if store_root else None)
            rt = fi.release_token_problem(COMPOUNDS[family]['scenario'], rev)
            if rt and cat['state'] != 'NONE':
                # the catalog's evidence-backed binding (catalog.RELEASE_BINDINGS), only under an in-force authorization
                from . import catalog
                acts = [FAMILIES[m]['actuator'] for m in COMPOUNDS[family]['members']]
                cwhy = catalog.token_problem(store_root, COMPOUNDS[family]['scenario'], acts, rev)
                rt = None if cwhy is None else '%s; %s' % (rt, cwhy)
            if rt:
                return '%s %s is not offered: %s' % (family, COMPOUNDS[family]['id'], rt)
            if COMPOUNDS[family].get('gate'):
                # DC-1 v2: the release must implement the gate for this token, and DC-1 v2 must be adopted (D-2) with the
                # Path A lane CLOSED (rules/f02_lane.dc1_effective)
                rt = fi.release_gate_problem(COMPOUNDS[family]['scenario'], rev)
                if rt:
                    return '%s %s is not offered: %s' % (family, COMPOUNDS[family]['id'], rt)
                dp = f02_lane.dc1_effective(store_root, os.path.join(store_root, 'approved') if store_root else None)[2]
                if dp:
                    return '%s %s is not offered: %s' % (family, COMPOUNDS[family]['id'], '; '.join(dp))
        why = [m + ': ' + w for m in COMPOUNDS[family]['members'] for w in [offer_problem(m, provider_opt_in, store_root, lab_identity,
                                                                                         _member=True)] if w]
        return ('%s %s needs every member offered: %s' % (family, COMPOUNDS[family]['id'], '; '.join(why))) if why else None
    if family not in FAMILIES:
        return 'unknown family %r (offered: %s)' % (family, ', '.join(sorted(FAMILIES) + sorted(COMPOUNDS)))
    spec = FAMILIES[family]
    if spec.get('hold'):
        hp = hold_problems(family, store_root, (lab_identity or {}).get('revision'))
        if hp:
            return '%s (%s) is held: %s' % (family, spec['actuator'], '; '.join(hp))
    if spec.get('needs_bad_image'):
        ident = dict(lab_identity or {})
        if lab_identity is not None:
            ident['nodes'] = ident.get('nodes')     # a live identity without node names is a missing identity, never a skip
        _, fp = f06_problems(store_root, nodes_required=lab_identity is not None, **ident)
        if fp:
            return 'F06 bad deploy (DEF-010): %s' % '; '.join(fp)
    if spec.get('provider'):
        if not provider_opt_in:
            return ('%s uses the provider actuator %s (IMPLEMENTED_UNVERIFIED: never executed against a real provider; V1 '
                    'results do not transfer): it runs only when you name yourself as its opt-in, --provider-opt-in <name>'
                    % (family, spec['actuator']))
        if not PROVIDER_OPT_IN_RE.match(provider_opt_in):
            return 'provider opt-in %r is not an operator name (%s)' % (provider_opt_in, PROVIDER_OPT_IN_RE.pattern)
    return None


def select(family, exe, block, policy, store_root, cluster_uid, workdir, host=None, accept_balloon_risk=False, n=CANDIDATES,
           planner_fn=run_planner, provider_opt_in=None, preview=False, lab_identity=None, reserve=None, max_batches=None):
    """The published rule for one family or compound, over the family's seed stream. preview=True evaluates a refused family
    read-only (readiness): the selection is marked preview_only with the refusal it is held by, write_inputs never accepts it,
    and only one batch is judged. reserve=<holder> (the one-command path) persists the stream: every judgment is recorded,
    the cursor advances, and the selected key is RESERVED for the holder before any input is written. Without it the stream
    is read, never written (offline tools on a read-only store)."""
    why = offer_problem(family, provider_opt_in, store_root, lab_identity)
    if why and not preview:
        raise PlannerRefused(why)
    if not preview and lab_identity is None and any(FAMILIES.get(m, {}).get('needs_bad_image') for m in
                                                    (COMPOUNDS[family]['members'] if family in COMPOUNDS else (family,))):
        # an executable selection of F06 (or a compound with it) is judged against the lab's nodes and kube-system UID;
        # without a lab identity offer_problem judged the records only (the preview rule), so it is refused here
        raise PlannerRefused('%s: %s' % (family, F06_NO_NODE_IDENTITY))
    persist = bool(reserve) and not preview
    mb = 1 if preview else (max_batches or MAX_BATCHES)
    if family in COMPOUNDS:
        sel = select_compound(family, exe, block, policy, store_root, cluster_uid, workdir, host, accept_balloon_risk, n, planner_fn,
                              reserve=reserve if persist else None, max_batches=mb)
        return dict(sel, preview_only=bool(why), held_by=why)
    host = host or hc.probe()
    route = f02_route(store_root) if family == 'F02' else None
    cid = campaign_id(cluster_uid, key_family(family, route))

    def judge(rec, seed, r):
        ok, why2, choice = judge_candidate(family, rec, policy, store_root, host, accept_balloon_risk, f02_route=route)
        if ok and choice.get('world_overrides'):
            # F04: the world lock_timeout is a generation input; regenerate with it and re-judge the overridden world
            ob = dict(block, world_overrides=choice['world_overrides'])
            r2 = planner_fn(exe, ob, [seed], workdir).get(seed, {'error': 'no planner output'})
            ok2, why3, ch2 = judge_candidate(family, r2, policy, store_root, host, accept_balloon_risk)
            # the regenerated world must realize the emitted edge policy, and re-derive the same overrides (idempotent)
            unreal = f04_bounded_lock.realized(r2, choice['world_overrides']) if ok2 else []
            if ok2 and not unreal and ch2.get('world_overrides') != choice['world_overrides']:
                unreal = ['its re-derived overrides differ from the ones it was generated with']
            if not ok2 or ch2['fact']['service'] != choice['fact']['service'] or unreal:
                return False, 'with its lock_timeout override the world no longer qualifies (%s)' % (
                    why3 if not ok2 else ('; '.join(unreal) if unreal else 'target moved')), None, rec
            return True, why3, dict(ch2, world_overrides=choice['world_overrides']), r2
        return ok, why2, choice, rec
    regimes = [{'regime': rg, 'start': st, 'ceiling': ce, 'block': block, 'wd': workdir}
               for rg, st, ce in _ceilings([(block.get('regime'), 1)])]
    rejected, basis = [], stream_basis(block, policy)
    with _select_lock(store_root, cid, persist):
        r, idx, key, seed, rec, why2, choice = _stream_pick(family, cid, regimes, judge, planner_fn, exe, store_root, n, persist,
                                                            reserve, basis, mb, rejected)
        if r is None:
            biggest = hc.max_services(policy, store_root, host=dict(host, mem_available_gib=host['mem_available_gib'] - SELECTION_MARGIN_GIB),
                                      accept_balloon_risk=accept_balloon_risk)
            _stream_refusal(family, regimes, store_root, persist, basis, rejected,
                            extra=' on this host (it admits at most %d services now)' % biggest)
    return {'schema': SCHEMA, 'rule': SELECTION_RULE, 'family': family, 'campaign_id': cid, 'key': key, 'seed': seed,
            'world_bundle_sha256': rec['world_bundle_sha256'], 'service_count': choice['services'], 'choice': choice,
            'explanation': why2, 'rejected': rejected[:REJECTED_KEEP], 'rejected_total': len(rejected), 'host': host,
            'preview_only': bool(why), 'held_by': why, 'stream': _stream_record(r, idx, persist, reserve, basis),
            **scenario_identity(family, route)}


def _stream_record(r, idx, persist, holder, basis):
    """selection['stream']: where the selected key sits in its stream (and whether the stream recorded it)."""
    res = r['state']['reserved'].get(str(idx)) or {}
    return {'version': STREAM_VERSION, 'stream_id': r['sid'], 'regime': r['regime'], 'index': idx, 'persisted': persist,
            'holder': holder if persist else None, 'next_index_before': r['before'], 'next_index_after': r['state']['next_index'],
            'ceiling': r['ceiling'], 'head': r['state']['head'], 'basis': basis,
            'world_identity': res.get('world_identity'), 'experiment_identity': res.get('experiment_identity')}


# ---------------------------------------------------------------- compounds
def _reach(rec):
    """service -> every service it can affect: runtime sync calls (incl. front-door routes) and queue producer -> consumer."""
    a = rec.get('amplification') or {}
    adj = {}
    for c in a.get('calls') or []:
        adj.setdefault(c['caller'], set()).add(c['target'])
    for q in a.get('queue_links') or []:
        adj.setdefault(q['producer'], set()).add(q['consumer'])
    out = {}
    for src in set(adj) | {t for v in adj.values() for t in v}:
        seen, todo = set(), [src]
        while todo:
            for t in adj.get(todo.pop(), ()):
                if t not in seen:
                    seen.add(t)
                    todo.append(t)
        out[src] = seen
    return out, adj


def _closure(rec, svc):
    """Every node a fault on svc can reach, as the executor's independence proof builds it (episodeharness/independence.go
    newDependencyGraph + reach): sync calls (incl. routes), the datastores a service uses, and queues (producer -> queue ->
    consumer). Nodes are 'service:<s>', 'datastore:<d>', 'queue:<q>'."""
    a = rec.get('amplification') or {}
    g = {}
    for c in a.get('calls') or []:
        g.setdefault('service:' + c['caller'], set()).add('service:' + c['target'])
    for d in a.get('datastores') or []:
        for s in d.get('services') or []:
            g.setdefault('service:' + s, set()).add('datastore:' + d['name'])
    for q in a.get('queue_links') or []:
        g.setdefault('service:' + q['producer'], set()).add('queue:' + q['queue'])
        g.setdefault('queue:' + q['queue'], set()).add('service:' + q['consumer'])
    seen, todo = set(), ['service:' + svc]
    while todo:
        n = todo.pop()
        if n not in seen:
            seen.add(n)
            todo.extend(g.get(n, ()))
    return seen


def relation_problem(compound, fa, fb, rec):
    """None when the two member targets satisfy the compound's contract, else why. independent (E3): distinct services, neither
    a traffic entry, and neither can reach the other through the runtime call graph or a queue (structural independence;
    stronger than the executor's distinct-services check). causal_chain (E4): the effect is the cause's service or a direct
    callee of it (the executor's own rule)."""
    c = COMPOUNDS[compound]
    a, b = fa['service'], fb['service']
    reach, adj = _reach(rec)
    entries = set((rec.get('amplification') or {}).get('traffic_entries') or [])
    if c['relationship'] == 'independent':
        if a == b:
            return 'one service %s for both members' % a
        if a in entries or b in entries:
            return 'a traffic entry (%s) reaches every service, so it is never independent' % ', '.join(sorted({a, b} & entries))
        if b in reach.get(a, ()) or a in reach.get(b, ()):
            return '%s and %s are connected through the call graph or a queue' % (a, b)
        # the executor's proof (proveIndependent) needs DISJOINT reach closures, a shared datastore included
        # (IC-2 ep-5e0001325e5e5e5e5e5e: F-ERROR-RATE and F-POD-CRASH both reach datastore:ds-003 -> INVALID before injection)
        shared = sorted(_closure(rec, a) & _closure(rec, b))
        if shared:
            return '%s and %s both reach %s (the executor\'s independence proof needs disjoint dependency closures)' % (
                a, b, ', '.join(shared[:3]))
        return None
    if c.get('distinct') and (a in entries or b in entries):
        return ('a traffic entry (%s) as a member would mask the other member at the front door (attribution needs a clean '
                'entry)' % ', '.join(sorted({a, b} & entries)))
    if c.get('distinct') and a == b:
        return 'one service %s for cause and effect (this compound needs a distinct direct callee)' % a
    if a == b and c['members'][-1] == 'F01':
        # an F01 effect crashes the pods of its service: on the cause's own service it replaces the pod that carries the
        # cause's actuation, so the cause's effect turns UNVERIFIABLE (TARGET_REPLACED) and its removal is never recorded
        # (QW-1v2 ep-5e0000875e5e5e5e5e5e, 2026-11-12: INVALID_EPISODE, F07 and F01 both on svc-009)
        return ('one service %s for cause and an F01 effect: the crash would replace the pod that carries the cause\'s '
                'actuation (TARGET_REPLACED)' % a)
    if a != b and b not in adj.get(a, ()):
        return 'effect %s is neither the cause %s nor a direct callee of it' % (b, a)
    we = {(e['from'], e['to']) for e in (rec.get('amplification') or {}).get('world_edges') or []}
    if a != b and (a, b) not in we:
        # the executor's own E4 rule (factoryRelationProblems) reads WorldSpec.Edges: without the edge there it would refuse
        return 'effect %s is a runtime callee of %s but not a WorldSpec edge, which the executor\'s E4 check requires' % (b, a)
    return None


# ---------------------------------------------------------------- DC-1 v2: the release's failure-retry bound K, mirrored
# arena/internal/worldgen/failure_retry_bound.go at af2ad14 (release candidate Path A): constants and rules.
MAX_FAILURE_RETRY_BOUND = 1 << 20   # failure_retry_bound.go:50 MaxFailureRetryBound
MAX_RETRY_COUNT = 100               # internal/config/validate.go:14 config.MaxRetryCount (runtimeRetries, :77-83)
CONSUMER_REDELIVERIES = 1           # worldgen generator.go:1711-1714 buildServiceConfig OnError{Retry: 1}


class RetryBoundError(ValueError):
    pass


def _runtime_retries(n):
    """failure_retry_bound.go:77-83 runtimeRetries: a count outside [0, config.MaxRetryCount] runs once (0 retries)."""
    return n if isinstance(n, int) and not isinstance(n, bool) and 0 <= n <= MAX_RETRY_COUNT else 0


def failure_retry_bound(rec, *failing):
    """The release's DC-1 compound factor K = worldgen.FailureRetryBound(world, failing...) (failure_retry_bound.go:87-186 at
    af2ad14), computed from this planner record (factory-plan amplification: world_edges = WorldSpec.Edges, the route calls of
    the rendered configs, queue_links = WorldSpec.Queues, traffic_entries = Traffic.EntryServices). Same formula:
      callers   sync world edges (retries runtimeRetries(retry_count)) and front-door routes (0 retries)       :101-113
      queues    an async edge publishes to its queue; the queue's consumer redelivers CONSUMER_REDELIVERIES       :114-121
      best(s, sum) = max of: 1 + sum when s is a traffic entry or has neither callers nor consumed queues;
                     best(caller, sum + caller retries) over callers; over consumed queues seg = 1 + redeliveries + sum,
                     seg alone when the queue has no publisher, else seg x best(publisher, 0)                      :143-186
      K = max over the failing services of best(s, 0); a cycle, an unknown service, an unmodelled edge kind or K above
      MAX_FAILURE_RETRY_BOUND raises RetryBoundError (the release refuses the run).
    The record omits route calls of a front door with no executed traffic; such a door has no caller, so it contributes
    exactly 1 + sum, which the callee's other paths (or its own root term) already reach: the result is unchanged."""
    a = rec.get('amplification') or {}
    if a.get('error') or not isinstance(a.get('world_edges'), list):
        raise RetryBoundError('the planner record carries no world edges (%s)' % a.get('error'))
    if not failing:
        raise RetryBoundError('no failing service')
    callers, publishers, consumes = {}, {}, {}
    entry = set(a.get('traffic_entries') or [])
    known = set(a.get('http_multiplicity') or {}) | entry
    async_edges = []
    for e in a['world_edges']:
        known |= {e.get('from'), e.get('to')}
        if e.get('kind') == 'sync':
            callers.setdefault(e['to'], []).append((e['from'], _runtime_retries(e.get('retry_count'))))
        elif e.get('kind') == 'async':
            async_edges.append((e['from'], e['to']))
        else:
            raise RetryBoundError('edge %s -> %s kind %r is not modelled' % (e.get('from'), e.get('to'), e.get('kind')))
    for c in a.get('calls') or []:
        if c.get('route'):
            callers.setdefault(c['target'], []).append((c['caller'], 0))
    links = a.get('queue_links') or []
    if sorted((q.get('producer'), q.get('consumer')) for q in links) != sorted(async_edges):
        raise RetryBoundError('the async edges %s are not the queue links %s' % (sorted(async_edges), sorted(
            (q.get('producer'), q.get('consumer')) for q in links)))
    for q in links:
        known |= {q['producer'], q['consumer']}
        publishers.setdefault(q['queue'], []).append(q['producer'])
        consumes.setdefault(q['consumer'], []).append((q['queue'], _runtime_retries(CONSUMER_REDELIVERIES)))
    memo, on_path = {}, set()

    def best(s, total):
        if s in on_path:
            raise RetryBoundError('the call graph has a cycle through %r' % s)
        if (s, total) in memo:
            return memo[(s, total)]
        on_path.add(s)
        try:
            m = 1 + total if (s in entry or (not callers.get(s) and not consumes.get(s))) else 0
            for frm, r in callers.get(s, ()):
                m = max(m, best(frm, total + r))
            for q, red in consumes.get(s, ()):
                seg = 1 + red + total
                if not publishers.get(q):
                    m = max(m, seg)
                for p in publishers.get(q, ()):
                    v = best(p, 0)
                    if v > MAX_FAILURE_RETRY_BOUND // seg:
                        raise RetryBoundError('failure retry bound above %d' % MAX_FAILURE_RETRY_BOUND)
                    m = max(m, seg * v)
        finally:
            on_path.discard(s)
        if m > MAX_FAILURE_RETRY_BOUND:
            raise RetryBoundError('failure retry bound above %d' % MAX_FAILURE_RETRY_BOUND)
        memo[(s, total)] = m
        return m
    k = 0
    for s in sorted(failing):
        if s not in known:
            raise RetryBoundError('%r is not a service of the world' % s)
        k = max(k, best(s, 0))
    return k


def cache_bounded_http_per_request(amp, margin=DC1_CACHE_MISS_MARGIN):
    """HTTP executions per entry request with every cache-aside target's sync inflow raised by `margin` x its callers'
    executions (capped at all-miss): worldgen.RequestAmplification's forward multiplicity pass (entries 1/N, routes 1/N of the
    caller's HTTP, sync calls per caller EXECUTION = HTTP + consumed queue records, publishes per execution) mirrored over the
    planner record. A target is cached when its recorded sync inflow is below its callers' executions; its configured share is
    recorded inflow / callers' executions. margin 0 reproduces the record's http_multiplicity exactly (tested). Raises
    ValueError on a cyclic or malformed record (the caller refuses the pre-sign)."""
    m = amp.get('http_multiplicity') or {}
    entries = list(amp.get('traffic_entries') or [])
    if not m or not entries:
        raise ValueError('the planner record has no HTTP multiplicity or traffic entries')
    routes, sync, pubs, consumes, qcons = {}, {}, {}, {}, {}
    for c in amp.get('calls') or []:
        (routes if c['route'] else sync).setdefault(c['caller'], []).append(c['target'])
    for q in amp.get('queue_links') or []:
        pubs.setdefault(q['producer'], []).append(q['queue'])
        consumes.setdefault(q['consumer'], []).append(q['queue'])
        qcons[q['queue']] = q['consumer']
    names = sorted(set(m) | set(entries) | set(qcons.values()) | set(pubs) | {t for v in list(sync.values()) + list(routes.values()) for t in v})
    succ = {n: set(routes.get(n, [])) | set(sync.get(n, [])) | {qcons[q] for q in pubs.get(n, []) if q in qcons} for n in names}
    indeg = {n: 0 for n in names}
    for n in names:
        for t in succ[n]:
            indeg[t] += 1
    order, ready = [], sorted(n for n in names if indeg[n] == 0)
    while ready:
        n = ready.pop(0)
        order.append(n)
        for t in sorted(succ[n]):
            indeg[t] -= 1
            if indeg[t] == 0:
                ready.append(t)
                ready.sort()
    if len(order) != len(names):
        raise ValueError('the request graph of the planner record contains a cycle')
    route_in, qm, exec_rec, callers = {}, {}, {}, {}
    for n in order:   # the record's own executions and route inflow
        exec_rec[n] = m.get(n, 0.0) + sum(qm.get(q, 0.0) for q in consumes.get(n, []))
        for t in routes.get(n, []):
            route_in[t] = route_in.get(t, 0.0) + m.get(n, 0.0) / len(routes[n])
        for t in sync.get(n, []):
            callers.setdefault(t, []).append(n)
        for q in pubs.get(n, []):
            qm[q] = qm.get(q, 0.0) + exec_rec[n]
    share = {}
    for t, cs in callers.items():
        tot = sum(exec_rec[c] for c in cs)
        share[t] = 1.0 if tot <= 0 else min(1.0, max(0.0, (m.get(t, 0.0) - route_in.get(t, 0.0)) / tot))
    cached = sorted(t for t, s_ in share.items() if s_ < 0.999)
    if len(cached) > 1:
        # review 1 MINOR-1: with several cache-aside targets the per-target share no longer isolates each caller's miss fraction,
        # so the bound is not guaranteed; such a world is refused (fail closed; factory-plan worlds have at most one today)
        raise ValueError('%d cache-aside targets %s: the cache-miss bound covers at most one' % (len(cached), cached))
    http, qm = {e: 1.0 / len(entries) for e in entries}, {}
    for n in order:
        e = http.get(n, 0.0) + sum(qm.get(q, 0.0) for q in consumes.get(n, []))
        for t in routes.get(n, []):
            http[t] = http.get(t, 0.0) + http.get(n, 0.0) / len(routes[n])
        for t in sync.get(n, []):
            s_ = share.get(t, 1.0)
            http[t] = http.get(t, 0.0) + e * (1.0 if s_ >= 0.999 else min(1.0, s_ + margin))
        for q in pubs.get(n, []):
            qm[q] = qm.get(q, 0.0) + e
    return sum(http.values())


def dc1_presign(rec, rps, cause, effect, store_root):
    """(pre-sign, None) when the D-2 rule B_pred x A x K x stress < ceiling holds for this DC-1 v2 member pair, else (None, why).
    B_pred = the executed front door x the world's HTTP amplification (the F02 L2-at-the-floor baseline, _fact_problem); A,
    stress and the ceiling are the Path A screen the gate will carry once DC-1 v2 is effective, else the F02-MTA-1 floors
    (a readiness preview never admits more than the release: it re-checks on the measured B)."""
    # D-2 / release review 1 MAJOR-1: K is a steady per-request multiplier; it does not bound a consumer backlog drained after
    # the F01 pod returns, nor a one-time broker redelivery at the crash. An effect service that consumes any queue is
    # therefore never selected (fail closed).
    consumed = sorted(q.get('queue') for q in (rec.get('amplification') or {}).get('queue_links') or [] if q.get('consumer') == effect)
    if consumed:
        return None, ('DC-1 v2 D-2: effect %s consumes queue(s) %s; B x A x K x stress does not bound the backlog drained after '
                      'the crash (release review 1 MAJOR-1): refused' % (effect, ', '.join(consumed)))
    try:
        k = failure_retry_bound(rec, cause, effect)
    except RetryBoundError as e:
        return None, 'DC-1 v2 K: %s' % e
    if k < 1:
        return None, 'DC-1 v2 K %d < 1' % k
    approved = os.path.join(store_root, 'approved') if store_root else None
    s, _, p = f02_lane.dc1_effective(store_root, approved) if store_root else (None, None, ['no store'])
    if p:
        s = {kk: f02_lane.boot.RULE['screen'][kk] for kk in ('amplification', 'stress', 'ceiling_rps')}
    hpr = float((rec.get('amplification') or {}).get('http_per_request') or 0)
    try:
        bounded = cache_bounded_http_per_request(rec.get('amplification') or {})
    except (ValueError, KeyError, TypeError) as e:
        return None, 'DC-1 v2 D-2: no cache-bounded baseline: %s' % e
    b = rps * max(hpr, bounded)   # the cache-miss bound, never below the expected rate
    ps, why = f02_lane.dc1_presign(b, k, s)
    if why:
        return None, '; '.join(why)
    wr = f02_lane.dc1_world_record(rec)   # review r1 MINOR-1: admission re-derives K and the exclusion from these bytes
    return dict(ps, cause=cause, effect=effect, world_record=wr, world_record_sha256=common.sha256_obj(wr),
                world_bundle_sha256=rec.get('world_bundle_sha256'),
                expected_internal_rps=round(rps * hpr, 6), cache_miss_margin=DC1_CACHE_MISS_MARGIN,
                source='planner.dc1_presign: K = failure_retry_bound(%s, %s) (worldgen.FailureRetryBound mirror), B_pred = '
                       '%.3f rps x %.3f HTTP/request (cache-bounded: every cache-aside miss fraction + %.2f; expected %.3f)'
                       % (cause, effect, rps, b / rps if rps else 0, DC1_CACHE_MISS_MARGIN, hpr)), None


def _independent_pairs_exist(rec):
    """Does the world have ANY two non-entry services with no path between them? (small_sparse funnels into a chain.)"""
    reach, _ = _reach(rec)
    entries = set((rec.get('amplification') or {}).get('traffic_entries') or [])
    svcs = sorted(x for x in reach if x not in entries)
    cl = {x: _closure(rec, x) for x in svcs}
    return any(not (cl[a] & cl[b]) for i, a in enumerate(svcs) for b in svcs[i + 1:])


def judge_compound(compound, rec, policy, store_root, host, accept_balloon_risk=False):
    """(ok, reason, choice) for one world: every member passes its own rule on the same world and a member pair satisfies the
    relationship (first pair in service order); the tighter member traffic budget applies to the world."""
    c = COMPOUNDS[compound]
    choices = []
    for m in c['members']:
        ok, why, ch = judge_candidate(m, rec, policy, store_root, host, accept_balloon_risk,
                                      f02_route='A' if c.get('gate') else None)
        if not ok:
            return False, '%s member: %s' % (m, why), None
        choices.append(ch)
    lim = safety_policy.effective_limits(policy)['limits']
    rps = choices[0]['front_door_rps']
    proj = choices[0]['traffic']
    for k, key in (('internal_peak_rps', 'guard.ceilings.internal'), ('cumulative_http', 'guard.ceilings.cumulative'),
                   ('trace_spans', 'guard.ceilings.trace')):
        cap = float(lim.get(key) or 0) * UNVERIFIED_TRAFFIC_SHARE   # a compound is never live-verified before its first run
        if not cap or proj[k] > cap:
            return False, 'the compound world projects %s %.0f, above %.0f (%.0f%% of the guard ceiling)' % (
                k, proj[k], cap, UNVERIFIED_TRAFFIC_SHARE * 100), None
    lp_rps = ((rec.get('load_profile') or {}).get('target_milli_rps') or 0) / 1000.0
    scale = (rps / lp_rps) if lp_rps else 0.0
    pools = [[f for f in rec.get('target_facts') or [] if f.get('fault_family') == FAMILIES[m]['fact']
              and not _fact_problem(m, f, rec, rps, scale, lim)] for m in c['members']]
    if c['relationship'] == 'independent' and not _independent_pairs_exist(rec):
        return False, ('no two services of this world are structurally independent: its call graph and queues connect every '
                       'pair (a %d-service chain)' % len(_reach(rec)[0])), None
    seen = {}
    for fa in pools[0]:
        for fb in pools[1]:
            why = relation_problem(compound, fa, fb, rec)
            presign = None
            if not why and c.get('gate'):
                presign, why = dc1_presign(rec, rps, fa['service'], fb['service'], store_root)
            if why:
                seen[why.split(' ')[0]] = why
            if not why:
                members = [dict(choices[0], fact=fa), dict(choices[1], fact=fb)]
                if presign:
                    members[0]['dc1_presign'] = presign
                return True, 'eligible: %s %s on %s, %s on %s (%s), %d services, front door %.2f rps' % (
                    c['id'], c['members'][0], fa['service'], c['members'][1], fb['service'], c['relationship'],
                    choices[0]['services'], rps), {'members': members, 'services': choices[0]['services'],
                                                   'front_door_rps': rps, 'capacity': choices[0]['capacity'],
                                                   'traffic': choices[0]['traffic'], 'compound': dict(c, key=compound),
                                                   'fact': fa, 'actuator': '+'.join(x['actuator'] for x in members),
                                                   'params': {x['actuator']: x['params'] for x in members}}
    return False, 'no %s member pair satisfies the %s contract (%d eligible %s and %d eligible %s targets; e.g. %s)' % (
        compound, c['relationship'], len(pools[0]), c['members'][0], len(pools[1]), c['members'][1],
        '; '.join(list(seen.values())[:2]) or 'no eligible targets'), None


def select_compound(compound, exe, block, policy, store_root, cluster_uid, workdir, host=None, accept_balloon_risk=False,
                    n=CANDIDATES, planner_fn=run_planner, reserve=None, max_batches=MAX_BATCHES):
    """A compound over its stream(s): one stream per regime (independent compounds: small_sparse keys 1..100000 and
    small_dense keys from 100001, judged round-robin), the same reserve / forward-only / explicit-refusal rule as select."""
    host = host or hc.probe()
    cid = campaign_id(cluster_uid, compound)
    regimes = []
    for rg, start, ceiling in _ceilings(list(COMPOUNDS[compound].get('regimes') or ((block.get('regime'), 1),))):
        wd = workdir if start == 1 else os.path.join(workdir, rg)
        os.makedirs(wd, exist_ok=True)
        regimes.append({'regime': rg, 'start': start, 'ceiling': ceiling, 'block': dict(block, regime=rg), 'wd': wd})

    def judge(rec, seed, r):
        return judge_compound(compound, rec, policy, store_root, host, accept_balloon_risk) + (rec,)
    rejected, basis = [], stream_basis(block, policy)
    with _select_lock(store_root, cid, bool(reserve)):
        r, idx, key, seed, rec, why, choice = _stream_pick(compound, cid, regimes, judge, planner_fn, exe, store_root, n, bool(reserve),
                                                           reserve, basis, max_batches, rejected, tag=True)
        if r is None:
            _stream_refusal(compound, regimes, store_root, bool(reserve), basis, rejected)
    return {'schema': SCHEMA, 'rule': SELECTION_RULE, 'family': compound, 'campaign_id': cid, 'key': key, 'seed': seed,
            'world_bundle_sha256': rec['world_bundle_sha256'], 'service_count': choice['services'],
            'choice': choice, 'explanation': '%s (regime %s)' % (why, r['regime']), 'rejected': rejected[:REJECTED_KEEP],
            'rejected_total': len(rejected), 'host': host, 'world_regime': r['regime'],
            'stream': _stream_record(r, idx, bool(reserve), reserve, basis), **scenario_identity(compound)}


# ---------------------------------------------------------------- scale ladder (read-only)
REGIME_LADDER = ('small_sparse', 'small_dense', 'medium_mixed', 'large_sparse', 'large_dense')   # worldgen regimes, by size
LADDER_SEEDS = 16


def world_dimensions(rec, policy, store_root, host, accept_balloon_risk=False):
    """Every family-independent dimension of one world against this lab, in rule order. Returns (dims, binding): dims maps
    dimension -> {'ok', 'value', 'limit'}; binding is the first failing dimension (None when the world fits)."""
    lim = safety_policy.effective_limits(policy)['limits']
    d, order = {}, []

    def put(k, ok, value, limit):
        d[k] = {'ok': bool(ok), 'value': value, 'limit': limit}
        order.append(k)
    put('generates', not rec.get('error'), (rec.get('error') or '')[:120] or 'yes', 'worldgen executable')
    if rec.get('error'):
        return d, 'generates'
    lp = rec.get('load_profile') or {}
    put('load_profile', lp.get('eligibility') == 'ELIGIBLE', lp.get('eligibility'), 'ELIGIBLE')
    put('executor_static_admission', not rec.get('static_admission_error'), (rec.get('static_admission_error') or 'admits')[:160],
        'liveworld StaticAdmission (declared kind cluster)')
    rps, _ = front_door_rps(rec)
    ing = float(lim.get('guard.ceilings.ingress', 3.0))
    put('front_door_rps', rps is not None and rps <= ing * INGRESS_SHARE, rps, round(ing * INGRESS_SHARE, 2))
    proj = traffic_projection(rec, rps or 0.0) or {}
    for k, key in (('internal_peak_rps', 'guard.ceilings.internal'), ('cumulative_http', 'guard.ceilings.cumulative'),
                   ('trace_spans', 'guard.ceilings.trace')):
        c = float(lim.get(key) or 0)
        put(k, k in proj and c and proj[k] <= c * TRAFFIC_SHARE, proj.get(k), round(c * TRAFFIC_SHARE))
    sa = rec.get('static_admission') or {}
    services = (rec.get('composition') or {}).get('services') or 0
    cap = hc.admit(services, policy, store_root, host=dict(host, mem_available_gib=host['mem_available_gib'] - SELECTION_MARGIN_GIB),
                   accept_balloon_risk=accept_balloon_risk, requested_memory_mib=sa.get('requested_memory_mib'),
                   requested_cpu_milli=sa.get('requested_cpu_milli'))
    put('host_capacity', cap['status'] == hc.VERIFIED, {'projected_gib': cap.get('world_projected_gib'), 'risk': cap.get('risk'),
        'reason': cap.get('reason')}, 'OOM budget, guard floor (+balloon reserve unless accepted), physical CPU')
    binding = next((k for k in order if not d[k]['ok']), None)
    return d, binding


def scale_ladder(exe, block, policy, store_root, cluster_uid, workdir, host=None, accept_balloon_risk=False, n=LADDER_SEEDS,
                 planner_fn=run_planner):
    """The deterministic scale ladder: for each regime (in size order) LADDER_SEEDS outcome-blind seeds under the campaign id
    odys-factory/<uid8>/scale-<regime>, each world judged on world_dimensions. Read-only: generates worlds in memory only."""
    host = host or hc.probe()
    rungs = []
    for regime in REGIME_LADDER:
        cid, cands = candidate_seeds(cluster_uid, 'scale-' + regime, set(), n=n)
        os.makedirs(os.path.join(workdir, regime), exist_ok=True)
        recs = planner_fn(exe, dict(block, regime=regime), [x for _, x in cands], os.path.join(workdir, regime))
        worlds = []
        for key, seed in cands:
            r = recs.get(seed, {'error': 'no planner output'})
            dims, binding = world_dimensions(r, policy, store_root, host, accept_balloon_risk)
            sa = r.get('static_admission') or {}
            worlds.append({'key': key, 'seed': seed, 'services': (r.get('composition') or {}).get('services'), 'binding': binding,
                           'fits': binding is None, 'requested_cpu_milli': sa.get('requested_cpu_milli'),
                           'requested_memory_mib': sa.get('requested_memory_mib'), 'requested_pods': sa.get('requested_pods'),
                           'http_per_request': (r.get('amplification') or {}).get('http_per_request'), 'dimensions': dims})
        fit = [w for w in worlds if w['fits']]
        counts = {}
        for w in worlds:
            counts[w['binding'] or 'FITS'] = counts.get(w['binding'] or 'FITS', 0) + 1
        rungs.append({'regime': regime, 'campaign_id': cid, 'worlds': worlds, 'fits': len(fit),
                      'largest_fitting_services': max([w['services'] for w in fit] or [0]), 'binding_counts': counts})
    return {'schema': SCHEMA + '.scale-ladder', 'host': host, 'accept_balloon_risk': accept_balloon_risk, 'rungs': rungs,
            'largest_fitting_services': max([r['largest_fitting_services'] for r in rungs] or [0]),
            'model': {'traffic_share': TRAFFIC_SHARE, 'episode_http_seconds': EPISODE_HTTP_SECONDS, 'spans_per_http': SPANS_PER_HTTP,
                      'internal_peak_factor': INTERNAL_PEAK_FACTOR, 'calibration_evidence': list(CALIBRATION_EVIDENCE),
                      'host_idle_cpu_milli': hc.HOST_IDLE_CPU_MILLI, 'extrapolation_factor': hc.EXTRAPOLATION_FACTOR}}


# ---------------------------------------------------------------- inputs
def experiment_id(cid, key):
    """A spec experiment id (common.ID_RE: lowercase) derived from the campaign id and candidate key."""
    v = re.sub(r'[^a-z0-9]+', '-', ('%s-%s' % (cid, key)).lower()).strip('-')
    return v[:63].rstrip('-')


def _member_inputs(family, c, step_id, world_bundle_sha256, bad_image=None):
    """(target ref, targets entry, episode fault entry, spec step) for one family member of a selection."""
    f = c['fact']
    svc, slot = f['service'], f.get('slot') or ''
    ref = 'target/%s' % svc
    tgt = {'container': 'arena-node', 'deployment': svc, 'kind': c['provider_kind'], 'scope': 'episode'}
    if slot:
        # the executor binds the episode fault's slot to the target's slot exactly (fault/live episode.go validate:
        # "binding slot differs from target slot"), so every slotted target carries it: dN for F04/F05/F09, qN for F08,
        # and qN for F07 too (production plan.go sets slot AND, via episodeTargetFields, the Kafka topic)
        tgt['slot'] = slot
    if c.get('topic'):
        tgt['topic'] = c['topic']   # F07: the consumer slot's world queue is its Kafka topic (production.EpisodeKafkaTopic)
    if FAMILIES[family].get('needs_bad_image'):
        if not bad_image:
            raise PlannerRefused('F06 needs the verified bad-image binding (f06_problems)')
        n = str(c['params']['bad_variant'])
        tgt['bad_images'] = {n: bad_image['bad_image']}
        tgt['bad_deploy'] = {'schema': 'arena.f6.bad-deploy.v1', 'good_image': bad_image['good_image'], 'min_replicas': 1,
                             'variants': {n: {'image': bad_image['bad_image'], 'variant': bad_image['variant'],
                                              'recipe_sha256': bad_image['recipe_sha256'],
                                              'source_revision': bad_image['source_revision']}}}
    fault = {'params': c['params'], 'ref': ref, 'service': svc, 'slot': slot}
    step = {'cleanup': {'mandatory': True}, 'duration_s': STEP_DURATION_S, 'family': family, 'params': c['params'],
            'start': {'at_s': 0}, 'step_id': step_id, 'target': {'selector': {'name': svc}}}
    tech = FAMILIES[family].get('technology')
    if tech:
        # the dependency is a fact of the selected generated world (factory-plan target fact), not of the pre-world cluster
        step['target']['technology_evidence'] = {
            'technology': tech, 'source': 'factory-plan target fact %s (production.NineFamilyTargetFacts)' % FAMILIES[family]['fact'],
            'service': svc, 'slot': slot, 'world_bundle_sha256': world_bundle_sha256}
    if 'traces' in fam.FAMILIES[family]['telemetry']:
        # the trace plane is part of every arena episode world (live.EpisodeWorld.Spec: TraceSink is always on), not of the
        # pre-world cluster; the sealed observation/traces.json of every VALID episode is the evidence it is observed
        step['target']['telemetry_evidence'] = {'traces': {
            'source': 'arena episode world trace sink (fault/live EpisodeWorld.Spec TraceSink=true); sealed observation/traces.json',
            'episodes': list(CALIBRATION_EVIDENCE)}}
    if fam.FAMILIES[family]['requires'].get('runtime_control'):
        # the target is a service of the generated world, and every generated service runs the pinned arena-runtime image's
        # arena-node container (targets.json above); the executor's actuator still fails closed if its control endpoint
        # does not answer. Without this declaration admission refuses F03/F05 as CAPABILITY_MISSING a.runtime_control.
        step['target']['runtime_control'] = True
    return ref, tgt, fault, step


def bad_deploy_allow(selection, bad_image):
    """The guard v4 DEF-010 allowance for an F06 selection (factory_episode._bad_deploy_allow re-checks its shape)."""
    fam, c = selection['family'], selection['choice']
    if fam in COMPOUNDS:
        # a compound with an F06 member (IC-1): the allowance names that member's target deployment
        tgt = [ch['fact']['service'] for m, ch in zip(COMPOUNDS[fam]['members'], c.get('members') or []) if m == 'F06']
    else:
        tgt = [c['fact']['service']] if fam == 'F06' else []
    if not tgt or not bad_image:
        return None
    return {'deployment': tgt[0], 'container': 'arena-node',
            'image_reference': bad_image['bad_image'], 'image_digest': bad_image['bad_digest']}


def key_family(family, route=None):
    """The candidate-key family: F02 is planned under its own versioned contract key (f02v8.N, f02_path_b.KEY_FAMILY; Path A:
    f02a.N, f02_path_a.KEY_FAMILY), so its seeds, campaign id and experiment ids never coincide with an ordinary E2 family's
    nor with each other."""
    if family == 'F02':
        return f02_path_a.KEY_FAMILY if route == 'A' else f02_path_b.KEY_FAMILY
    return family


def scenario_identity(family, route=None):
    """The explicit scenario identity a selection / spec carries when it is not the ordinary one ({} otherwise)."""
    if family == 'F02' and route == 'A':
        return {'scenario_identity': f02_path_a.SCENARIO_IDENTITY, 'non_comparable_with': list(f02_path_a.NON_COMPARABLE_WITH)}
    if family == 'F02':
        return {'scenario_identity': f02_path_b.SCENARIO_IDENTITY, 'non_comparable_with': list(f02_path_b.NON_COMPARABLE_WITH)}
    c = COMPOUNDS.get(family) or {}
    if c.get('scenario') in fi.VERSIONED_SCENARIOS:
        # a versioned compound: its exact id and executor token are part of the admitted spec (factory_episode.spec_route
        # binds the token); it is never comparable with, or credited as, the version it supersedes
        return {'scenario_identity': c['id'], 'executor_scenario': c['scenario'], 'non_comparable_with': [c['supersedes']]}
    return {}


def write_inputs(selection, block, environment, out_dir, bad_image=None, store_root=None):
    """spec.json, targets.json and world.json for the selected world or compound (the authorization comes from the LAB
    authority). A preview selection (a held or refused family evaluated for readiness) is never turned into inputs."""
    if selection.get('preview_only'):
        raise PlannerRefused('a readiness preview is not executable: %s' % selection.get('held_by'))
    family, c = selection['family'], selection['choice']
    approved = os.path.join(store_root, 'approved') if store_root else None
    route = 'A' if family == 'F02' and selection.get('scenario_identity') == f02_path_a.SCENARIO_IDENTITY else None
    gated = route == 'A' or bool(family in COMPOUNDS and COMPOUNDS[family].get('gate'))
    gate_screen = basis = None
    if gated:
        # Path A / DC-1 v2 (defence in depth: offer_problem refuses them unless adopted and the release implements the gate):
        # the gate is compiled from the Path A lane screen only, and nothing is written without it
        tok = 'E2' if route == 'A' else COMPOUNDS[family]['scenario']
        rt = f02_path_a.release_problem(installed_release_revision(store_root) if store_root else None, tok)
        gate_screen, basis, gp = (f02_lane.effective(store_root, approved, 'A') if route == 'A'
                                  else f02_lane.dc1_effective(store_root, approved))
        if rt or gp:
            raise PlannerRefused('%s inputs need %s behind the release gate: %s' % (
                family, selection.get('scenario_identity'), '; '.join(([rt] if rt else []) + list(gp or []))))
    elif family == 'F02' and f02_path_b.activation(os.path.join(store_root, 'approved') if store_root else None):
        # defence in depth: offer_problem already refuses F02 unless Path B binds; nothing is compiled without it
        raise PlannerRefused('F02 inputs need the adopted Path B contract %s: %s' % (
            f02_path_b.SCENARIO_IDENTITY, '; '.join(f02_path_b.activation(os.path.join(store_root, 'approved') if store_root else None))))
    f04_why = fi.f04_activation(os.path.join(store_root, 'approved') if store_root else None)[1] if family == 'F04' else []
    if f04_why:
        # defence in depth: offer_problem already refuses F04 unless its lift verifies; no F04 inputs are written without it
        raise PlannerRefused('F04 inputs need the verified F04-BOUNDED-LOCK lift: %s' % '; '.join(f04_why))
    world = dict(copy.deepcopy(block), seed=selection['seed'])
    if selection.get('world_regime'):
        world['regime'] = selection['world_regime']    # the regime the selection judged (independent compounds)
    if c.get('world_overrides'):
        world['world_overrides'] = c['world_overrides']   # F04 bounded-lock lane: part of the generation input and bundle sha
    members = [(m, ch) for m, ch in zip(c['compound']['members'], c['members'])] if family in COMPOUNDS else [(family, c)]
    faults, tgts, steps = {}, {}, []
    for sid, (m, ch) in zip(('a', 'b'), members):
        ref, tgt, fault, step = _member_inputs(m, ch, sid, selection['world_bundle_sha256'], bad_image)
        if ref in tgts:
            # a causal chain with both members on ONE service (QW-1: F07 consumer slot and F01 crash on svc-009) needs one
            # target per member: a shared ref let the second member's target replace the first's, and the executor refused
            # the Kafka binding ("binding slot q0 differs from target slot ''", compounds-v2 handoff, 2026-11-12)
            ref = fault['ref'] = '%s/%s' % (ref, sid)
        faults[ch['actuator']], tgts[ref], _ = fault, tgt, steps.append(step)
    if family == 'F02' or gated:
        # the F02-MTA-1 L1 pre-sign input (rules/f02_lane.prediction): the projection this selection was judged on, bound into
        # the spec sha the authorization signs; admission refuses an F02 step without it (fail closed). DC-1 v2 carries it on
        # its F02 cause step, with the D-2 pre-sign (B_pred, K, the gate's A / stress / ceiling) the admission re-checks
        if isinstance(c.get('traffic'), dict) and all(k in c['traffic'] for k in ('internal_peak_rps', 'cumulative_http', 'trace_spans')):
            steps[0]['target']['traffic_prediction'] = dict(
                {k: c['traffic'][k] for k in ('internal_peak_rps', 'cumulative_http', 'trace_spans')}, provenance='ESTIMATE',
                source='planner.traffic_projection at the judged front door %s rps' % c.get('front_door_rps'))
        if family in COMPOUNDS:
            ps = (c.get('members') or [{}])[0].get('dc1_presign') or {}
            rec_, why_ = f02_lane.dc1_presign(ps.get('baseline_internal_rps'), ps.get('retry_bound'), gate_screen)
            if why_:
                raise PlannerRefused('DC-1 v2 D-2 pre-sign refused: %s' % '; '.join(why_))
            steps[0]['target']['dc1_presign'] = dict(rec_, provenance='ESTIMATE', source=ps.get('source'),
                                                     **{k: ps.get(k) for k in ('cause', 'effect', 'world_record',
                                                                                'world_record_sha256', 'world_bundle_sha256',
                                                                                'expected_internal_rps', 'cache_miss_margin')})
    if family in COMPOUNDS and scenario_shape(family) == 'E4':
        # causal chain, as episodeharness.NewE4 schedules it: cause [2m, 8m), effect [4m, 7m) (spec_route -> E4)
        steps[0]['duration_s'] = 360
        steps[1]['start'] = {'after': {'step': 'a', 'edge': 'start', 'delay_s': 120}}
        steps[1]['duration_s'] = 180
    elif family in COMPOUNDS:
        # independent, as episodeharness.NewE3 schedules it: a [2m, 6m), b [4m, 8m) -> both relative starts (spec_route -> E3)
        steps[1]['start'] = {'at_s': 120}
    targets = {'episode': {'faults': faults, 'world': world}, 'targets': tgts}
    p = prof.builtin_profiles()['small-sparse']
    spec = {'budget': {'grant_id': 'odys-factory-lab', 'max_wallclock_s': 3599},
            'environment': {'cluster_uid': environment['cluster']['uid'], 'context': environment['context'],
                            'environment_sha256': environment['content_sha256']},
            'experiment_id': experiment_id(selection['campaign_id'], selection['key']), 'factory_auto_remediation': False,
            'profile': {'profile_id': 'small-sparse', 'sha256': prof.profile_sha256(p), 'version': p.get('version')},
            'schema': specmod.SCHEMA,
            'seed': selection['seed'],
            'steps': steps}
    spec.update(scenario_identity(family, route))
    why = specmod.validate(spec)
    if why:
        raise PlannerRefused('the generated spec does not validate: %s' % why)
    os.makedirs(out_dir, mode=0o700, exist_ok=False)
    opts = gate = None
    if gated:
        try:
            gate = f02_path_a.compile_gate(gate_screen, out_dir)
        except f02_path_a.PathARefused as e:
            raise PlannerRefused(str(e))
    elif family == 'F02':
        try:
            opts = f02_path_b.compile_options(store_root, os.path.join(store_root, 'approved'), out_dir)
        except f02_path_b.PathBRefused as e:
            raise PlannerRefused(str(e))
    for n, o in (('targets.json', targets), ('spec.json', spec),
                 ('world.json', {'seed': selection['seed'], 'regime': world.get('regime'), 'service_count': selection['service_count'],
                                 'world_bundle_sha256': selection['world_bundle_sha256'], 'selection': selection})):
        common.write_once(os.path.join(out_dir, n), o, mode=0o444)
    return {'spec': os.path.join(out_dir, 'spec.json'), 'targets': os.path.join(out_dir, 'targets.json'),
            'world': os.path.join(out_dir, 'world.json'), 'spec_sha256': specmod.spec_sha256(spec),
            'min_running_containers': selection['service_count'] + 2,
            'scenario': COMPOUNDS[family]['scenario'] if family in COMPOUNDS else 'E2',
            'experiment_options': opts['path'] if opts else None, 'experiment_options_sha256': opts['sha256'] if opts else None,
            'screen_basis': opts['screen_basis'] if opts else (basis if gate else None), **scenario_identity(family, route),
            **({'pre_injection_gate': gate['path'], 'pre_injection_gate_sha256': gate['sha256']} if gate else {})}
