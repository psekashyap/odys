"""C4: world_search re-run with Workstream A's derived acceptance compiler -> a family x world-class matrix, derived vs inherited.

  nice -n 19 python3 -I -B ops/factory/v2/tools/world_search_v2.py \
      --worlds ~/day9-ops/factory-v2/proposals/world-search/WORLDS.jsonl \
      --inherited ~/day9-ops/factory-v2/proposals/world-search/FAMILY-WORLD-MATRIX.json \
      --out ~/day9-ops/factory-v2/proposals/world-search-v2 [--per-class 3]

What it does (offline, read-only inputs, no cluster, no process, no clock in any record; writes only under --out, never replacing):
  world classes  small_sparse, small_dense, medium_mixed, large_dense: the first --per-class ELIGIBLE worlds of each regime in the
                 outcome-blind (k, c) order of the release-judged WORLDS.jsonl (world-judge / factory-target facts of the release
                 2244f550623d: service count, front-door rate, A, safe peak, per-family NF targets with expected rps); plus
                 `unseen`: the non-preset fixture topology (tests/families/worlds unseen) through world_planner.
  per world      I1 world-profile.v2 (world_planner.to_world_profile of a minimal front door -> target graph with the target's
                 datastore / queue slot) and an I1 world-measurement.v1 that is a PLANNED-RATE MODEL, not a measurement: Poisson
                 arrivals at the judged rates, binomial non-2xx at an ESTIMATE baseline, lognormal latency on the arena (V1)
                 histogram buckets. No V2 healthy-stage measurement exists yet (B's measure_export on a Gate-A stage replaces it).
  per family     I2: the family module's requirements(world_profile, measurement) when it is implemented and conforming
                 (i2_problems == []); otherwise a GENERIC I2 (base.i2_record over derive.MECHANISMS moves and declared default
                 mechanism parameters), labelled i2_source GENERIC (the family module has not been delivered).
  derivation     tools/contract_cli.build_contract (A: acceptance.compile_from_records + contract_builder.build_v2) with the
                 PROPOSED science policy (science_policy.default_policy) and the V2-SC-1 r3 section 0 class-S window bounds.
  matrix cell    per family x class: worlds tried, CONTRACT / REFUSED counts and refusal classes. A refusal whose binding term is
                 the histogram interpolation-bias bound is reported as "REFUSED: histogram resolution" (NOT infeasible: B is adding
                 bucket refinement as a world config); for those worlds the cell also shows the outcome on the same world PLANNED
                 with B's I5 latency_buckets (world_planner, log-spaced 1 ms..10 s, 20 % relative width; the executor's support
                 for the key is B's). Derived effect thresholds of a
                 contract are listed next to the inherited V1 values (acceptance.V1_REFERENCE, comparison labels only), and the
                 inherited world_search (V1 constants) verdict for the same family x regime is shown beside it.
Nothing here adopts, admits, claims a seed or injects.
"""
import argparse
import hashlib
import json
import math
import os
import random
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from v2 import acceptance as acc, common, contract_builder as cb, derive, profile as prof, science_policy as sp, world_planner as wpl  # noqa: E402
from v2.families import registry  # noqa: E402
from v2.iface import world as iw  # noqa: E402
import contract_cli as cli  # noqa: E402

SCHEMA = 'odys.factory.v2.world-search-v2.matrix.v1'
CLASSES = ('small_sparse', 'small_dense', 'medium_mixed', 'large_dense', 'unseen')
PROFILE_OF = {'small_sparse': 'small-sparse', 'small_dense': 'small-dense', 'medium_mixed': 'medium-mixed', 'large_dense': 'large-dense'}
V1_LE = [0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0]          # the arena http histogram buckets (V1)
PLANNED_LB = wpl.latency_buckets(0.001, 10.0, 0.2)   # the planned world config: B's I5 world-overrides latency_buckets (log, 20 %)
FINE_LE = list(PLANNED_LB['bounds_s'])
AT = {'produced': '2026-11-05T09:00:00Z', 'sealed': '2026-11-05T11:45:00Z', 'measured': '2026-11-05T11:50:00Z',
      'derived': '2026-11-05T11:55:00Z', 'freeze': '2026-11-05T12:00:00Z'}   # discovery < segment < seal < measured < derived < freeze
T0 = 1793872800.0                                                                   # 2026-11-05T10:00:00Z (segment start)
STEP, NW = 5.0, 1200   # 100 min of 5 s Gate-A windows (A's estimator needs >= K_REP x the judged windows)
P0 = 0.001                                                                          # ESTIMATE healthy non-2xx fraction (no V2 measurement)
HANDLER_S = 0.01                                                                    # ESTIMATE queue handler time
KIND = {'F04': 'postgres', 'F05': 'redis', 'F07': 'kafka', 'F08': 'rabbitmq', 'F09': 'minio'}
SERIES = {'target_pod_replaced': 'pod', 'target_http_p95_delta_s': 'target', 'target_non2xx_ratio_delta': 'target',
          'slot_op_rate_ratio': 'slot', 'ns_non2xx_ratio_delta': 'namespace', 'slot_datastore_p95_delta_s': 'slot',
          'slot_queue_depth_growth': 'queue', 'slot_lock_timeout_rate': 'slot'}
DECL = 'DECLARED (C4 matrix default; the family module has not delivered its mechanism parameters)'


