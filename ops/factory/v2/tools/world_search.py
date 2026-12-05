"""WP4 offline world-construction search: every family F01-F09 and the compound classes -> ranked candidate worlds with
experiment contracts (contract_builder.build), or a quantitative refusal. Offline, read-only, no cluster, no git, no writes outside
--out. CPU work runs at nice 19 and pauses while /proc/meminfo Balloon > 0 or MemAvailable < 45 GiB.

  nice -n 19 python3 -I -B ops/factory/v2/tools/world_search.py \
      --amp ~/day9-ops/factory-v2/proposals/world-search/V1-ALL-AMPLIFICATION.json \
      --env ~/day9-ops/factory-v2/environments/ENV-kind-arena-day9-2026-11-03T193050Z.json \
      --out ~/day9-ops/factory-v2/proposals/world-search [--partitions 0-17] [--K 3] [--jobs 4]

  (--amp is tools/v1_dependency_amplification.py --actuators <all nine> > V1-ALL-AMPLIFICATION.json)

Search space (all declared before any judgment; outcome-blind):
  regimes      small_sparse, small_dense, medium_mixed, large_dense (profiles/*.json: measured envelopes)
  load profile HEALTHY_LOW/NORMAL/HIGH/BURST/QUEUE_PRESSURE/DB_PRESSURE (the world's own closed load plan)
  seeds        seeds.derive_seed(v2-fo1 candidate domain, k, c), k = partitions, c = 0..K-1; V1 forbidden ranges/seeds
               (seeds.load_v1_forbidden, read-only) and V2 ledger claims are checked; nothing is claimed
World facts come from the RELEASE binaries only (out-a/bin, sha-verified against out-a/SHA256-bin.txt):
  world-judge judge   verdict, safe peak, world target rate, every NineFamilyTargetFacts target (expected rps), datastores,
                      queues, per-service slots (-> request multiplicities, A, downstream closures for independence)
  factory-target           the C12 pilot authority's eligible targets at the family's most severe rung for the families it admits
                      (F06 BAD_DEPLOY: lr-d4-p14 authority; F09 MINIO_LATENCY: lr-d4-p10 authority)
  lr-plan             NOT in the release (out-a/bin has no lr-plan): recorded as a tooling limit, never built here
Per family adapter (technology on the request path = a target fact of the family; actuator eligibility = factory-target where it
supports the family, else the NF target rule) and per executor mode:
  RELEASE_WORLD_PLAN  the front door runs the world's own load-profile rate (the release executor; fixed plan)
  FUTURE_CONTINUOUS   a front-door rate chosen inside the contract envelope (WP1 executor option, not in the release)
  FUTURE_TARGETED     F05+F09 only: per-member targeted load (WP1 executor option, not in the release)
contract_builder.build gets measured inputs (V1 amplification per family where n >= 5, the F05+F09 capability class pool, else
the V1 reference, each labelled) and the family's adapter bounds (policy.extra_bounds). Each family's best result is classified
into the operator's 7 categories (1 calibration assumption, 2 planner/workload limit, 3 measurement limit, 4 contract design,
5 hard resource/safety, 6 authorization, 7 infeasibility) by deterministic sensitivity rebuilds, never by relaxing a (S) value.
Outputs (--out): FAMILY-WORLD-MATRIX.json/.md, WORLDS.jsonl (compact world facts), contracts/<id>.json (top candidates),
cache/ (raw judge outputs, gz), RUN-LOG.json (pauses, timings), SHA256SUMS.
"""
import argparse
import collections
import concurrent.futures as cf
import functools
import gzip
import hashlib
import itertools
import json
import math
import os
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import common, contract_builder as cb, families as fams, profile as prof, resources, seeds  # noqa: E402

# memoize the pure power solvers (identical arguments recur across worlds); module behaviour is unchanged
cb.mu_for = functools.lru_cache(maxsize=None)(cb.mu_for)
cb.band_rate = functools.lru_cache(maxsize=None)(cb.band_rate)

H = os.path.expanduser('~')
N = cb.num
V1, MEAS, EST, DECL = 'V1_REFERENCE', 'MEASURED', 'ESTIMATE', 'DECLARED'
GIB = float(1 << 30)
V2ROOT = os.path.join(H, 'day9-ops', 'factory-v2')
LR = os.path.join(H, 'day9-ops', 'nine-family-v1', 'LOCAL-RESEARCH-V1')
ROOTS = os.path.join(H, 'day9-live-roots', 'LOCAL-RESEARCH-V1')
RELEASE = os.path.join(V2ROOT, 'release', '2244f550623d')
AUTH_DIR = os.path.join(LR, 'approved', 'factory', 'FACTORY-PV1-PROD-S05-C12', 'authority')
FACTORS = os.path.join(LR, 'traffic-v2.1', 'TRAFFIC-FACTORS.json')
RHO = os.path.join(os.path.dirname(os.path.dirname(HERE)), 'records', 'p3_d10_rho.json')
Q01 = {'v2': (os.path.join(LR, 'approved', 'C12', 'Q01-V2-TOLERANCES.json'), 'ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b'),
       'v3': (os.path.join(LR, 'approved', 'C13', 'Q01-V3-TOLERANCES.json'), '14e9fc63b7a14891351ab4a1120a393513da08c14e48f4491bd2986dd6de77a5')}
F04_ENVELOPE = os.path.join(V2ROOT, 'proposals', 'F04-V2-TIMEOUT-ENVELOPE.json')
F05F09_BASE = '~/day9-ops/factory-v2/proposals/compound-ic-v2-evidence/V1-F05-F09-BASELINE.json'
REGIMES = ('small_sparse', 'small_dense', 'medium_mixed', 'large_dense')
PROFILES = ('HEALTHY_LOW', 'HEALTHY_NORMAL', 'HEALTHY_HIGH', 'HEALTHY_BURST', 'HEALTHY_QUEUE_PRESSURE', 'HEALTHY_DB_PRESSURE')
FAM = ('F01', 'F02', 'F03', 'F04', 'F05', 'F06', 'F07', 'F08', 'F09')
FACT = {'F01': 'POD_CRASH_RESTART', 'F02': 'LATENCY_DEGRADATION', 'F03': 'SERVICE_ERROR', 'F04': 'DB_LOCK_CONTENTION',
        'F05': 'REDIS_SLOW', 'F06': 'BAD_DEPLOY', 'F07': 'KAFKA_CONSUMER_SLOWDOWN', 'F08': 'RABBIT_CONSUMER_SLOWDOWN', 'F09': 'MINIO_LATENCY'}
FAM_OF_FACT = {v: k for k, v in FACT.items()}
RULE_STATUS = {f: 'PRODUCTION_TARGETFACTS (wave-1 production.TargetFacts)' for f in ('F02', 'F03', 'F04', 'F05')}
RULE_STATUS.update({f: 'AUTHORITY (factory-target: C12 pilot authority EligibleTargets at the most severe rung)' for f in ('F06', 'F09')})
RULE_STATUS.update({f: 'NF_DIAGNOSTIC (NineFamilyTargetFacts NF-TARGET rule; diagnostic, a scientific use needs an approved contract)'
                    for f in ('F01', 'F07', 'F08')})
V2TARGET = {'F06': ('BAD_DEPLOY', 'lr-d4-p14.BAD_DEPLOY.LOW.json'), 'F09': ('MINIO_LATENCY', 'lr-d4-p10.MINIO_LATENCY.LOW.json')}
Q01_REC = {f: ('v3' if f in ('F07', 'F08') else 'v2') for f in FAM}   # V2-SC-1 r3 section 1
CLASS_POOL = {'F05': ('F05', 'F09'), 'F09': ('F05', 'F09')}            # datastore_latency_cache_bypass (C13 science review)
OWN = {'F01': 'target_http', 'F02': 'target_http', 'F03': 'target_http', 'F06': 'target_http',
       'F04': 'slot_ops', 'F05': 'slot_ops', 'F09': 'slot_ops', 'F07': 'queue_msgs', 'F08': 'queue_msgs'}
BAND_FAMILIES = ('F02', 'F05', 'F09')    # p95 series: the baseline band needs per-window op counts
GUARD_INGRESS_MAX_MILLI = 3000
HOST = {'mem_available_bytes': int(50 * GIB), 'mem_available_floor_bytes': int(4 * GIB), 'balloon_bytes': 0}
HOST_SRC = ('(S) host gate: MemAvailable >= 50 GiB at case start (V1 HOST_GATE_DEFAULTS, V2-SC-1 r3 section 0) is the worst admitted '
            'start; the run keeps the guard v4 MemAvailable abort floor 4 GiB; balloon 0')
HOST_VCPU = 16
PAUSE_MEM_GIB, PAUSE_S = 45.0, 30
AUTHORIZATION = {
    'F01': 'PV-F01V-1 visibility authority not adopted (no ADOPTED record; F01-V2-RESOLUTION.PROPOSED: operator adoption of draft 3 '
           '189186c6 needed); A6 excludes blocked families',
    'F02': 'operator traffic-risk hold (AUTONOMY-AUDIT df78d0e8 :101, FINAL-TARGET-140 af6da589, V2-APPROVAL-DECISION-1 A8)',
    'F03': 'U123 re-block (investigation 49e6fc6e; V2-APPROVAL-DECISION-1 A8); lift only via the F03-C4-V2 operator text',
    'F04': 'NOT_QUALIFIED; not pilot-admitted by the C12 authority (route BLOCKED); needs genuine initial qualification and the '
           'lock_timeout runtime (a0119f0) which is not in release 2244f550',
    'COMPOUND': 'no live compound is authorized (operator: do not manufacture authorization for live compounds)'}
CATEGORIES = {1: 'historical small-world calibration assumption', 2: 'workload or planner limitation',
              3: 'measurement or observability limitation', 4: 'experiment-contract design limitation',
              5: 'actual hard resource/safety constraint', 6: 'operator authorization restriction',
              7: 'genuine physical or scientific infeasibility'}