def P(v, prov='DECLARED', src=DECL):
    return {'value': v, 'provenance': prov, 'source': src, 'at': AT['produced']}


MECH = {'F01': {'replacement_ready_s': P(30.0, 'V1_REFERENCE', 'V1 F01 replacement readiness (no V2 measurement)'), 'target_replicas': P(2.0)},
        'F02': {'latency_ms': P(250.0), 'coverage': P(1.0)}, 'F03': {'error_fraction': P(0.3), 'coverage': P(1.0)},
        'F04': {'expected_slot_op_rate_ratio': P(0.5), 'expected_error_fraction': P(0.5), 'lock_timeout_ms': P(500.0)},
        'F05': {'latency_ms': P(100.0), 'coverage': P(1.0)}, 'F06': {'error_fraction': P(1.0), 'coverage': P(1.0)},
        'F07': {'consumer_concurrency': P(1.0)}, 'F08': {'consumer_concurrency': P(1.0), 'delay_ms': P(2000.0)},
        'F09': {'latency_ms': P(100.0), 'coverage': P(1.0)}}
BOUNDS = {'baseline_s': [30.0, 1200.0], 'pre_injection_s': [30.0, 600.0], 'ttl_s': [30.0, 900.0], 'recovery_s': [30.0, 900.0],
          'total_s': 3599.0 - 600.0, 'source': 'V2-SC-1 r3 section 0 class-S bounds: E2 wall clock 3599 s minus deploy / warm / teardown 600 s',
          'sha256': hashlib.sha256(b'V2-SC-1 r3 section 0 class-S bounds (C4 matrix)').hexdigest(), 'at': '2026-11-01T00:00:00Z',
          'clock_skew_s': {'value': 1.0, 'provenance': 'ESTIMATE', 'source': 'kind single-host clock skew bound', 'at': AT['produced']},
          'safety_policy': {'schema': 'odys.factory.v2.safety-policy.v1', 'sha256': '7' * 64, 'id': 'kind-arena-day9-class-s'},
          'seal_to_freeze_max_s': 1800.0}   # PROVISIONAL class-S seal -> freeze bound (A's test value; no adopted record yet)


# ---------------------------------------------------------------- the planned-rate model segment (NOT a measurement)

def _poisson(rng, lam):
    if lam <= 0:
        return 0
    if lam > 40:
        return max(0, int(round(rng.gauss(lam, math.sqrt(lam)))))
    k, p, L = 0, 1.0, math.exp(-lam)
    while True:
        p *= rng.random()
        if p <= L:
            return k
        k += 1


def _probs(le, mu, sg):
    cdf = [0.5 * (1 + math.erf((math.log(b) - mu) / (sg * math.sqrt(2)))) for b in le]
    out, prev = [], 0.0
    for c in cdf:
        out.append(c - prev)
        prev = c
    return out + [1.0 - prev]


def _multi(rng, n, ps):
    out, left, rest = [], n, 1.0
    for p in ps[:-1]:
        k = rng.binomialvariate(left, min(1.0, p / rest)) if left and rest > 0 else 0
        out.append(k)
        left -= k
        rest -= p
    return out + [left]


def _cum(le, counts):
    c, out = 0, {}
    for b, x in zip(le, counts[:-1]):
        c += x
        out[repr(b)] = c
    out['+Inf'] = c + counts[-1]
    return out