RUNLOG = {'pauses': [], 'started': None, 'judge_calls': 0, 'v2_target_calls': 0, 'cache_hits': 0, 'builds': 0}


# ------------------------------------------------------------------------------------------------ host, release, cache

def meminfo():
    out = {}
    try:
        for line in open('/proc/meminfo'):
            k, v = line.split(':', 1)
            if k in ('MemAvailable', 'Balloon'):
                out[k] = int(v.split()[0])
    except OSError:
        pass
    return out


def wait_for_host(where):
    """Pause (never proceed) while the host balloon is inflated or MemAvailable < 45 GiB."""
    t0 = None
    while True:
        m = meminfo()
        if m.get('Balloon', 0) == 0 and m.get('MemAvailable', 0) >= PAUSE_MEM_GIB * 1024 * 1024:
            break
        if t0 is None:
            t0 = time.time()
            print('PAUSE at %s: %s' % (where, m), file=sys.stderr, flush=True)
        time.sleep(PAUSE_S)
    if t0 is not None:
        RUNLOG['pauses'].append({'where': where, 'seconds': round(time.time() - t0, 1), 'meminfo_kb': meminfo()})


def sha_bytes(b):
    return hashlib.sha256(b).hexdigest()


def release_identity(root):
    man_path = os.path.join(root, 'RELEASE-MANIFEST.json')
    raw = open(man_path, 'rb').read()
    pin = open(man_path + '.sha256').read().split()[0]
    if sha_bytes(raw) != pin:
        raise SystemExit('%s does not match its pin' % man_path)
    man = json.loads(raw)
    bins = dict(reversed(l.split()) for l in open(os.path.join(root, 'out-a', 'SHA256-bin.txt')) if l.strip())
    bdir = os.path.join(root, 'out-a', 'bin')
    out = {'rev': man['rev'], 'repo': man['runtime_image']['ref'].split('@', 1)[0], 'digest': man['runtime_image']['id'],
           'manifest_sha256': pin, 'bin_dir': bdir, 'bins': {}}
    for name in ('world-judge', 'factory-target'):
        p = os.path.join(bdir, name)
        got = common.sha256_file(p)
        if got != bins.get(name) or got != man['binaries_sha256'].get(name):
            raise SystemExit('release tool %s is not the released %s' % (p, bins.get(name)))
        out['bins'][name] = got
    out['lr_plan'] = ('ABSENT: release out-a/bin lists %s; lr-plan exists only as source (src/arena/cmd/lr-plan) and is not built '
                      'or used here (tooling limit)' % sorted(bins))
    return out


class Cache:
    def __init__(self, root):
        self.root = root

    def path(self, kind, *key):
        return os.path.join(self.root, kind, *[str(k) for k in key[:-1]], '%s.json.gz' % key[-1])

    def get(self, kind, *key):
        p = self.path(kind, *key)
        if os.path.exists(p):
            with gzip.open(p, 'rt') as f:
                RUNLOG['cache_hits'] += 1
                return json.load(f)
        return None

    def put(self, kind, obj, *key):
        p = self.path(kind, *key)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        tmp = p + '.tmp'
        with gzip.open(tmp, 'wt') as f:
            json.dump(obj, f, sort_keys=True)
        os.replace(tmp, p)


ENV_RUN = {'PATH': '/usr/bin:/bin', 'ARENA_MINIO_IMAGE_CONTRACT': 'arena.minio-image.v2'}


def judge(rel, cache, regime, profile, seed):
    c = cache.get('judge', regime, profile, seed)
    if c is not None:
        return c
    wait_for_host('world-judge %s %s %d' % (regime, profile, seed))
    argv = [os.path.join(rel['bin_dir'], 'world-judge'), 'judge', regime, profile, str(seed), rel['rev'], rel['repo'], rel['digest']]
    p = subprocess.run(argv, capture_output=True, timeout=300, env=ENV_RUN)
    RUNLOG['judge_calls'] += 1
    out = json.loads(p.stdout) if p.returncode == 0 else {'error': p.stderr.decode()[-600:], 'exit': p.returncode}
    cache.put('judge', out, regime, profile, seed)
    return out


def episode_ids(regime, profile, seed, rev):
    h = lambda kind: 'ep-' + sha_bytes(('arena.v2.world-search|%s|%s|%s|%d|%s' % (kind, regime, profile, seed, rev)).encode())[:20]
    return h('episode'), h('gate-a')


def v2_target(rel, cache, fam, regime, profile, seed):
    c = cache.get('v2target', fam, regime, profile, seed)
    if c is not None:
        return c
    family, auth_name = V2TARGET[fam]
    auth_path = os.path.join(AUTH_DIR, auth_name)
    a = json.load(open(auth_path))
    world = {'arena_image_digest': rel['digest'], 'arena_image_repository': rel['repo'],
             'cluster_cpu_milli': a['deployment']['cluster_cpu_milli'], 'cluster_memory_mib': a['deployment']['cluster_memory_mib'],
             'cluster_pods': a['deployment']['cluster_pods'], 'generation_config_version': a['contracts']['generation_config_version'],
             'generator_sha': rel['rev'], 'load_profile': profile, 'profile_name': a['deployment']['profile_name'], 'regime': regime,
             'seed': seed, 'world_schema_version': a['contracts']['world_schema_version']}
    ep, ga = episode_ids(regime, profile, seed, rel['rev'])
    wait_for_host('factory-target %s %s %s %d' % (fam, regime, profile, seed))
    argv = [os.path.join(rel['bin_dir'], 'factory-target'), '-authority', auth_path, '-world', '/dev/stdin', '-family', family,
            '-seed', str(seed), '-generator-sha', rel['rev'], '-image-digest', rel['digest'], '-episode-id', ep, '-gate-a-episode-id', ga]
    p = subprocess.run(argv, input=json.dumps({'episode': {'world': world}}).encode(), capture_output=True, timeout=300, env=ENV_RUN)
    RUNLOG['v2_target_calls'] += 1
    if p.returncode == 0:
        t = json.loads(p.stdout)
        out = {k: t.get(k) for k in ('verdict', 'detail', 'world_bundle_sha256', 'service_count', 'safe_peak_milli_rps',
                                     'target_milli_rps', 'target_peak_milli_rps', 'target_rule', 'rung', 'authority_sha256')}
        out['eligible_targets'] = t.get('eligible_targets') or []
        out['argv'] = [os.path.basename(argv[0])] + argv[1:]
    else:
        out = {'error': p.stderr.decode()[-600:], 'exit': p.returncode}
    cache.put('v2target', out, fam, regime, profile, seed)
    return out


# ------------------------------------------------------------------------------------------------ world facts

def world_facts(j):
    """Compact facts of one world-judge judgment: per-service multiplicities, A, family targets, downstream closures."""
    jj = j.get('judgment') or {}
    w = {'verdict': jj.get('verdict') or ('JUDGE_ERROR' if 'error' in j else None), 'detail': jj.get('detail') or j.get('error'),
         'safe_peak_milli_rps': jj.get('safe_peak_milli_rps'), 'target_milli_rps': jj.get('target_milli_rps'),
         'service_count': jj.get('service_count'), 'async_provider': jj.get('async_provider'),
         'world_bundle_sha256': jj.get('world_bundle_sha256')}
    if w['verdict'] != 'ELIGIBLE' or not w['target_milli_rps']:
        return w
    lam = w['target_milli_rps'] / 1000.0
    rps = {}
    for t in j['nine_family_targets']:
        rps[t['service']] = max(rps.get(t['service'], 0.0), t['expected_rps'])
    slots = j.get('slots') or {}
    for s in slots:
        rps.setdefault(s, 0.0)
    mult = {s: r / lam for s, r in rps.items()}
    queues = {q['name']: q for q in (j.get('queues') or [])}
    ds_kind = {n: k for k, ns in (j.get('datastores') or {}).items() for n in ns}
    # downstream graph: calls (svc | queue:q -> consumer, backing datastore), routes, datastores
    adj = collections.defaultdict(set)
    for s, sl in slots.items():
        for tgt in (sl.get('calls') or {}).values():
            if tgt.startswith('queue:'):
                q = tgt.split(':', 1)[1]
                adj['svc:' + s].add('q:' + q)
            else:
                adj['svc:' + s].add('svc:' + tgt)
        for lst in (sl.get('routes') or {}).values():
            for tgt in lst:
                adj['svc:' + s].add('svc:' + tgt)
        for d in (sl.get('datastores') or {}).values():
            adj['svc:' + s].add('ds:' + d)
    for q, qq in queues.items():
        adj['q:' + q].add('svc:' + qq['consumer'])
        if qq.get('backing_resource'):
            adj['q:' + q].add('ds:' + qq['backing_resource'])

    def closure(s):
        seen, st = {'svc:' + s}, ['svc:' + s]
        while st:
            for n in adj[st.pop()]:
                if n not in seen:
                    seen.add(n)
                    st.append(n)
        return seen
    clos = {s: closure(s) for s in slots}
    targets = collections.defaultdict(list)
    for t in j['nine_family_targets']:
        f = FAM_OF_FACT.get(t['fault_family'])
        if not f:
            continue
        x = {'service': t['service'], 'slot': t.get('slot', ''), 'expected_rps': t['expected_rps'],
             'min_caller_timeout_ms': t['min_caller_timeout_ms'], 'worst_call_latency_ms': t['worst_call_latency_ms']}
        sl = slots.get(t['service']) or {}
        if f in ('F04', 'F05', 'F09') and x['slot']:
            x['datastore'] = (sl.get('datastores') or {}).get(x['slot'])
        if f in ('F07', 'F08') and x['slot']:
            qn = (sl.get('queues') or {}).get(x['slot'])
            qq = queues.get(qn) or {}
            prod = qq.get('producer')
            pubs = sum(1 for v in ((slots.get(prod) or {}).get('calls') or {}).values() if v == 'queue:' + str(qn)) or 1
            x.update(queue=qn, producer=prod, queue_mult=mult.get(prod, 0.0) * pubs, publishes_per_exec=pubs)
        targets[f].append(x)
    for f in targets:
        targets[f].sort(key=lambda x: (-x['expected_rps'], x['service'], x['slot']))
    w.update(lam=lam, A=sum(rps.values()) / lam, mult=mult, targets=dict(targets), closures={s: sorted(c) for s, c in clos.items()},
             datastore_kinds=collections.Counter(ds_kind.values()), queues=len(queues))
    return w


def independent(w, sa, sb):
    ca, cb_ = set(w['closures'][sa]), set(w['closures'][sb])
    return not (ca & cb_)


def targeted_A(w, s):
    """Upper bound of the downstream HTTP load per request sent directly to s: sum over s's downstream services v of
    mult(v)/mult(s) (s's share of v's load is at most v's total)."""
    ms = w['mult'].get(s) or 0.0
    if ms <= 0:
        return math.inf
    return sum(w['mult'].get(n[4:], 0.0) for n in w['closures'][s] if n.startswith('svc:')) / ms


# ------------------------------------------------------------------------------------------------ measured inputs

class Evidence:
    """Read-only V1 evidence: amplification (sealed guard ledgers), Q01 verdicts, traffic factors, Q01 tolerance records."""

    def __init__(self, amp_path):
        self.amp_path, self.amp_sha = amp_path, common.sha256_file(amp_path)
        self.amp = common.read_json(amp_path)
        self.factors = common.read_json(FACTORS)
        self.factors_sha = common.sha256_file(FACTORS)
        self.rho = common.read_json(RHO)
        self.q01 = {}
        for k, (p, want) in Q01.items():
            got = common.sha256_file(p)
            if got != want:
                raise SystemExit('%s is %s, not the cited %s' % (p, got, want))
            self.q01[k] = common.read_json(p)
        self.stages = self.amp['stages']
        self.v1 = collections.defaultdict(list)
        for c in self.amp['cases']:
            q = os.path.join(ROOTS, c['case'], 'evaluator-private', 'P000002', 'q01', 'Q01-VERDICT.json')
            if not os.path.exists(q):
                continue
            v = json.load(open(q))
            ch = {x['id']: x for x in v['checks']}
            self.v1[c['family']].append({'case': c['case'], 'outcome': v['outcome'], 'tolerances_sha256': v.get('tolerances_sha256'),
                                         'effect': (ch.get('Q01-EFFECT') or {}).get('values') or {},
                                         'effect_status': (ch.get('Q01-EFFECT') or {}).get('status'),
                                         'effect_s': ((ch.get('Q01-WINDOWS') or {}).get('values') or {}).get('effect_s'),
                                         'baseline_rps': ((ch.get('Q01-BASELINE') or {}).get('values') or {}).get('requests_per_s')})
        self.f04 = common.read_json(F04_ENVELOPE) if os.path.exists(F04_ENVELOPE) else None

    def amp_src(self):
        return 'V1-ALL-AMPLIFICATION.json (sha256 %s; tools/v1_dependency_amplification.py, sealed V1 E2 guard ledgers)' % self.amp_sha[:12]

    def criterion(self, f):
        rec = self.q01[Q01_REC[f]]
        act = fams.FAMILIES[f]['actuator']
        return rec['families'][act], 'Q01 %s %s %s' % (Q01_REC[f], Q01[Q01_REC[f]][1][:8], act)

    def amplification(self, f):
        def summ(rows, key):
            v = [(r[key], r['stage']) for r in rows if isinstance(r.get(key), (int, float))]
            return (len(v), max(v)) if v else (0, None)
        out = {}
        rows = [s for s in self.stages if s['family'] == f]
        nf, mf = summ(rows, 'amp_fault')
        nr, mr = summ(rows, 'amp_removal')
        if nf:
            mr = mr or mf
            out['family'] = {'n': min(nf, nr or nf), 'regime': 'small_sparse', 'class_id': f,
                             'fault': N(mf[0], MEAS, self.amp_src() + ' family %s amp_fault max (argmax %s, n=%d)' % (f, mf[1], nf)),
                             'removal': N(mr[0], MEAS, self.amp_src() + ' family %s amp_removal max (argmax %s, n=%d)' % (f, mr[1], nr))}
        if f in CLASS_POOL:
            crow = [s for s in self.stages if s['family'] in CLASS_POOL[f]]
            n1, m1 = summ(crow, 'amp_fault')
            n2, m2 = summ(crow, 'amp_removal')
            out['class'] = {'n': min(n1, n2), 'regime': 'small_sparse', 'class_id': '+'.join(CLASS_POOL[f]),
                            'fault': N(m1[0], MEAS, self.amp_src() + ' class %s amp_fault max (argmax %s, n=%d)' % ('+'.join(CLASS_POOL[f]), m1[1], n1)),
                            'removal': N(m2[0], MEAS, self.amp_src() + ' class %s amp_removal max (argmax %s, n=%d)' % ('+'.join(CLASS_POOL[f]), m2[1], n2))}
        act = fams.FAMILIES[f]['actuator']
        r = (self.rho['rho'].get('E2_by_actuator') or {}).get(act, {}).get('internal')
        if r:
            out['v1_rho'] = N(r, V1, 'records/p3_d10_rho.json E2_by_actuator %s internal' % act)
        else:
            out['v1_rho'] = N(self.factors['kinds']['E2'][f]['internal'], V1, FACTORS + ' E2 %s internal factor (p3_d10_rho has no row)' % f)
        return out

    def kappa(self, f):
        rows = [(s['healthy_ratio'], s['stage']) for s in self.stages if s['family'] == f and (s.get('healthy_ratio') or 0) > 0]
        if rows:
            v, st = max(rows)
            return N(v, MEAS, self.amp_src() + ' %s pre-fault internal / signed L, max of %d (%s)' % (f, len(rows), st))
        rows = [(s['healthy_ratio'], s['stage']) for s in self.stages if (s.get('healthy_ratio') or 0) > 0]
        v, st = max(rows)
        return N(v, MEAS, self.amp_src() + ' pooled all-family pre-fault internal / signed L, max of %d (%s): no positive %s value' % (
            len(rows), st, f))

    def v1_effects(self, f, metric):
        vals = sorted(r['effect'][metric] for r in self.v1[f] if isinstance(r['effect'].get(metric), (int, float)))
        wins = sorted(r['effect_s'] for r in self.v1[f] if isinstance(r.get('effect_s'), (int, float)))
        return vals, wins

    def factor(self, kind, f, key):
        return self.factors['kinds'][kind][f][key]