def model_segment(rng, eid, ns_rps, tgt_rps, tgt_median_s, le, slot_rps=None, queue_rps=None):
    tr, te, nr, ne, so, qd, qc, qh = [], [], [], [], [], [], [], []
    pt, pn, ps = _probs(le, math.log(tgt_median_s), 0.5), _probs(le, math.log(0.02), 0.6), _probs(le, math.log(0.002), 0.4)
    lt, ln, ls, wt, wn, wsl = [0] * (len(le) + 1), [0] * (len(le) + 1), [0] * (len(le) + 1), [], [], []
    for _ in range(NW):
        a, b = _poisson(rng, tgt_rps * STEP), _poisson(rng, max(0.0, ns_rps - tgt_rps) * STEP)
        ea, eb = (rng.binomialvariate(a, P0) if a else 0), (rng.binomialvariate(b, P0) if b else 0)
        tr.append(a), te.append(ea), nr.append(a + b), ne.append(ea + eb)
        ct = _multi(rng, a, pt)
        cn = [x + y for x, y in zip(ct, _multi(rng, b, pn))]
        lt, ln = [x + y for x, y in zip(lt, ct)], [x + y for x, y in zip(ln, cn)]
        wt.append(_cum(le, ct)), wn.append(_cum(le, cn))
        if slot_rps:
            o = _poisson(rng, slot_rps * STEP)
            so.append(o)
            cs = _multi(rng, o, ps)
            ls = [x + y for x, y in zip(ls, cs)]
            wsl.append(_cum(le, cs))
        if queue_rps:
            c = _poisson(rng, queue_rps * STEP)
            qc.append(c), qh.append(round(c * HANDLER_S, 6))
            qd.append(0 if rng.random() > queue_rps * HANDLER_S else 1)
    iso = lambda t: common.iso(t) if hasattr(common, 'iso') else __import__('datetime').datetime.fromtimestamp(t, __import__('datetime').timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')  # noqa: E731
    s = {'evidence_id': eid, 'episode_id': 'ep-model-gate-a', 'phase': 'healthy_episode', 'start': iso(T0), 'end': iso(T0 + NW * STEP),
         'step_s': STEP, 'source': 'PLANNED-RATE MODEL (C4 matrix; release-judged rates; not a measurement)',
         'target': {'requests': tr, 'errors': te}, 'namespace': {'requests': nr, 'errors': ne},
         'latency': {'target': _cum(le, lt), 'namespace': _cum(le, ln)}, 'latency_windows': {'target': wt, 'namespace': wn},
         'histogram_bounds_s': {'target': list(le), 'namespace': list(le)}, 'scrape': {'gaps_s': [STEP] * (NW - 1)}}
    if slot_rps:
        s['slot'] = {'ops': so}
        s['latency']['slot'], s['latency_windows']['slot'], s['histogram_bounds_s']['slot'] = _cum(le, ls), wsl, list(le)
    if queue_rps:
        s['queue'] = {'depth': qd, 'consumed': qc, 'handler_s': qh}
    return _bind_files(s)


def _bind_files(s):
    """files_read {export path: sha256 of that series} and sha256 = sha256(files_read) (I1 rule; A M-3 seal binding). MODEL
    paths: the planned-rate model has no stage files, so each path names the series it stands for."""
    s.pop('sha256', None)
    s.pop('files_read', None)
    fr = {'MODEL/prometheus-export/%s.json' % k: common.sha256_obj(v) for k, v in sorted(s.items())
          if k in ('target', 'namespace', 'latency', 'latency_windows', 'slot', 'queue', 'services', 'slots', 'scrape')}
    s['files_read'] = fr
    s['sha256'] = common.sha256_obj(fr)
    return s


def rev12_series(s, svc, slot, kind):
    """I1 rev 1.2 views of the model segment: services{svc} (the target's series) and slots{"svc/slot"} (its datastore / queue
    slot series), cumulative le maps; the legacy target / slot / queue keys stay for derive.py."""
    s['services'] = {svc: {'requests': list(s['target']['requests']), 'errors': list(s['target']['errors']),
                           'latency': dict(s['latency']['target']), 'histogram_bounds_s': list(s['histogram_bounds_s']['target'])}}
    if kind in ('postgres', 'redis', 'minio') and 'slot' in s:
        s['slots'] = {'%s/%s' % (svc, slot): {'kind': 'datastore', 'ops': list(s['slot']['ops']), 'timeouts': [0] * len(s['slot']['ops']),
                                              'latency': dict(s['latency']['slot']), 'histogram_bounds_s': list(s['histogram_bounds_s']['slot'])}}
    elif kind in ('kafka', 'rabbitmq') and 'queue' in s:
        s['slots'] = {'%s/%s' % (svc, slot): dict(s['queue'], kind='queue', handler_mean_s=HANDLER_S)}
    return _bind_files(s)


# ---------------------------------------------------------------- one world -> I1 profile + model measurement

def world_inputs(cls, w, fam, target, le):
    """(world_profile, measurement) for one world fact record w and the family's first target, or (None, refusal)."""
    base = prof.builtin_profiles()[PROFILE_OF.get(cls, 'small-sparse')] if cls != 'unseen' else w['profile']
    svc = target['service']
    fd = 'frontdoor' if svc != 'frontdoor' else 'gateway'
    slot = target.get('slot') or None
    k = KIND.get(fam)
    topo = {'services': [{'name': fd, 'role': 'front_door', 'replicas': 1, 'technology': []},
                         {'name': svc, 'role': 'internal', 'replicas': 1, 'technology': []}],
            'edges': [{'caller': fd, 'callee': svc, 'kind': 'sync', 'rps': target['expected_rps']}], 'datastores': [], 'queues': [],
            'traffic': {'front_door_milli_rps': max(1, min(3000, int(round(w['lam'] * 1000))))},
            'telemetry': {'scrape_interval_s': STEP, 'measured': False, 'source': 'release export step (planned)'}}
    if k in ('postgres', 'redis', 'minio'):
        ds = slot or '%s-0' % k
        topo['services'].append({'name': ds, 'role': 'datastore', 'replicas': 1, 'technology': [wpl.TECH[k]]})
        topo['datastores'].append({'name': ds, 'kind': k, 'users': [svc]})
        slot = ds
    elif k in ('kafka', 'rabbitmq'):
        q = slot or 'queue-0'
        topo['services'] += [{'name': 'consumer-0' if svc != 'consumer-0' else 'consumer-1', 'role': 'internal', 'replicas': 1, 'technology': []}]
        topo['queues'].append({'name': q, 'provider': k, 'producer': svc, 'consumer': topo['services'][-1]['name'],
                               'arrival_rps': target['expected_rps'], 'consumer_rps': 1.0 / HANDLER_S})
        slot = q
    tp = wpl.topology_problems(topo)
    if tp:
        return None, {'class': 'TOPOLOGY', 'reason': '; '.join(tp)}
    gen = {'kind': 'arena-worldgen', 'regime': cls, 'seed': int(w['seed']), 'revision': '2244f550623d'} if cls != 'unseen' else None
    wid = ('%s-%s-k%02d-c%d' % (cls, fam.lower(), w['k'], w['c'])).replace('_', '-')
    planned = {'latency_buckets': PLANNED_LB} if le == FINE_LE else None   # the latency_buckets world is PLANNED by world_planner
    if planned:
        wid += '-lb'
    wp = wpl.to_world_profile(topo, base, wid, 'arena-' + wid[:40].rstrip('-'), AT['produced'], planned, gen,
                              w.get('world_bundle_sha256') or common.sha256_obj(w) if gen else None, producer='ops/factory/v2/tools/world_search_v2.py')
    why = iw.validate_profile(wp)
    if why:
        return None, {'class': 'TOPOLOGY', 'reason': 'I1 profile: ' + '; '.join(why[:3])}
    rng = random.Random('%s|%s|%s|%s' % (cls, fam, w['seed'], len(le)))
    ns = min(w['lam'] * (w.get('A') or 1.0), 290.0)
    seg = model_segment(rng, '%s/gate-a#healthy' % wid, ns, target['expected_rps'], max(0.002, target.get('worst_call_latency_ms', 20) / 2000.0), le,
                        slot_rps=target['expected_rps'] if k in ('postgres', 'redis', 'minio') else None,
                        queue_rps=target['expected_rps'] if k in ('kafka', 'rabbitmq') else None)
    seg = rev12_series(seg, svc if k not in ('kafka', 'rabbitmq') else topo['queues'][0]['consumer'], slot, k)
    m = common.stamp({'schema': iw.MEASUREMENT_SCHEMA, 'measurement_id': wid + '-model', 'world_profile': {'schema': wp['schema'], 'sha256': wp['content_sha256']},
                      'namespace': wp['world']['namespace'],
                      'stage': {'kind': 'gate_a', 'path': 'MODEL/%s' % wid, 'sha256sums_sha256': common.sha256_obj(seg['files_read']), 'sealed_at': AT['sealed']},
                      'exporter': {'tool': 'ops/factory/v2/tools/world_search_v2.py (planned-rate model)', 'sha256': common.sha256_obj({'tool': SCHEMA})},
                      'measured_at': AT['measured'], 'segments': [seg],
                      'notes': ['PLANNED-RATE MODEL: rates are release-judged plans, non-2xx and latency are ESTIMATE; not evidence']})
    why = iw.validate_measurement(m)
    if why:
        return None, {'class': 'MEASUREMENT_INCOMPLETE', 'reason': '; '.join(why[:3])}
    return (wp, m, slot), None


def requirements(ad, fam, wp, m, svc, slot, policy=None):
    import inspect
    try:
        kw = {'policy': policy} if policy is not None and 'policy' in inspect.signature(ad.requirements).parameters else {}
        try:
            r = ad.requirements(wp, m, None, **kw)
        except NotImplementedError:
            raise
        except Exception as e:  # a family that cannot take the standard I3 policy: its own defaults, recorded
            if not kw:
                raise
            r = ad.requirements(wp, m, None)
            r = dict(r, notes=list(r.get('notes') or []) + ['C4: requirements(policy=I3) raised %r; family defaults used' % e])
            r.pop('content_sha256', None)
            r = common.stamp(r)
        if not ad.i2_problems(r):
            return r, 'FAMILY_MODULE (%s)' % ('REQUIREMENTS' if r['status'] == 'REQUIREMENTS' else 'REFUSED %s' % r['refusal']['class'])
        src = 'GENERIC (family module record does not conform: %s)' % ad.i2_problems(r)[0][:120]
    except NotImplementedError:
        src = 'GENERIC (family module not delivered)'
    except Exception as e:
        src = 'GENERIC (family module raised %s)' % type(e).__name__
    moves = dict(derive.MECHANISMS[fam]['moves'])
    sig = [{'metric': x, 'role': 'effect', 'direction': d, 'series': SERIES[x]} for x, d in moves.items()]
    if fam == 'F04':
        sig.append({'metric': 'slot_lock_timeout_rate', 'role': 'effect', 'direction': 'increase', 'series': 'slot'})
        moves['slot_lock_timeout_rate'] = 'increase'
    from v2 import families
    f = families.FAMILIES[fam]
    r = ad.i2_record(wp, requires={k: v for k, v in f['requires'].items()},
                     target_eligibility={'rule': 'first NF target of the release judge (outcome-blind order)',
                                         'eligible': [{'service': svc, 'slot': slot if fam in KIND else None, 'kind': KIND.get(fam, 'kubernetes')}],
                                         'excluded': []},
                     signals=sig, observable_signals=list(f['telemetry']),
                     mechanism={'description': derive.MECHANISMS[fam]['mechanism'], 'moves': moves, 'params': MECH[fam]},
                     quiescence={'queue': fam in ('F07', 'F08'), 'datastore': fam in ('F04', 'F05', 'F09'),
                                 'rules': {'F07': 'K0-K7', 'F08': 'R0-R5'}.get(fam)},
                     producer='ops/factory/v2/tools/world_search_v2.py (GENERIC I2)')
    return r, src


def planned_actuator_params(fr):
    """The planned injection (A 528bec8, M-4): every DECLARED mechanism parameter of the I2 record is the plan's own actuator
    parameter (planning.actuator_params, the field the I5 executor config reads); MEASURED / derived parameters cite the measurement."""
    return {k: dict(v) for k, v in sorted(((fr or {}).get('mechanism') or {}).get('params', {}).items())
            if isinstance(v, dict) and v.get('provenance') == 'DECLARED'}


def planning(fam, cls, w, fr=None):
    N = cb.num
    return {'contract_id': 'c4.%s.%s.k%02d-c%d.c1' % (fam, cls, w['k'], w['c']),
            'actuator_params': planned_actuator_params(fr),
            'steps': [{'step_id': 'a', 'family': fam, 'offset_s': 0.0, 'ttl_s': 0.0}],
            'measured_inputs': {
                'world': {'sum_http_mult': N(float(w.get('A') or 1.0), 'ESTIMATE', 'release world-judge A (planned)'),
                          'safe_peak_rps': N(float(w['safe_peak_milli_rps']) / 1000.0, 'ESTIMATE', 'release world-judge safe peak'),
                          'regime': cls if cls != 'unseen' else 'small_sparse'},
                'healthy': {'internal_realized_over_planned': N(1.0, 'ESTIMATE', 'planned-rate model')},
                'members': {'a': {'http_mult': N(1.0, 'ESTIMATE', 'model'), 'ops_per_entry': N(1.0, 'ESTIMATE', 'model'),
                                  'amplification': {'world': {'fault': N(1.2, 'V1_REFERENCE', 'V1 class pool'), 'removal': N(1.2, 'V1_REFERENCE', 'V1 class pool'),
                                                              'source': 'V1 amplification class pool (no V2 single-member stage)', 'regime': 'small_sparse'}},
                                  'retry_per_load': N(0.05, 'V1_REFERENCE', 'V1')}},
                'guard_reference': {'ingress_burst': N(1.3, 'V1_REFERENCE', 'V1'), 'ingress_quantum': N(0.15, 'V1_REFERENCE', 'V1'),
                                    'spans_per_request': N(3.6, 'V1_REFERENCE', 'V1'), 'startup_equiv_s': N(600.0, 'V1_REFERENCE', 'V1'),
                                    'queue_depth': N(3.0, 'V1_REFERENCE', 'V1')}},
            'safety': {'ceilings': {k: N(v, 'V1_REFERENCE', 'guard v4 class S') for k, v in cb.GUARD_V4_CEILINGS.items()}},
            'capacity': {}}


RES_RE = re.compile(r'minimum effect ([0-9.eE+-]+) s \(threshold [0-9.eE+-]+ s, resolution bias bound ([0-9.eE+-]+) s\)')
# A after review B-1 / M-*: 'at <effect> s (threshold <t> s, full-width interpolation bias bound <b> s, ...)': resolution-bound when the
# bias bound reaches the minimum effect (the check cannot resolve the effect at this histogram layout)
RES2_RE = re.compile(r'at ([0-9.eE+-]+) s \(threshold [0-9.eE+-]+ s, full-width interpolation bias bound ([0-9.eE+-]+) s')


def classify(r):
    """'CONTRACT' | 'REFUSED: histogram resolution' | 'REFUSED: <classes>' (+ details)."""
    if r['status'] == 'CONTRACT':
        return 'CONTRACT'
    ref = r['refusal']
    flat = [x.get('detail', '') if isinstance(x, dict) else str(x) for x in ref['refusals']]
    if flat and all(x.startswith('fault requirements REFUSED: ') for x in flat):
        m = re.search(r"'class': '([A-Z_]+)'", flat[0])
        return 'REFUSED (family I2): %s' % (m.group(1) if m else '?')
    if flat and all('needs a time (at) or an evidence_id' in x for x in flat):
        return 'REFUSED: INPUT (I2 mechanism params carry no at / evidence_id: derive.check_prospective)'
    text = ' '.join(str(x.get('detail', x)) if isinstance(x, dict) else str(x) for x in ref['refusals'])
    classes = ref['class'] if isinstance(ref['class'], list) else [ref['class']]
    items = re.findall(r'([a-z_]+(?:\.[A-Za-z0-9_]+)+): ([^;]*)', text)
    def res_bound(x):
        return 'HISTOGRAM_RESOLUTION' in x or 'resolution)' in x or any(
            abs(float(a) - float(b)) <= 1e-12 * max(1.0, abs(float(b))) for a, b in RES_RE.findall(x)) or any(
            float(b) >= float(a) for a, b in RES2_RE.findall(x))
    # A 528bec8 guard items ('guard power p < q at the collateral departure d') carry no bias bound in their text: the structured
    # diagnostic does (mde.terms.resolution_bias_full_width vs the effect mde.value), so a check is resolution-bound by either
    diag = {}
    for d in ref.get('diagnostics') or []:
        if isinstance(d, dict) and d.get('check'):
            diag.setdefault(d['check'], []).append(d)
    def diag_res_bound(check):
        ds = diag.get(check) or []
        def one(d):
            mde = d.get('mde') or {}
            b, v = (mde.get('terms') or {}).get('resolution_bias_full_width'), mde.get('value')
            return d.get('class') == 'HISTOGRAM_RESOLUTION' or (
                isinstance(b, (int, float)) and isinstance(v, (int, float)) and float(b) >= float(v) * (1 - 1e-12))
        return bool(ds) and all(one(d) for d in ds)
    if items and all(res_bound(x) or diag_res_bound(k) for k, x in items) and set(classes) <= {'STATISTICAL_POWER', 'HISTOGRAM_RESOLUTION'}:
        return 'REFUSED: histogram resolution'
    return 'REFUSED: %s' % '+'.join(sorted(classes))


def derived_vs_v1(fam, r):
    if r['status'] != 'CONTRACT':
        return []
    out = []
    for c in r['acceptance']['checks']:
        key = None
        if c.get('metric') and c['id'].startswith(('effect.', 'recovery.')):
            key = '%s.%s.%s' % (c['id'].split('.')[0], fam, c['metric'])
        elif c['id'] in acc.V1_REFERENCE:
            key = c['id']
        if key in acc.V1_REFERENCE and isinstance(c.get('threshold'), (int, float)):
            v1 = acc.V1_REFERENCE[key]
            out.append({'check': c['id'], 'derived': round(c['threshold'], 6), 'v1_inherited': v1,
                        'ratio_derived_over_v1': round(c['threshold'] / v1, 4) if v1 else None})
    return out


def inherited(old, fam, cls):
    if not old or cls == 'unseen':
        return {'verdict': 'NOT_IN_V1_SEARCH' if cls == 'unseen' else 'NO_RECORD'}
    ra = ((old.get('regime_admission') or {}).get(cls) or {}).get('by_family', {}).get(fam, {})
    top = [t for t in (old['families'].get(fam) or {}).get('top') or [] if t.get('regime') == cls]
    return {'regime_admission': ra.get('verdict'), 'v1_top_candidates': len(top),
            'v1_admissible_candidates': sum(1 for t in top if t.get('verdict') == 'ADMISSIBLE_CANDIDATE'),
            'basis': 'world_search (V1 constants, inherited acceptance), FAMILY-WORLD-MATRIX.json'}


def first_target(w, fam):
    t = (w.get('targets') or {}).get(fam) or []
    return t[0] if t else None


def unseen_world():
    sys.path.insert(0, os.path.join(os.path.dirname(HERE), 'tests', 'families'))
    import worlds as W
    d = W.load('unseen')
    w = d['world']
    targets = {}
    dsk = {x['kind']: x for x in w['datastores']}
    qk = {x['provider']: x for x in w['queues']}
    rps = {s['name']: s['rps'] for s in w['services']}
    lat = {s['name']: s['median_latency_s'] for s in w['services']}
    apps = [s['name'] for s in w['services'] if s['role'] not in ('datastore', 'broker', 'front_door')]
    for fam in sp.FAMILIES:
        k = KIND.get(fam)
        if k in dsk:
            u = dsk[k]['users'][0]
            targets[fam] = [{'service': u, 'slot': dsk[k]['name'], 'expected_rps': rps[u], 'worst_call_latency_ms': lat[u] * 2000}]
        elif k in qk:
            u = qk[k]['producer']
            targets[fam] = [{'service': u, 'slot': qk[k]['name'], 'expected_rps': qk[k]['arrival_rps'], 'worst_call_latency_ms': lat[u] * 2000}]
        elif k is None:
            u = sorted(apps, key=lambda n: -rps[n])[0]
            targets[fam] = [{'service': u, 'slot': '', 'expected_rps': rps[u], 'worst_call_latency_ms': lat[u] * 2000}]
    return {'k': 0, 'c': 0, 'seed': 0, 'lam': w['traffic']['front_door_milli_rps'] / 1000.0, 'A': sum(rps[n] for n in apps) / (w['traffic']['front_door_milli_rps'] / 1000.0),
            'safe_peak_milli_rps': 3000, 'targets': targets, 'profile': d['profile'], 'world_bundle_sha256': d['world_sha256']}


PRODUCTION_LEDGER = os.path.join(os.path.expanduser('~'), 'day9-ops', 'factory-v2', 'run', 'attempts')
PRODUCTION_RUN = os.path.dirname(PRODUCTION_LEDGER)


def ledger_kw(ledger_root):
    """The attempt-ledger keyword for A's build_contract. A's current API (D-STAT-3): exactly one of production_ledger=True (the
    operator CLI only) or test_ledger_root; C4 is never the operator CLI, so it passes test_ledger_root = an explicit scratch root
    (older A: ledger_root). Refused: no root, the production ledger, or anything under ~/day9-ops/factory-v2/run (MINOR-12)."""
    import inspect
    params = inspect.signature(cli.build_contract).parameters
    key = 'test_ledger_root' if 'test_ledger_root' in params else ('ledger_root' if 'ledger_root' in params else None)
    if key is None:
        return {}
    if not ledger_root:
        raise SystemExit('world_search_v2: --ledger-root DIR (a scratch, non-production attempt ledger) is required')
    real, run = os.path.realpath(ledger_root), os.path.realpath(PRODUCTION_RUN)
    if real == run or real.startswith(run + os.sep):
        raise SystemExit('world_search_v2: refusing %s: it is (under) the production run root %s' % (ledger_root, PRODUCTION_RUN))
    return {key: ledger_root}


def run(worlds_path, inherited_path, per_class, ledger_root=None):
    old = json.load(open(inherited_path)) if inherited_path and os.path.isfile(inherited_path) else None
    by, verdicts = {c: [] for c in CLASSES}, {c: {} for c in CLASSES}
    for line in open(worlds_path):
        w = json.loads(line)
        if w.get('regime') in by:
            verdicts[w['regime']][w.get('verdict')] = verdicts[w['regime']].get(w.get('verdict'), 0) + 1
            if w.get('verdict') == 'ELIGIBLE':
                by[w['regime']].append(w)
    by['unseen'] = [unseen_world()]
    verdicts['unseen'] = {'ELIGIBLE (fixture topology)': 1}
    policy = sp.default_policy()
    cells, rows = {}, []
    for fam in sp.FAMILIES:
        ad = registry.ADAPTERS[fam]
        for cls in CLASSES:
            cell = {'family': fam, 'world_class': cls, 'governing': False, 'worlds': 0, 'outcomes': {}, 'i2_source': set(), 'derived_vs_v1': [],
                    'planned_latency_buckets': {}, 'inherited': inherited(old, fam, cls)}
            cell['release_judge_verdicts'] = verdicts[cls]
            # outcome-blind: the first per_class ELIGIBLE worlds (k, c order) that have a target of the family (a world fact)
            chosen = [w for w in by[cls] if first_target(w, fam)][:per_class]
            cell['eligible_worlds'], cell['eligible_with_target'] = len(by[cls]), sum(1 for w in by[cls] if first_target(w, fam))
            if not by[cls]:
                cell['outcomes']['NO ELIGIBLE WORLD (release judge: %s)' % ', '.join('%s %d' % kv for kv in sorted(verdicts[cls].items()))] = 0
            elif not chosen:
                cell['outcomes']['REFUSED: TOPOLOGY (no %s target in any of %d ELIGIBLE worlds)' % (fam, len(by[cls]))] = len(by[cls])
            for w in chosen:
                tgt = first_target(w, fam)
                for le, tag in ((V1_LE, 'v1'), (FINE_LE, 'refined')):
                    built, why = world_inputs(cls, w, fam, tgt, le)
                    if why:
                        o = 'REFUSED: %s (%s)' % (why['class'], why['reason'][:80])
                        r = None
                    else:
                        wp, m, slot = built
                        fr, src = requirements(ad, fam, wp, m, tgt['service'], slot, policy)
                        r = cli.build_contract(wp, m, fr, policy, BOUNDS, planning(fam, cls, w, fr), AT['freeze'], AT['derived'], signer='C4 matrix (not a signer)',
                                               identity={'campaign_id': 'C4-MATRIX', 'cluster_uid': 'none'}, **ledger_kw(ledger_root))
                        o = classify(r)
                    if tag == 'v1':
                        cell['worlds'] += 1
                        cell['outcomes'][o] = cell['outcomes'].get(o, 0) + 1
                        if not why:
                            cell['i2_source'].add(src)
                            cell['derived_vs_v1'] += derived_vs_v1(fam, r)
                        rows.append({'family': fam, 'world_class': cls, 'k': w['k'], 'c': w['c'], 'seed': w['seed'], 'target': tgt['service'],
                                     'buckets': 'V1', 'outcome': o,
                                     'refusals': (r or {}).get('refusal', {}).get('refusals') if r and r['status'] == 'REFUSED' else None})
                        if o != 'REFUSED: histogram resolution':
                            break
                    else:
                        cf = cell['planned_latency_buckets']
                        cf[o] = cf.get(o, 0) + 1
                        if r is not None:
                            cell.setdefault('planned_lb_derived_vs_v1', []).extend(derived_vs_v1(fam, r))
                        rows.append({'family': fam, 'world_class': cls, 'k': w['k'], 'c': w['c'], 'seed': w['seed'], 'target': tgt['service'],
                                     'buckets': 'PLANNED latency_buckets (I5)', 'outcome': o,
                                     'refusals': (r or {}).get('refusal', {}).get('refusals') if r and r['status'] == 'REFUSED' else None})
            cell['i2_source'] = sorted(cell['i2_source'])
            cells['%s|%s' % (fam, cls)] = cell
    res = {'schema': SCHEMA, 'governing': False,
           'governing_note': 'C4 is an offline planning matrix on a PLANNED-RATE MODEL: it never governs a contract, an admission or a '
                             'disposition (MINOR-8 lead ruling); its V1 amplification / retry inputs are V1_REFERENCE labels',
           'classes': list(CLASSES), 'families': list(sp.FAMILIES), 'per_class': per_class,
            'inputs': {'worlds': {'path': worlds_path, 'sha256': hashlib.sha256(open(worlds_path, 'rb').read()).hexdigest()},
                       'inherited': {'path': inherited_path, 'sha256': hashlib.sha256(open(inherited_path, 'rb').read()).hexdigest()} if old else None,
                       'policy': {'policy_id': policy['policy_id'], 'status': policy['status'], 'sha256': policy['content_sha256']},
                       'bounds': BOUNDS['source'], 'measurement': 'PLANNED-RATE MODEL (not a measurement)'},
            'cells': cells, 'rows': rows, 'planned_latency_buckets': PLANNED_LB}
    res['summary'] = summary(res)
    return res


def bucket_of(o):
    if o == 'CONTRACT':
        return 'CONTRACT'
    if o == 'REFUSED: histogram resolution':
        return 'RESOLUTION (V1 buckets; not infeasible)'
    if o.startswith('REFUSED: INPUT (I2 mechanism params'):
        return 'INTERFACE (I2 params undated)'
    if o.startswith('NO ELIGIBLE WORLD') or 'no %s target' in o or o.startswith('REFUSED: TOPOLOGY'):
        return 'WORLD (no target / no eligible world)'
    return 'GENUINE (%s)' % o.split(': ', 1)[-1].split(' (')[0]


def summary(mx):
    """Counts per class of outcome, the V1-bucket pass and the planned latency_buckets pass kept apart."""
    out = {'v1_buckets': {}, 'planned_latency_buckets': {}}
    for r in mx['rows']:
        k = 'v1_buckets' if r['buckets'] == 'V1' else 'planned_latency_buckets'
        b = bucket_of(r['outcome'])
        out[k][b] = out[k].get(b, 0) + 1
    return out


def markdown(mx):
    L = ['# C4 family x world-class matrix: derived (A compiler) vs inherited (V1 world_search)', '',
         '**governing: false** - an offline planning matrix on a planned-rate model; it never governs a contract, admission or disposition.', '',
         'Inputs: release-judged worlds (%s, sha256 %s), the first %d ELIGIBLE worlds per regime plus the unseen fixture topology. '
         'Measurement: a PLANNED-RATE MODEL, not a measurement. Policy %s (%s). Every cell is offline and claims nothing.' % (
             mx['inputs']['worlds']['path'], mx['inputs']['worlds']['sha256'][:12], mx['per_class'], mx['inputs']['policy']['policy_id'],
             mx['inputs']['policy']['status']), '',
         '"REFUSED: histogram resolution" = a p95 check whose minimum effect is the V1 bucket interpolation-bias bound (fail-closed; B is '
         'adding bucket refinement as a world config). It is NOT infeasibility. "lb" shows the outcome on the same world PLANNED with I5 latency_buckets (world_planner) '
         'buckets (not executable today).', '',
         '| family | ' + ' | '.join(mx['classes']) + ' |', '|---|' + '---|' * len(mx['classes'])]
    for fam in mx['families']:
        row = []
        for cls in mx['classes']:
            c = mx['cells']['%s|%s' % (fam, cls)]
            s = '; '.join(('%s x%d' % (k, v)) if v else k for k, v in sorted(c['outcomes'].items()))
            if c['planned_latency_buckets']:
                s += ' (lb: %s)' % '; '.join('%s x%d' % (k, v) for k, v in sorted(c['planned_latency_buckets'].items()))
            inh = c['inherited']
            s += ' / V1: %s' % (inh.get('verdict') or '%s, %d/%d admissible' % (inh.get('regime_admission') or 'ADMITTED', inh['v1_admissible_candidates'], inh['v1_top_candidates']))
            row.append(s.replace('|', '/'))
        L.append('| %s | %s |' % (fam, ' | '.join(row)))
    L += ['', '## Summary: histogram resolution vs genuine refusals', '']
    sm = summary(mx)
    for k in ('v1_buckets', 'planned_latency_buckets'):
        L.append('- %s: %s' % (k, '; '.join('%s %d' % kv for kv in sorted(sm[k].items()))))
    L += ['', '## Derived thresholds vs inherited V1 (contracts only)', '']
    for k, c in sorted(mx['cells'].items()):
        if c['derived_vs_v1']:
            L.append('- %s (%s): ' % (k, ', '.join(c['i2_source'])) + '; '.join('%s derived %s vs V1 %s' % (d['check'], d['derived'], d['v1_inherited'])
                                                                              for d in c['derived_vs_v1'][:6]))
    L += ['', '## Planned latency_buckets world (I5): derived thresholds vs inherited V1', '']
    for k, c in sorted(mx['cells'].items()):
        if c.get('planned_lb_derived_vs_v1'):
            seen = {}
            for d in c['planned_lb_derived_vs_v1']:
                seen.setdefault(d['check'], d)
            L.append('- %s: ' % k + '; '.join('%s %s vs V1 %s (x%s)' % (d['check'], d['derived'], d['v1_inherited'], d['ratio_derived_over_v1'])
                                             for d in list(seen.values())[:8]))
    L += ['', '## I2 source per family', '']
    for fam in mx['families']:
        L.append('- %s: %s' % (fam, ', '.join(sorted({s for cls in mx['classes'] for s in mx['cells']['%s|%s' % (fam, cls)]['i2_source']})) or '-'))
    return '\n'.join(L) + '\n'


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('--worlds', required=True)
    ap.add_argument('--inherited')
    ap.add_argument('--out', required=True)
    ap.add_argument('--per-class', type=int, default=3)
    ap.add_argument('--ledger-root', help='scratch attempt ledger for A\'s build_contract (never the production run/attempts)')
    a = ap.parse_args(argv)
    mx = run(a.worlds, a.inherited, a.per_class, a.ledger_root)
    os.makedirs(a.out, exist_ok=True)
    mx = common.stamp(mx)
    sums = []
    for name, raw in (('C4-MATRIX.json', (json.dumps(mx, indent=1, sort_keys=True) + '\n').encode()), ('C4-MATRIX.md', markdown(mx).encode())):
        p = os.path.join(a.out, name)
        fd = os.open(p, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o444)
        with os.fdopen(fd, 'wb') as fh:
            fh.write(raw)
        sums.append('%s  %s\n' % (hashlib.sha256(raw).hexdigest(), name))
    fd = os.open(os.path.join(a.out, 'SHA256SUMS'), os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o444)
    with os.fdopen(fd, 'w') as fh:
        fh.writelines(sums)
    print(''.join(sums), end='')
    return 0


if __name__ == '__main__':
    sys.exit(main())