def family_baseline(ev, f):
    """(baseline block, effect window seconds, notes) for one family's own series; every number labelled."""
    tol, tsrc = ev.criterion(f)
    eff0 = tol['effect'][0]
    metric, crit = eff0['metric'], float(eff0['value'])
    vals, wins = ev.v1_effects(f, metric)
    qsrc = 'V1 Q01 verdicts of %d sealed V1 %s cases (evaluator-private/P000002/q01)' % (len(ev.v1[f]), f)
    win_s = wins[0] if wins else None
    win_src = (N(win_s, MEAS, 'smallest V1 Q01-WINDOWS effect_s, ' + qsrc) if win_s else
               N(225.0, DECL, 'E2 fault ttl 240 s minus the Q01 15 s effect offset (no V1 window)'))
    notes = []
    if f == 'F01':
        b = {'op_sd': N(0.0, DECL, 'target_pod_replaced is a deterministic count (no per-op variance)'),
             'effect': N(1.0, MEAS, 'target_pod_replaced = 1 in %d/%d V1 F01 cases (%s)' % (sum(1 for v in vals if v >= 1), len(vals), qsrc)),
             'criterion': N(0.5, DECL, '%s target_pod_replaced >= 1 expressed as > 0.5 (equivalent for an integer count)' % tsrc)}
        win_src = N(60.0, V1, tsrc + ' effect window [applied, applied + 60 s]')
    elif f in ('F03', 'F06'):
        e = vals[0]
        b = {'op_sd': N(round(math.sqrt(e * (1 - e)), 6), MEAS, 'Bernoulli sd at the smallest V1 effect %.4f (%s)' % (e, qsrc)),
             'effect': N(e, MEAS, 'smallest V1 Q01-EFFECT %s, %s (median %.4f)' % (metric, qsrc, vals[len(vals) // 2])),
             'criterion': N(crit, V1, '%s %s >= %g (cited, unchanged)' % (tsrc, metric, crit))}
    elif f == 'F02':
        b = {'op_sd_s': N(round(0.5 / math.sqrt(12), 6), EST, 'request-latency sd bound: width of the (0.5, 1] s bucket holding the V1 '
                          'F02 fault-phase p95 / sqrt(12) (no per-op baseline export for F02)'),
             'effect_s': N(vals[0], MEAS, 'smallest V1 Q01-EFFECT %s, %s' % (metric, qsrc)),
             'criterion_s': N(crit, V1, '%s %s >= %g (cited, unchanged)' % (tsrc, metric, crit))}
    elif f == 'F05':
        b = {'op_sd_s': N(0.00048, MEAS, F05F09_BASE + ' lr-case-p25 slot_mean_sd x sqrt(ops/window)'),
             'effect_s': N(0.483, MEAS, F05F09_BASE + ' lr-case-p25 slot p95 delta'),
             'criterion_s': N(crit, V1, '%s %s >= %g (cited, unchanged)' % (tsrc, metric, crit)),
             'fault_sd_bound_s': N(0.0722, EST, 'all V1 fault-phase ops in the (0.25, 0.5] bucket: width/sqrt(12)')}
    elif f == 'F09':
        b = {'op_sd_s': N(0.0091, MEAS, F05F09_BASE + ' lr-d2-p02 (worst of 2)'),
             'effect_s': N(0.472, MEAS, F05F09_BASE + ' lr-d2-p06 slot p95 delta'),
             'criterion_s': N(crit, V1, '%s %s >= %g (cited, unchanged)' % (tsrc, metric, crit)),
             'fault_sd_bound_s': N(0.0722, EST, 'all V1 fault-phase ops in the (0.25, 0.5] bucket: width/sqrt(12)')}
    elif f == 'F04':
        ns = sorted(x['ns_non2xx_under_hold'] for x in (ev.f04 or {}).get('lightest_eligible', []))
        e = ns[len(ns) // 2] if ns else 0.0
        crit_ns = float(tol['effect'][1]['value'])
        b = {'op_sd': N(round(math.sqrt(max(e, 1e-9) * (1 - min(e, 1 - 1e-9))), 6), EST, 'Bernoulli sd at the modelled effect'),
             'effect': N(e, EST, 'median ns_non2xx_under_hold of the %d lightest eligible F04 targets, F04-V2-TIMEOUT-ENVELOPE.json '
                         '(C13 LockModel, lock_timeout ON; WORLD INPUT ASSUMPTION lock_timeout_ms = 500)' % len(ns)),
             'criterion': N(crit_ns, V1, '%s ns_non2xx_ratio_delta >= %g (and slot_op_rate_ratio <= %g; cited, unchanged)' % (
                 tsrc, crit_ns, tol['effect'][0]['value']))}
        notes.append('F04 has no sealed V1 E2 case: no measured effect, window or amplification')
    else:   # F07 / F08: rate-dependent queue growth; its power is the EM2 floor
        b = {'op_sd': N(0.0, DECL, 'queue growth is judged as one count; its rate dependence is the adapter EM2 floor'),
             'effect': N(1.5 * crit, DECL, 'C13 F7-EM2 design point g(1) = 1.5 G (the EM2 floor enforces it)'),
             'criterion': N(crit, V1, '%s %s >= %g (cited, unchanged)' % (tsrc, metric, crit))}
        notes.append('V1 %s Q01-EFFECT %s values %s' % (f, metric, vals))
    return b, win_src, {'metric': metric, 'criterion': crit, 'record': tsrc, 'v1_effects': vals, 'v1_effect_windows_s': wins,
                        'v1_outcomes': dict(collections.Counter(r['outcome'] for r in ev.v1[f])), 'notes': notes}


def adapter_bounds(f, t, m_t, o_t, win_s, crit, stress=1.25):
    """Family-adapter bounds (policy.extra_bounds): only floors/caps that the family's own acceptance or a registered rule needs."""
    lo, up = {}, {}
    if f == 'F01':
        need = math.log(20.0) / (1.802 - 0.5)
        lo['f01_visibility'] = {'lam': N(need / m_t if m_t > 0 else 1e9, EST,
                                         'PV-F01V-1 draft 3 (189186c6, UNSIGNED): P_obs(D - 0.5 s) >= 0.95 at the deciding outage D = 1.802 s '
                                         '-> Poisson caller arrivals at the target >= ln 20 / 1.302 s = %.3f rps (P_obs approximated, '
                                         'the draft tool is not re-run)' % need),
                                'class': 'STATISTICAL_POWER', 'detail': 'F01 visibility: target >= %.3f rps at multiplicity %.4g' % (need, m_t)}
    if f == 'F03':
        need = 700.0 / win_s
        lo['f03_c4_n700'] = {'lam': N(need / m_t if m_t > 0 else 1e9, DECL,
                                      'F03-V2-RESOLUTION.PROPOSED rule F03-C4-V2: predicted target calls in the E2 Q01 effect window >= 700 '
                                      '(sup alpha 0.85 %%) over %.1f s = %.3f rps' % (win_s, need)),
                             'class': 'STATISTICAL_POWER', 'detail': 'F03 C4 power: target >= %.3f rps at multiplicity %.4g' % (need, m_t)}
    if f in ('F07', 'F08'):
        G, T, MU = crit, min(226.0, win_s), 1.0   # growth time = the member's own Q01 effect window (226 s measured at ttl 240)
        q = t.get('queue_mult') or 0.0
        lq = max(MU + 1.5 * G / T, (MU + G / T) / 0.85)
        src = ('C13 F7-EM2 (g(1) >= 1.5 G, g(0.85) >= G; T = %.1f s = min(226 s measured, the member effect window), consumption '
               '1/s under the slowdown), G = %g; queue messages per front-door request %.4g (ESTIMATE: producer multiplicity x '
               'publishes per execution)' % (T, G, q))
        lo['queue_growth_em2'] = {'lam': N(lq / q if q > 0 else 1e9, EST, src), 'class': 'STATISTICAL_POWER',
                                  'detail': 'EM2 needs %.3f msg/s on %s' % (lq, t.get('queue'))}
        up['queue_cap_f7g'] = {'lam': N(500.0 / (stress * 240.0 * q) if q > 0 else 1e9, V1,
                                        'C13 F7-G (HARD): stress %.2f x lam q x 240 < 500 (guard v4 queue ceiling)' % stress),
                               'class': 'SAFETY_CEILING', 'detail': 'F7-G queue backlog cap on %s' % t.get('queue')}
    return {'lower': lo, 'upper': up}


def member_inputs(ev, f, t, w, mode, share=1.0):
    lam = w['lam']
    if mode == 'FUTURE_TARGETED':
        m_t = share
        o_t = share * (2.0 if f == 'F04' else 1.0)
        msrc = 'FUTURE targeted load: each member receives %.2f of the targeted rate directly' % share
    else:
        m_t = t['expected_rps'] / lam
        msrc = 'release %s world-judge target expected_rps / world target rate' % RELEASE[-12:]
        if OWN[f] == 'target_http':
            o_t = m_t
        elif OWN[f] == 'slot_ops':
            o_t = m_t * (2.0 if f == 'F04' else 1.0)
        else:
            o_t = t.get('queue_mult') or 0.0
    osrc = {'target_http': 'own series = target HTTP requests', 'queue_msgs': 'own series = queue messages (producer multiplicity x '
            'publishes per execution, ESTIMATE)', 'slot_ops': 'own series = slot ops, %s per execution (model lower bound; V1 '
            'measured/model 1.00-2.05)' % ('2 (query + update)' if f == 'F04' else '1')}[OWN[f]]
    base, win, info = family_baseline(ev, f)
    amp = ev.amplification(f)
    return {'http_mult': N(round(m_t, 6), EST, msrc), 'ops_per_entry': N(round(o_t, 6), EST, osrc),
            'amplification': amp, 'baseline': base,
            'retry_per_load': N(ev.factor('E2', f, 'retry_per_load'), V1, FACTORS + ' E2 %s retry_per_load' % f)}, win, info


def safety_block():
    return {'ceilings': {k: N(v, V1, 'guard v4 (guardbridge.go Ceilings, pin bdaf7c99); (S) V2-SC-1 r3 section 0')
                         for k, v in cb.GUARD_V4_CEILINGS.items()},
            'abort_policy': {'interval_s': 15, 'consecutive': 2, 'mem_available_floor_gib': 4, 'disk_floor_gib': 12}}


def build_contract(ev, env, pdoc, w, members, mode, steps, relationship, cid, extra=None, window_s=720.0, policy_over=None,
                   spr_scale=1.0):
    """members: [(sid, f, target)]; returns the contract (contract_builder.build) and the per-member info."""
    mi_members, infos, eb = {}, {}, {'lower': {}, 'upper': {}}
    share = 1.0 / len(members)
    for (sid, f, t) in members:
        mm, win, info = member_inputs(ev, f, t, w, mode, share)
        mi_members[sid] = mm
        infos[sid] = info
        for st in steps:
            if st['step_id'] == sid and len(members) == 1 and win['value'] < st['ttl_s'] - 15.0:
                st['effect_window_s'] = round(win['value'], 6)
        # the adapter's window is the member's own Q01 effect window [applied + 15 s, cleared] (the V1 minimum for a single E2)
        own = next(st['ttl_s'] for st in steps if st['step_id'] == sid) - 15.0
        b = adapter_bounds(f, t, mm['http_mult']['value'], mm['ops_per_entry']['value'],
                           min(win['value'], 225.0) if len(members) == 1 else own, info['criterion'],
                           stress=(policy_over or {}).get('stress', {}).get('value', 1.25))
        for side in ('lower', 'upper'):
            for k, v in b[side].items():
                eb[side]['%s.%s' % (sid, k)] = v
    fl = [f for _, f, _ in members]
    ks = [ev.kappa(f) for f in fl]
    kappa = max(ks, key=lambda x: x['value'])
    burst = 1.0
    for f in fl:
        burst *= ev.factor('E2', f, 'ingress_burst')
    qd = max(ev.factor('E2', f, 'queue_depth_max') for f in fl)
    if mode == 'FUTURE_TARGETED':
        A = sum(targeted_A(w, t['service']) for _, _, t in members) * share
        a_src = ('FUTURE targeted load: sum over members of the downstream-closure load per targeted request (upper bound '
                 'sum mult(v)/mult(s) over s\'s downstream services) x its share')
        peak = None
    else:
        A, a_src = w['A'], 'release world-judge judge: sum(per-service expected rps) / world target rate'
        peak = N(w['safe_peak_milli_rps'] / 1000.0, EST, 'release world-judge judge safe_peak_milli_rps')
    world = {'sum_http_mult': N(round(A, 6), EST, a_src), 'regime': w['regime']}
    if peak:
        world['safe_peak_rps'] = peak
    if relationship == 'independent':
        world['independence'] = {'proven': True, 'detail': 'ESTIMATE: disjoint downstream closures over world-judge slots (python '
                                 're-implementation of episodeharness proveIndependent; re-prove before any live use)'}
    mi = {'relationship': relationship, 'world': world, 'healthy': {'internal_realized_over_planned': kappa},
          'members': mi_members, 'host': HOST,
          'guard_reference': {'ingress_burst': N(round(burst, 6), V1, FACTORS + ' E2 ingress_burst of %s (product)' % '+'.join(fl)),
                              'ingress_quantum': N(0.15, V1, 'lr_traffic_budget.py INGRESS_QUANTUM'),
                              'spans_per_request': N(float(ev.factors['spans_per_request']) * spr_scale, MEAS if spr_scale == 1.0 else EST,
                                                     FACTORS + ' spans_per_request' + ('' if spr_scale == 1.0 else
                                                     ' x FUTURE world trace sample_ratio %g (lever a)' % spr_scale)),
                              'startup_equiv_s': N(ev.factor('E1', 'all', 'cumulative_s') - 720.0, V1, FACTORS + ' E1 cumulative_s minus 720 s'),
                              'queue_depth': N(qd, V1, FACTORS + ' E2 queue_depth_max (max of %s)' % '+'.join(fl))},
          'window_s': N(window_s, V1 if window_s == 720.0 else DECL, 'episodeharness ObservationWindow 12 min' if window_s == 720.0
                        else 'sensitivity: lengthened observation window'),
          'v1_reference': {'factor_internal': {sid: N(ev.factor('E2', f, 'internal'), V1, FACTORS + ' E2 %s internal' % f) for sid, f, _ in members},
                           'rho_internal': {sid: ev.amplification(f)['v1_rho'] for sid, f, _ in members},
                           'e3_stressed_max': N(0.8 if len(members) > 1 else 1.0, V1, 'lr_traffic_budget_c14.py / P3-D10'),
                           'stress': N(1.25, V1, 'P3-D10'), 'floor_rps': N(1.15, V1, 'lr_traffic_budget.py MIN_TARGET_RPS_PLANNED')}}
    ex = {'max_rps': N(3.0, V1, 'guard ingress_rps_max (M1 traffic-ceiling rule)')}
    if mode == 'RELEASE_WORLD_PLAN':
        ex.update(plans='fixed', fixed_rps=N(w['lam'], EST, 'release world-judge target_milli_rps: the world %s plan' % w['profile']))
    else:
        ex.update(plans='any')
    pol = {'effect_test': 'acceptance_threshold', 'executor': ex, 'extra_bounds': eb}
    if not any(f in BAND_FAMILIES for f in fl):
        pol['band'] = None
    for k, v in (policy_over or {}).items():
        pol[k] = v
    RUNLOG['builds'] += 1
    rec = cb.build(env, pdoc, steps, mi, safety_block(), pol, contract_id=cid)
    return rec, infos


def steps_for(members):
    if len(members) == 1:
        return [{'step_id': members[0][0], 'family': members[0][1], 'offset_s': 180.0, 'ttl_s': 240.0}]
    return [{'step_id': 'a', 'family': members[0][1], 'offset_s': 120.0, 'ttl_s': 240.0},
            {'step_id': 'b', 'family': members[1][1], 'offset_s': 240.0, 'ttl_s': 240.0}]


# ------------------------------------------------------------------------------------------------ ranking and classes

def fnum(x):
    return math.inf if x == 'inf' else -math.inf if x == '-inf' else x


def headroom(rec):
    e = rec['envelope']
    lo, hi = fnum(e['lam_lo']), fnum(e['lam_hi'])
    if not (isinstance(lo, (int, float)) and isinstance(hi, (int, float))) or lo <= 0 or not math.isfinite(lo):
        return 0.0
    return min(hi / lo, 1e6)


MODE_RANK = {'RELEASE_WORLD_PLAN': 2, 'FUTURE_CONTINUOUS': 1, 'FUTURE_TARGETED': 0}


def summary_row(rec, w, members, mode, reachable, infos):
    e, at = rec['envelope'], rec['at_rate'] or {}
    return {'contract_id': rec['contract_id'], 'verdict': rec['verdict'], 'mode': mode,
            'mode_label': {'RELEASE_WORLD_PLAN': 'RELEASE', 'FUTURE_CONTINUOUS': 'FUTURE-CONTINUOUS (WP1 executor option)',
                           'FUTURE_TARGETED': 'FUTURE-TARGETED (WP1 executor option)'}[mode],
            'regime': w['regime'], 'profile': w['profile'], 'partition': w['k'], 'case_id': w['case_id'], 'c': w['c'], 'seed': w['seed'],
            'plan_reachable': reachable, 'world_bundle_sha256': w['world_bundle_sha256'], 'A': round(w['A'], 4),
            'world_rate_rps': w['lam'], 'safe_peak_rps': w['safe_peak_milli_rps'] / 1000.0,
            'targets': [{'step': sid, 'family': f, 'service': t['service'], 'slot': t.get('slot', ''),
                         'expected_rps_at_world_rate': t['expected_rps'], 'rule': RULE_STATUS[f],
                         **({'queue': t['queue'], 'queue_mult': round(t['queue_mult'], 4)} if 'queue' in t else {})}
                        for sid, f, t in members],
            'rate_rps': e['lam_chosen'], 'envelope': [e['lam_lo'], e['lam_hi']], 'lam_lo_from': e['lam_lo_from'],
            'lam_hi_from': e['lam_hi_from'], 'headroom': round(headroom(rec), 4),
            'predicted_internal': (at.get('predicted') or {}).get('internal'),
            'binding': rec['binding'] and {k: rec['binding'][k] for k in ('class', 'constraint', 'detail') if k in rec['binding']},
            'amplification_basis': {sid: m['amplification']['basis'] for sid, m in rec['members'].items()},
            'conditions': rec['conditions'], 'content_sha256': rec['content_sha256']}


def rank_key(r):
    ok = r['verdict'] == 'ADMISSIBLE_CANDIDATE'
    # admissible: release executor first, then plan-reachable, then headroom; inadmissible: closest envelope first
    return (ok, MODE_RANK[r['mode']] if ok else 0, bool(r['plan_reachable']), r['headroom'], MODE_RANK[r['mode']], -r['seed'])


def classify(fam_key, best_by_mode, sens, topo_info, adapter_checks):
    """Operator 7-category classification of one family's (or compound class's) best result."""
    cats = []
    auth = AUTHORIZATION.get(fam_key if not fam_key.startswith('C:') else 'COMPOUND')
    if fam_key.startswith('C:'):
        for f in fam_key[2:].split('+'):
            if f in AUTHORIZATION:
                cats.append({'category': 6, 'detail': '%s: %s' % (f, AUTHORIZATION[f])})
    if auth:
        cats.append({'category': 6, 'detail': auth})
    rel = best_by_mode.get('RELEASE_WORLD_PLAN')
    fut = best_by_mode.get('FUTURE_CONTINUOUS')
    tg = best_by_mode.get('FUTURE_TARGETED')
    best = None
    for r in (rel, fut, tg):
        if r and (best is None or rank_key(r) > rank_key(best)):
            best = r
    primary = None
    if best is None:
        primary = {'category': 2, 'detail': 'no searched world hosts a target for this adapter: %s' % topo_info}
        cats.append(primary)
    elif rel and rel['verdict'] == 'ADMISSIBLE_CANDIDATE':
        primary = {'category': None, 'detail': 'ADMISSIBLE_CANDIDATE under the release executor (world plan rate)'}
    elif (fut and fut['verdict'] == 'ADMISSIBLE_CANDIDATE') or (tg and tg['verdict'] == 'ADMISSIBLE_CANDIDATE'):
        which = fut if fut and fut['verdict'] == 'ADMISSIBLE_CANDIDATE' else tg
        primary = {'category': 2, 'detail': 'admissible only with the %s executor (rate %.4f rps); the release executor runs only the '
                   'world\'s own load-profile rate (best release result: %s)' % (which['mode'], which['rate_rps'],
                                                                                   (rel or {}).get('binding'))}
        cats.append(primary)
    else:
        b = best['binding'] or {}
        cls = b.get('class')
        if cls == 'CAPACITY':
            primary = {'category': 5, 'detail': 'resources.assess shortfall: %s' % b.get('detail')}
        elif cls in ('SAFETY_CEILING', 'V1_PLANNING_BUDGET'):
            if sens.get('calibration') == 'ADMISSIBLE_CANDIDATE':
                primary = {'category': 1, 'detail': '%s binds at the V1 stress 1.25 / 0.9 planning margin; admissible with stress 1.0 and '
                           'margin 1.0 under the unchanged guard ceilings: re-derive (P) from measured evidence (%s)' % (cls, b.get('detail'))}
            elif sens.get('measured_amp_only') == 'ADMISSIBLE_CANDIDATE':
                primary = {'category': 3, 'detail': 'binds only with V1-reference / pooled amplification; a measured single-member '
                           'reference stage on this world could resolve it (%s)' % b.get('detail')}
            else:
                primary = {'category': 5, 'detail': 'hard guard v4 ceiling even at stress 1.0 / margin 1.0: %s' % b.get('detail')}
        elif cls == 'STATISTICAL_POWER':
            if sens.get('window') == 'ADMISSIBLE_CANDIDATE':
                primary = {'category': 4, 'detail': 'power floor exceeds the cap in the V1 240 s fault / 720 s window; admissible with a '
                           'longer pre-registered window (%s)' % b.get('detail')}
            else:
                primary = {'category': 7, 'detail': 'power floor above every cap even with stress 1.0 / margin 1.0 and the doubled window: %s'
                           % b.get('detail')}
        elif cls == 'TOPOLOGY':
            primary = {'category': 2, 'detail': 'world construction: %s' % b.get('detail')}
        else:
            primary = {'category': 2, 'detail': 'executor/planner: %s' % b.get('detail')}
        cats.append(primary)
    for chk in adapter_checks:
        cats.append({k: v for k, v in chk.items() if k != 'blocking'})
    blocking = [c for c in adapter_checks if c.get('blocking')]
    if blocking and (primary is None or primary.get('category') in (None, 2)):
        primary = {k: v for k, v in blocking[-1].items() if k != 'blocking'}
    if best:
        if any('V1 reference rho' in v for v in best['amplification_basis'].values()):
            cats.append({'category': 3, 'detail': 'amplification has no measured V1 evidence (n < 5 and no class pool): V1 reference used'})
        if any('capability class' in v for v in best['amplification_basis'].values()):
            cats.append({'category': 3, 'detail': 'amplification from the capability-class pool (family n < 5)'})
        if any('a transfer, not a measurement' in c for c in best['conditions']):
            cats.append({'category': 3, 'detail': 'amplification measured on small_sparse transferred to %s' % best['regime']})
    seen, out = set(), []
    for c in cats:
        key = (c['category'], c['detail'])
        if key not in seen:
            seen.add(key)
            out.append(dict(c, name=CATEGORIES.get(c['category'], 'none')))
    return primary, out, best


# ------------------------------------------------------------------------------------------------ main search

def parse_range(s):
    out = []
    for part in s.split(','):
        a, _, b = part.partition('-')
        out += list(range(int(a), int(b or a) + 1))
    return out


def v2_ledger_claims():
    p = os.path.join(V2ROOT, 'SEED-LEDGER.jsonl')
    if not os.path.exists(p):
        return {}, None
    st = {}
    for line in open(p):
        e = json.loads(line)
        st.setdefault(e['seed'], e)
    return st, common.sha256_file(p)


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument('--release', default=RELEASE)
    ap.add_argument('--amp', required=True)
    ap.add_argument('--env', required=True)
    ap.add_argument('--out', required=True)
    ap.add_argument('--regimes', default=','.join(REGIMES))
    ap.add_argument('--profiles', default=','.join(PROFILES))
    ap.add_argument('--partitions', default='0-17')
    ap.add_argument('--K', type=int, default=3)
    ap.add_argument('--jobs', type=int, default=4)
    ap.add_argument('--top', type=int, default=5)
    ap.add_argument('--targets-per-family', type=int, default=3)
    a = ap.parse_args(argv)
    try:
        os.nice(max(0, 19 - os.nice(0)))
    except OSError:
        pass
    t_start = time.time()
    RUNLOG['started'] = common.utcnow()
    out = os.path.abspath(os.path.expanduser(a.out))
    for prot in (os.path.join(H, 'day9-ops', 'nine-family-v1'), os.path.join(H, 'day9-live-roots')):
        if out == prot or out.startswith(prot + os.sep):
            raise SystemExit('--out %s is under the protected root %s' % (out, prot))
    os.makedirs(os.path.join(out, 'contracts'), exist_ok=True)
    cache = Cache(os.path.join(out, 'cache'))
    rel = release_identity(a.release)
    ev = Evidence(a.amp)
    env = common.read_json(a.env)
    pdocs = prof.builtin_profiles()
    domain = seeds.candidate_domain(generator_sha256=rel['rev'])
    forbidden = seeds.load_v1_forbidden()
    claims, ledger_sha = v2_ledger_claims()
    regimes, profiles, parts = a.regimes.split(','), a.profiles.split(','), parse_range(a.partitions)

    # ---- regime admission (resources.assess with the measured envelopes and the (S) host gate)
    admission = {}
    for rg in regimes:
        pdoc = pdocs[rg.replace('_', '-')]
        row = {}
        for f in FAM:
            ra = resources.assess(env, pdoc, host=HOST, families=[f])
            row[f] = {'verdict': ra['verdict'], 'need_cpu': round(ra['need']['cpu'], 3), 'need_memory_gib': round(ra['need']['memory'] / GIB, 3),
                      'need_pods': ra['need']['pods'], 'shortfalls': ra['shortfalls'],
                      'host_vcpu_advisory': ('need %.2f cores > %d host vCPU shared by the kind nodes (advisory: requests over-state usage; '
                                             'small_sparse measured usage/requests 0.66)' % (ra['need']['cpu'], HOST_VCPU))
                      if ra['need']['cpu'] > HOST_VCPU else None}
        admission[rg] = {'profile_id': pdoc['profile_id'], 'envelope_source': pdoc['resource_envelope'].get('envelope_source'),
                         'by_family': row, 'verdict': 'OK' if all(r['verdict'] == 'OK' for r in row.values()) else
                         ('PARTIAL' if any(r['verdict'] == 'OK' for r in row.values()) else 'RESOURCE_BLOCKED')}

    # ---- seed candidates
    cands = []
    for k in parts:
        for c in range(a.K):
            s = seeds.derive_seed(domain, k, c)
            why = seeds.forbidden_reason(domain, forbidden, s) or ('V2 ledger: seed already %s' % claims[s]['op'] if s in claims else None)
            cands.append({'k': k, 'c': c, 'seed': s, 'case_id': seeds.case_id(domain, k), 'forbidden': why})
    seed_rec = {'domain': {k: domain[k] for k in ('domain_id', 'status', 'start', 'end', 'partition_size', 'case_id_format')},
                'generator_sha256': rel['rev'], 'derivation': 'seeds.derive_seed (template.go seedAt revision 3), epoch 1 slot 0',
                'K': a.K, 'partitions': parts, 'candidates': len(cands), 'forbidden': [x for x in cands if x['forbidden']],
                'v1_forbidden_sources': forbidden['sources'], 'v2_ledger_sha256': ledger_sha, 'claimed_here': 0,
                'note': 'derivation only: nothing is claimed; a live case must claim its seed in the V2 ledger under an adopted domain '
                        'and grant (v2-fo1 is CANDIDATE); c > 0 is plan-reachable only if every lower c of the partition is skipped '
                        'outcome-blind under the same (regime, profile, family) declared before the draw'}

    # ---- judgments (world-judge for every world; factory-target for F06/F09 on eligible worlds)
    jobs = [(rg, pf, x) for rg in regimes for pf in profiles for x in cands if not x['forbidden']]
    worlds = {}
    with cf.ThreadPoolExecutor(max_workers=a.jobs) as pool:
        futs = {pool.submit(judge, rel, cache, rg, pf, x['seed']): (rg, pf, x) for rg, pf, x in jobs}
        for fu in cf.as_completed(futs):
            rg, pf, x = futs[fu]
            w = world_facts(fu.result())
            w.update(regime=rg, profile=pf, k=x['k'], c=x['c'], seed=x['seed'], case_id=x['case_id'])
            worlds[(rg, pf, x['k'], x['c'])] = w
        vt = [(f, key) for key, w in worlds.items() if w['verdict'] == 'ELIGIBLE' for f in V2TARGET]
        futs = {pool.submit(v2_target, rel, cache, f, key[0], key[1], worlds[key]['seed']): (f, key) for f, key in vt}
        for fu in cf.as_completed(futs):
            f, key = futs[fu]
            worlds[key].setdefault('v2target', {})[f] = fu.result()
    for key, w in worlds.items():
        for f, vtr in (w.get('v2target') or {}).items():
            if vtr.get('verdict') == 'ELIGIBLE' and vtr.get('world_bundle_sha256') != w['world_bundle_sha256']:
                raise SystemExit('factory-target and world-judge judged different bundles for %s' % (key,))
            elig = {(t['service'], t.get('slot', '')) for t in (vtr.get('eligible_targets') or [])} if vtr.get('verdict') == 'ELIGIBLE' else set()
            nf = (w.get('targets') or {}).get(f, [])
            w.setdefault('nf_targets_before_authority', {})[f] = len(nf)
            if 'targets' in w:
                w['targets'][f] = [t for t in nf if (t['service'], t['slot']) in elig]

    # ---- per family: contracts on every world with a target (top targets by expected rps), two executor modes
    def reachable(f, key):
        rg, pf, k, c = key
        for c2 in range(c):
            w2 = worlds.get((rg, pf, k, c2))
            x2 = next(x for x in cands if x['k'] == k and x['c'] == c2)
            if x2['forbidden']:
                continue
            if w2 and w2['verdict'] == 'ELIGIBLE' and (w2.get('targets') or {}).get(f) and w2['target_milli_rps'] <= GUARD_INGRESS_MAX_MILLI:
                return False
        return True

    results = {f: [] for f in FAM}
    contracts = {}
    for key in sorted(worlds):
        w = worlds[key]
        if w['verdict'] != 'ELIGIBLE':
            continue
        pdoc = pdocs[w['regime'].replace('_', '-')]
        for f in FAM:
            for i, t in enumerate((w.get('targets') or {}).get(f, [])[:a.targets_per_family]):
                for mode in ('RELEASE_WORLD_PLAN', 'FUTURE_CONTINUOUS'):
                    cid = 'ws-%s-%s-%s-k%02d-c%d-%s-%s%s-%s' % (f, w['regime'], w['profile'], w['k'], w['c'], t['service'], t['slot'] or 'x', i, mode[:3])
                    mem = [('a', f, t)]
                    rec, infos = build_contract(ev, env, pdoc, w, mem, mode, steps_for(mem), 'single', cid)
                    row = summary_row(rec, w, mem, mode, reachable(f, key), infos)
                    results[f].append(row)
                    contracts[cid] = (rec, w, mem, mode)
        wait_for_host('contracts %s' % (key,))

    # ---- compounds
    def pair_results(fa, fb, modes, max_pairs=3):
        rows = []
        for key in sorted(worlds):
            w = worlds[key]
            if w['verdict'] != 'ELIGIBLE':
                continue
            ta, tb = (w.get('targets') or {}).get(fa, [])[:a.targets_per_family], (w.get('targets') or {}).get(fb, [])[:a.targets_per_family]
            pairs = [(x, y) for x in ta for y in tb if x['service'] != y['service'] and independent(w, x['service'], y['service'])]
            pairs.sort(key=lambda p: -min(p[0]['expected_rps'], p[1]['expected_rps']))
            pdoc = pdocs[w['regime'].replace('_', '-')]
            for i, (x, y) in enumerate(pairs[:max_pairs]):
                mem = [('a', fa, x), ('b', fb, y)]
                for mode in modes:
                    cid = 'ws-%s+%s-%s-%s-k%02d-c%d-p%d-%s' % (fa, fb, w['regime'], w['profile'], w['k'], w['c'], i, mode[:3])
                    rec, infos = build_contract(ev, env, pdoc, w, mem, mode, steps_for(mem), 'independent', cid)
                    rows.append(summary_row(rec, w, mem, mode, None, infos))
                    contracts[cid] = (rec, w, mem, mode)
        return rows

    compounds = {}
    compounds['F05+F09'] = pair_results('F05', 'F09', ('RELEASE_WORLD_PLAN', 'FUTURE_CONTINUOUS', 'FUTURE_TARGETED'))
    compounds['F06+F08'] = pair_results('F06', 'F08', ('RELEASE_WORLD_PLAN', 'FUTURE_CONTINUOUS'))
    generic = {}
    for fa, fb in itertools.combinations(FAM, 2):
        k2 = '%s+%s' % (fa, fb)
        if k2 in compounds:
            continue
        generic[k2] = pair_results(fa, fb, ('RELEASE_WORLD_PLAN', 'FUTURE_CONTINUOUS'), max_pairs=1)

    # ---- sensitivity (classification only; never a contract): calibration, measured-only amplification, window
    def sensitivity(row):
        if row is None:
            return {}
        rec, w, mem, mode = contracts[row['contract_id']]
        pdoc = pdocs[w['regime'].replace('_', '-')]
        rel_ = 'single' if len(mem) == 1 else 'independent'
        out_ = {}
        r1, _ = build_contract(ev, env, pdoc, w, mem, mode, steps_for(mem), rel_, row['contract_id'] + '-sens-cal',
                               policy_over={'stress': N(1.0, DECL, 'sensitivity'), 'planning_margin': N(1.0, DECL, 'sensitivity')})
        out_['calibration'] = r1['verdict']
        r2, _ = build_contract(ev, env, pdoc, w, mem, mode, steps_for(mem), rel_, row['contract_id'] + '-sens-amp',
                               policy_over={'min_evidence_n': 1})
        out_['measured_amp_only'] = r2['verdict']
        st = [dict(s, ttl_s=s['ttl_s'] * 2) for s in steps_for(mem)]
        r3, _ = build_contract(ev, env, pdoc, w, mem, mode, st, rel_, row['contract_id'] + '-sens-win', window_s=1440.0,
                               policy_over={'stress': N(1.0, DECL, 'sensitivity'), 'planning_margin': N(1.0, DECL, 'sensitivity')})
        out_['window'] = r3['verdict']
        out_['window_binding'] = r3['binding'] and r3['binding']['constraint']
        return out_

    def best_by_mode(rows):
        bm = {}
        for r in rows:
            if r['mode'] not in bm or rank_key(r) > rank_key(bm[r['mode']]):
                bm[r['mode']] = r
        return bm

    def top_distinct(rows, n):
        out_, seen = [], set()
        for r in sorted(rows, key=rank_key, reverse=True):
            wk = (r['regime'], r['profile'], r['seed'], r['mode'])
            if wk in seen:
                continue
            seen.add(wk)
            out_.append(r)
            if len(out_) >= n:
                break
        return out_

    def counts(rows):
        c = collections.defaultdict(lambda: collections.Counter())
        for r in rows:
            c[r['mode']][r['verdict']] += 1
            if r['binding']:
                c[r['mode']]['binding:%s:%s' % (r['binding']['class'], r['binding']['constraint'].split('.', 1)[0] if
                                                r['binding']['constraint'].startswith('power') else r['binding']['constraint'])] += 1
        return {m: dict(v) for m, v in c.items()}

    eligible_worlds = [w for w in worlds.values() if w['verdict'] == 'ELIGIBLE']
    matrix = {'schema': 'odys.factory.v2.family-world-matrix.v1', 'status': 'DRAFT (offline search; no seed claimed; no contract adopted)',
              'release': {k: rel[k] for k in ('rev', 'repo', 'digest', 'manifest_sha256', 'bins', 'lr_plan')},
              'inputs': {'environment': {'path': a.env, 'sha256': common.sha256_file(a.env), 'content_sha256': env.get('content_sha256')},
                         'amplification': {'path': a.amp, 'sha256': ev.amp_sha}, 'traffic_factors': {'path': FACTORS, 'sha256': ev.factors_sha},
                         'p3_d10_rho': {'path': RHO, 'sha256': common.sha256_file(RHO)},
                         'q01': {k: {'path': p, 'sha256': s} for k, (p, s) in Q01.items()},
                         'f04_envelope': {'path': F04_ENVELOPE, 'sha256': common.sha256_file(F04_ENVELOPE) if ev.f04 else None},
                         'authorities': {f: {'path': os.path.join(AUTH_DIR, n), 'sha256': common.sha256_file(os.path.join(AUTH_DIR, n))}
                                         for f, (_, n) in V2TARGET.items()},
                         'contract_builder_sha256': common.sha256_file(cb.__file__), 'world_search_sha256': common.sha256_file(__file__),
                         'host_gate': dict(HOST, source=HOST_SRC)},
              'global_conditions': [
                  'contract_builder models the E2 stage only: the in-slot Gate-A stage (same world, FO-1 r2) must pass the same guard '
                  'check with its own measured factors before any live use (V1 frozen GATE_A factors are listed per family in TRAFFIC-FACTORS)',
                  'independence of compound members is an ESTIMATE (disjoint downstream closures over world-judge slots); '
                  'episodeharness proveIndependent must re-prove it',
                  'FUTURE_TARGETED counts the targeted driver as guard ingress (conservative; the guard v4 ingress metric source is not '
                  'modelled here)',
                  'a world is a candidate only: its seed is derived, not claimed (v2-fo1 is CANDIDATE); every contract is DRAFT, '
                  'effective=false, and needs independent review + operator adoption'],
              'search_space': {'regimes': regimes, 'profiles': profiles, 'seeds': seed_rec,
                               'executor_modes': {'RELEASE_WORLD_PLAN': 'release executor: the world\'s own load-profile rate (fixed plan)',
                                                  'FUTURE_CONTINUOUS': 'WP1 executor option (FUTURE, not in the release): front-door rate '
                                                                       'chosen at the contract lam_lo inside [0.25, 3.0] rps',
                                                  'FUTURE_TARGETED': 'WP1 executor option (FUTURE): per-member targeted load (F05+F09)'},
                               'targets_per_family_per_world': a.targets_per_family},
              'regime_admission': admission,
              'world_census': {'judged': len(worlds), 'by_regime_profile': {
                  '%s/%s' % (rg, pf): dict(collections.Counter(w['verdict'] or 'NONE' for w in worlds.values()
                                                               if w['regime'] == rg and w['profile'] == pf))
                  for rg in regimes for pf in profiles},
                  'eligible': len(eligible_worlds),
                  'eligible_with_target': {f: sum(1 for w in eligible_worlds if (w.get('targets') or {}).get(f)) for f in FAM},
                  'async_providers': dict(collections.Counter(w.get('async_provider') or '' for w in eligible_worlds)),
                  'world_rate_le_guard_ingress': sum(1 for w in eligible_worlds if w['target_milli_rps'] <= GUARD_INGRESS_MAX_MILLI)},
              'families': {}, 'compounds': {}, 'generic_pair_scan': {}}
    fam_checks = {}
    for f in FAM:
        rows = results[f]
        bm = best_by_mode(rows)
        sens = sensitivity(max(rows, key=rank_key) if rows else None)
        checks = []
        if f == 'F04':
            s = (ev.f04 or {}).get('summary') or {}
            joint = {tl: v.get('effect_and_drain_ok') for tl, v in sorted((s.get('per_tl') or {}).items(), key=lambda kv: float(kv[0]))}
            checks.append({'category': 2, 'blocking': True, 'detail': 'WORLD INPUT ASSUMPTION lock_timeout_ms (datastores[*].lock_timeout_ms) needs runtime '
                           'a0119f0, absent from release 2244f550 (src has no LockTimeoutMs): the world cannot be constructed by the release'})
            checks.append({'category': 7, 'blocking': True, 'detail': 'under the lock_timeout assumption (and without it: Tl = 240 s) the Q01 effect (slot_op_rate_ratio <= 0.765) and the '
                           'drain bound (D_MAX 4.9 s) are jointly met by 0 of %s eligible targets at every Tl in %s s (F04-V2-TIMEOUT-ENVELOPE, '
                           'C13 LockModel on V1-lane worlds; cited, ESTIMATE; recomputing it on these V2 worlds needs the LockModel, which '
                           'the release binaries do not expose)' % (s.get('per_tl', {}).get('0.5', {}).get('targets'), sorted(joint, key=float))})
            checks.append({'category': 1, 'detail': 'frozen Gate-A F04 traffic factors (L + 557.064 internal, 99.96 retry; TRAFFIC-FACTORS '
                           'v2.1) refuse 364/364 targets: a V1 calibration value, re-derivable only from measured F04 stages'})
        if f in ('F07', 'F08'):
            prov_need = 'kafka' if f == 'F07' else 'rabbitmq'
            nat = sum(1 for w in eligible_worlds if w.get('async_provider') == prov_need)
            if not nat:
                checks.append({'category': 2, 'detail': 'no searched world has the %s async provider naturally; the generator\'s '
                               'RequestedAsyncProvider input (used by V1 requested-provider worlds) is not exposed by the release tools '
                               '(world-judge/factory-target; lr-plan not released)' % prov_need})
        fam_checks[f] = checks
        topo = '%d eligible worlds, %d with a %s target (%s)' % (len(eligible_worlds), sum(1 for w in eligible_worlds if (w.get('targets') or {}).get(f)),
                                                                 f, RULE_STATUS[f])
        primary, cats, best = classify(f, bm, sens, topo, checks)
        matrix['families'][f] = {'name': fams.FAMILIES[f]['name'], 'actuator': fams.FAMILIES[f]['actuator'],
                                 'target_rule': RULE_STATUS[f], 'contracts_built': len(rows), 'counts': counts(rows),
                                 'worlds_with_target': sum(1 for w in eligible_worlds if (w.get('targets') or {}).get(f)),
                                 'acceptance': family_baseline(ev, f)[2],
                                 'best': best, 'best_by_mode': bm, 'top': top_distinct(rows, a.top),
                                 'sensitivity_of_best': sens, 'primary': primary, 'categories': cats}
    for name, rows in list(compounds.items()) + list(generic.items()):
        bm = best_by_mode(rows)
        sens = sensitivity(max(rows, key=rank_key) if rows else None)
        fa, fb = name.split('+')
        topo = '%d eligible worlds; %d host both a %s and a %s target; independent pairs found in %d' % (
            len(eligible_worlds), sum(1 for w in eligible_worlds if (w.get('targets') or {}).get(fa) and (w.get('targets') or {}).get(fb)),
            fa, fb, len({(r['regime'], r['profile'], r['seed']) for r in rows}))
        # a compound inherits every member family's own adapter blockers (e.g. F04's), labelled with the member
        mchecks = [dict(c, detail='%s member: %s' % (f, c['detail'])) for f in (fa, fb) for c in fam_checks.get(f, [])]
        primary, cats, best = classify('C:' + name, bm, sens, topo, mchecks)
        entry = {'contracts_built': len(rows), 'counts': counts(rows), 'best': best, 'best_by_mode': bm,
                 'top': top_distinct(rows, a.top if name in compounds else 2), 'sensitivity_of_best': sens, 'primary': primary,
                 'categories': cats, 'topology': topo}
        (matrix['compounds'] if name in compounds else matrix['generic_pair_scan'])[name] = entry
    if 'F05+F09' in matrix['compounds']:
        matrix['compounds']['F05+F09']['note'] = ('FUTURE_TARGETED = WP1 targeted-load executor option (labelled FUTURE): the member '
                                                  'services receive the load directly; A is the downstream-closure upper bound')

    # ---- write the top contracts (full records) and the matrix
    keep = set()
    for sect in ('families', 'compounds', 'generic_pair_scan'):
        for v in matrix[sect].values():
            for r in (v['top'] or [])[:3 if sect != 'generic_pair_scan' else 1]:
                keep.add(r['contract_id'])
    for cid in sorted(keep):
        rec = contracts[cid][0]
        with open(os.path.join(out, 'contracts', cid + '.json'), 'w') as fh:
            json.dump(rec, fh, indent=1, sort_keys=True)
            fh.write('\n')
    with open(os.path.join(out, 'WORLDS.jsonl'), 'w') as fh:
        for key in sorted(worlds):
            w = worlds[key]
            fh.write(json.dumps({k: v for k, v in w.items() if k not in ('closures', 'mult')}, sort_keys=True, default=dict) + '\n')
    matrix['commands'] = reproduce_commands(a, out)
    matrix = cb._finite(matrix)
    with open(os.path.join(out, 'FAMILY-WORLD-MATRIX.json'), 'w') as fh:
        json.dump(common.stamp(matrix), fh, indent=1, sort_keys=True, default=dict)
        fh.write('\n')
    with open(os.path.join(out, 'FAMILY-WORLD-MATRIX.md'), 'w') as fh:
        fh.write(render_md(matrix))
    RUNLOG['seconds'] = round(time.time() - t_start, 1)
    with open(os.path.join(out, 'RUN-LOG.json'), 'w') as fh:
        json.dump(RUNLOG, fh, indent=1, sort_keys=True)
    names = ['FAMILY-WORLD-MATRIX.json', 'FAMILY-WORLD-MATRIX.md', 'WORLDS.jsonl'] + ['contracts/' + c + '.json' for c in sorted(keep)]
    with open(os.path.join(out, 'SHA256SUMS'), 'w') as fh:
        for n in names:
            fh.write('%s  %s\n' % (common.sha256_file(os.path.join(out, n)), n))
    print(render_md(matrix, brief=True))


def reproduce_commands(a, out):
    rel = os.path.relpath(__file__, os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(HERE)))))
    return ['cd ~/nf-wt-v2-world   # branch factory-v2-world',
            'nice -n 19 python3 -I -B ops/factory/v2/tools/v1_dependency_amplification.py --actuators F-POD-CRASH,F-SERVICE-LATENCY,'
            'F-ERROR-RATE,F-PG-LOCK-CONTENTION,F-REDIS-LATENCY,F-BAD-DEPLOY,F-KAFKA-CONSUMER-SLOWDOWN,F-RABBIT-CONSUMER-SLOWDOWN,'
            'F-MINIO-LATENCY > %s/V1-ALL-AMPLIFICATION.json' % out,
            'nice -n 19 python3 -I -B %s --amp %s --env %s --out %s --regimes %s --profiles %s --partitions %s --K %d --jobs %d' % (
                rel, a.amp, a.env, out, a.regimes, a.profiles, a.partitions, a.K, a.jobs),
            'nice -n 19 python3 -I -B ops/factory/v2/tests/test_v2_contract_builder.py; nice -n 19 python3 -I -B '
            'ops/factory/v2/tests/test_v2_world_search.py',
            '(cache/ holds the raw judge outputs; delete it to re-run every world-judge / factory-target call)']


def _fmt(x, p=4):
    return ('%.*f' % (p, x)) if isinstance(x, (int, float)) and not isinstance(x, bool) else str(x)


def _cand(r):
    if not r:
        return '-'
    t = '; '.join('%s %s%s%s' % (x['family'], x['service'], ('/' + x['slot']) if x['slot'] else '',
                                 (' q=%s' % x['queue']) if x.get('queue') else '') for x in r['targets'])
    return '%s %s %s %s c=%d seed %d; %s; rate %s [%s, %s]; %s' % (
        r['verdict'].replace('_CANDIDATE', ''), r['mode_label'].split(' ')[0], r['regime'], r['profile'], r['c'], r['seed'], t,
        _fmt(r['rate_rps']), _fmt(r['envelope'][0]), _fmt(r['envelope'][1]),
        ('binding %s %s' % (r['binding']['class'], r['binding']['constraint'])) if r['binding'] else 'no binding')


def render_md(m, brief=False):
    L = ['# FAMILY-WORLD-MATRIX (WP4 offline world-construction search; DRAFT)', '']
    if not brief:
        L += ['Release `%s` (manifest `%s`); world-judge `%s`, factory-target `%s`; lr-plan: %s.' % (
            m['release']['rev'][:12], m['release']['manifest_sha256'][:12], m['release']['bins']['world-judge'][:12],
            m['release']['bins']['factory-target'][:12], m['release']['lr_plan']),
            'Seeds: v2-fo1 %s [%d, %d), K=%d per partition, %d candidates, %d forbidden; nothing claimed.' % (
                m['search_space']['seeds']['domain']['status'], m['search_space']['seeds']['domain']['start'],
                m['search_space']['seeds']['domain']['end'], m['search_space']['seeds']['K'], m['search_space']['seeds']['candidates'],
                len(m['search_space']['seeds']['forbidden'])),
            'Worlds judged %d, ELIGIBLE %d; world rate <= 3.0 rps guard ingress: %d; async providers %s.' % (
                m['world_census']['judged'], m['world_census']['eligible'], m['world_census']['world_rate_le_guard_ingress'],
                m['world_census']['async_providers']), '',
            '## Regime admission (resources.assess, measured envelopes, (S) host gate)', '',
            '| regime | verdict | need cpu / mem GiB / pods (F06) | shortfalls | host vCPU advisory |', '|---|---|---|---|---|']
        for rg, v in m['regime_admission'].items():
            r = v['by_family']['F06']
            L.append('| %s | %s | %.2f / %.2f / %s | %s | %s |' % (rg, v['verdict'], r['need_cpu'], r['need_memory_gib'], r['need_pods'],
                                                              '; '.join('%s %s' % (s['dimension'], s.get('detail') or '') for s in r['shortfalls']) or '-',
                                                              r['host_vcpu_advisory'] or '-'))
        L += ['', '## World census (verdicts by regime / profile)', '']
        for k, v in m['world_census']['by_regime_profile'].items():
            L.append('- %s: %s' % (k, v))
        L.append('- eligible worlds with a target, by family: %s' % m['world_census']['eligible_with_target'])
    L += ['', '## Families', '', '| family | worlds w/ target | contracts | best candidate | primary category | all categories |',
          '|---|---|---|---|---|---|']
    for f, v in m['families'].items():
        p = v['primary'] or {}
        L.append('| %s %s | %s | %s | %s | %s | %s |' % (f, v['name'], v['worlds_with_target'], v['contracts_built'], _cand(v['best']),
                                                     ('%s %s' % (p.get('category'), CATEGORIES.get(p.get('category'), 'none'))),
                                                     ', '.join(sorted({str(c['category']) for c in v['categories']}))))
    L += ['', '## Compounds', '', '| compound | contracts | best candidate | primary | categories |', '|---|---|---|---|---|']
    for name, v in list(m['compounds'].items()) + list(m['generic_pair_scan'].items()):
        p = v['primary'] or {}
        L.append('| %s%s | %s | %s | %s | %s |' % (name, '' if name in m['compounds'] else ' (scan)', v['contracts_built'], _cand(v['best']),
                                                 '%s %s' % (p.get('category'), CATEGORIES.get(p.get('category'), 'none')),
                                                 ', '.join(sorted({str(c['category']) for c in v['categories']}))))
    if brief:
        return '\n'.join(L) + '\n'
    L += ['', '## Per-family detail', '']
    for f, v in list(m['families'].items()) + [('C:' + k, x) for k, x in m['compounds'].items()]:
        L += ['### %s' % f, '', '- counts by mode: `%s`' % json.dumps(v['counts'], sort_keys=True),
              '- sensitivity of the best (classification only): `%s`' % json.dumps(v['sensitivity_of_best'], sort_keys=True)]
        for c in v['categories']:
            L.append('- category %s (%s): %s' % (c['category'], c['name'], c['detail']))
        L.append('- top candidates:')
        for r in v['top']:
            L.append('  - `%s` %s (reachable %s; headroom %s; internal %s)' % (r['contract_id'], _cand(r), r['plan_reachable'],
                                                                              r['headroom'], _fmt(r['predicted_internal'], 1)))
        L.append('')
    L += ['## Reproduce', '', '```'] + m['commands'] + ['```', '']
    return '\n'.join(L) + '\n'


if __name__ == '__main__':
    main()
