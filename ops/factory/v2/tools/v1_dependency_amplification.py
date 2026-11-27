"""Measured dependency amplification of the V1 datastore-latency families (F05 Redis, F09 MinIO), read-only, stdlib only.

  nice python3 -I -B ops/factory/v2/tools/v1_dependency_amplification.py [--roots DIR] [--approved DIR] [--capture FILE]
      [--actuators F-REDIS-LATENCY,F-MINIO-LATENCY (default) | F-BAD-DEPLOY | ...] > OUT.json

Bounded reads of named files only (no scan of LR/proposals, no cluster, no Prometheus):
  <roots>/<case>/episodes/P000002/plan/targets.json                  which cases inject F-REDIS-LATENCY / F-MINIO-LATENCY
  <roots>/<case>/episodes/P000002/state/GUARD-LEDGER.jsonl          E2 guard v4 ticks (15 s; 30 s-rate metrics)
  <roots>/<case>/episodes/P000002/gate-a/state/GUARD-LEDGER.jsonl   GATE_A guard ticks
  <roots>/<case>/evaluator-private/P000002/experiment-truth/*.json   injection_time / fault_removed_at
  <approved>/factory/*/preflight/<case>.preflight.json              the signed prediction (A, lam, L, per-stage predicted)
  <capture>                                                         traffic-v2.1 EMPIRICAL-CAPTURE.json (E2 F05/F09 rows)

Per E2 stage:
  pre        mean internal_http_rps / ingress_rps over ticks in [inject - 200 s, inject - 5 s)
  fault      ticks in [inject + 30 s, removed] (the 30 s rate window fully inside the fault)
  removal    ticks in (removed, removed + 45 s] (post-removal backlog drain)
  amp_fault  = max fault internal / pre mean        amp_removal = max removal internal / pre mean
  rho        = guard max / signed preflight prediction (the C13 P3-D10 definition), also fault-only.
Family and capability-class ("datastore_latency_cache_bypass": F05 + F09, one mechanism per the C13 science review) maxima are
reported with n and the arg-max stage.
"""
import argparse
import datetime
import glob
import json
import os
import statistics
import sys

HOME = os.path.expanduser('~')
ALL_ACT = {'F-POD-CRASH': 'F01', 'F-SERVICE-LATENCY': 'F02', 'F-ERROR-RATE': 'F03', 'F-PG-LOCK-CONTENTION': 'F04',
           'F-REDIS-LATENCY': 'F05', 'F-BAD-DEPLOY': 'F06', 'F-KAFKA-CONSUMER-SLOWDOWN': 'F07',
           'F-RABBIT-CONSUMER-SLOWDOWN': 'F08', 'F-MINIO-LATENCY': 'F09'}
ACT = {'F-REDIS-LATENCY': 'F05', 'F-MINIO-LATENCY': 'F09'}
CLASS_OF = {'F05': 'datastore_latency_cache_bypass', 'F09': 'datastore_latency_cache_bypass'}


def ts(s):
    s = s.rstrip('Z')
    if '+' in s[19:]:
        s = s[:19 + s[19:].index('+')]
    base, frac = (s.split('.') + ['0'])[:2]
    return datetime.datetime.strptime(base, '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc).timestamp() + float('0.' + frac[:6])


def ticks(path):
    out = []
    with open(path) as f:
        for line in f:
            r = json.loads(line)
            m = (r.get('data') or {}).get('observed', {}).get('metrics') if r.get('stage') == 'TICK' else None
            if m:
                out.append((ts(r['at']), m, (r['data']['observed'].get('trace') or {}).get('retained')))
    return out


def fnum(x):
    return float(x) if isinstance(x, (int, float)) and not isinstance(x, bool) else None


def stage_max(tk):
    keys = ('ingress_rps', 'internal_http_rps', 'retry_rps', 'cumulative_http_requests', 'queue_depth_max')
    mx = {k: max([fnum(m.get(k)) or 0.0 for _, m, _ in tk] or [0.0]) for k in keys}
    mx['trace_retained'] = max([t or 0 for *_, t in tk] or [0])
    return mx


def case(roots, approved, c):
    e = os.path.join(roots, c, 'episodes', 'P000002')
    faults = json.load(open(os.path.join(e, 'plan', 'targets.json')))['episode']['faults']
    act = next(iter(faults))
    if act not in ACT:
        return None
    tr = json.load(open(sorted(glob.glob(os.path.join(roots, c, 'evaluator-private', 'P000002', 'experiment-truth', '*.json')))[0]))
    inj, rem = ts(tr['injection_time']), ts(tr['fault_removed_at'])
    e2 = ticks(os.path.join(e, 'state', 'GUARD-LEDGER.jsonl'))
    ga_p = os.path.join(e, 'gate-a', 'state', 'GUARD-LEDGER.jsonl')
    ga = ticks(ga_p) if os.path.exists(ga_p) else []

    def sel(lo, hi, k):
        return [fnum(m.get(k)) for t, m, _ in e2 if lo <= t <= hi and fnum(m.get(k)) is not None]
    pre_i, pre_g = sel(inj - 200, inj - 5, 'internal_http_rps'), sel(inj - 200, inj - 5, 'ingress_rps')
    flt, post = sel(inj + 30, rem, 'internal_http_rps'), sel(rem + 1e-6, rem + 45, 'internal_http_rps')
    row = {'case': c, 'family': ACT[act], 'actuator': act, 'target': {k: faults[act].get(k) for k in ('service', 'slot', 'params')},
           'regime': None, 'E2': {'max': stage_max(e2), 'ticks': len(e2)}, 'GATE_A': {'max': stage_max(ga), 'ticks': len(ga)}}
    wf = sorted(glob.glob(os.path.join(e, 'run', 'world-artifacts', 'worlds', '*.json')))
    if wf:
        gi = json.load(open(wf[0])).get('GenerationInput') or {}
        row['regime'], row['seed'], row['load_profile'] = gi.get('regime'), gi.get('seed'), gi.get('load_profile')
    if pre_i and flt:
        p = statistics.mean(pre_i)
        row['E2'].update(pre_internal_mean=p, pre_ingress_mean=statistics.mean(pre_g) if pre_g else None,
                         fault_internal_max=max(flt), fault_internal_mean=statistics.mean(flt),
                         removal_internal_max=max(post) if post else None,
                         amp_fault=max(flt) / p, amp_fault_mean=statistics.mean(flt) / p,
                         amp_removal=(max(post) / p) if post else None)
    pf = sorted(glob.glob(os.path.join(approved, 'factory', '*', 'preflight', c + '.preflight.json')))
    if pf:
        d = json.load(open(pf[0]))
        s = [x for x in d['traffic_budget']['slots'] if x['episode_mode'] != 'HEALTHY'][0]
        pr = {k: v['predicted'] for k, v in s['stages']['E2'].items() if isinstance(v, dict)}
        pg = {k: v['predicted'] for k, v in s['stages']['GATE_A'].items() if isinstance(v, dict)}
        row['preflight'] = {'path': os.path.relpath(pf[0], approved), 'A': s['amplification'], 'lam': s['front_door_rps'],
                            'L': s['namespace_rps'], 'target_expected_rps': s.get('target_expected_rps'), 'E2': pr, 'GATE_A': pg}
        mx = row['E2']['max']
        row['rho'] = {'E2.internal': mx['internal_http_rps'] / pr['internal'],
                      'E2.internal_fault_only': (row['E2'].get('fault_internal_max') or 0) / pr['internal'],
                      'E2.ingress': mx['ingress_rps'] / pr['ingress'], 'E2.cumulative': mx['cumulative_http_requests'] / pr['cumulative'],
                      'E2.trace': mx['trace_retained'] / pr['trace'],
                      'GATE_A.internal': row['GATE_A']['max']['internal_http_rps'] / pg['internal'] if pg.get('internal') else None,
                      'healthy_realized_over_planned': (row['E2'].get('pre_internal_mean') or 0) / s['namespace_rps']}
    return row


def summarize(rows, key):
    vals = [(r[key], r['stage']) for r in rows if r.get(key) is not None]
    if not vals:
        return {'n': 0}
    v, s = max(vals)
    return {'max': v, 'argmax': s, 'n': len(vals), 'median': statistics.median([x for x, _ in vals])}


def main(argv=None):
    ap = argparse.ArgumentParser()
    ap.add_argument('--roots', default=os.path.join(HOME, 'day9-live-roots', 'LOCAL-RESEARCH-V1'))
    ap.add_argument('--approved', default=os.path.join(HOME, 'day9-ops', 'nine-family-v1', 'LOCAL-RESEARCH-V1', 'approved'))
    ap.add_argument('--capture', default=os.path.join(HOME, 'day9-ops', 'nine-family-v1', 'LOCAL-RESEARCH-V1', 'traffic-v2.1',
                                                      'EMPIRICAL-CAPTURE.json'))
    ap.add_argument('--actuators', default='F-REDIS-LATENCY,F-MINIO-LATENCY')
    a = ap.parse_args(argv)
    ACT.clear()
    ACT.update({x: ALL_ACT[x] for x in a.actuators.split(',')})
    rows, unsealed = [], []
    for c in sorted(os.listdir(a.roots)):
        t = os.path.join(a.roots, c, 'episodes', 'P000002', 'plan', 'targets.json')
        if not os.path.exists(t) or next(iter(json.load(open(t))['episode']['faults'])) not in ACT:
            continue
        # only sealed stages: a case still running (no stage SHA256SUMS or no experiment truth) is skipped, never read further
        if not os.path.exists(os.path.join(a.roots, c, 'episodes', 'P000002', 'SHA256SUMS')) or not glob.glob(
                os.path.join(a.roots, c, 'evaluator-private', 'P000002', 'experiment-truth', '*.json')):
            unsealed.append(c)
            continue
        r = case(a.roots, a.approved, c)
        if r:
            rows.append(r)
    flat = [{'stage': r['case'], 'family': r['family'], 'regime': r.get('regime'), 'amp_fault': r['E2'].get('amp_fault'),
             'amp_removal': r['E2'].get('amp_removal'), 'rho_internal': (r.get('rho') or {}).get('E2.internal'),
             'rho_internal_fault_only': (r.get('rho') or {}).get('E2.internal_fault_only'),
             'healthy_ratio': (r.get('rho') or {}).get('healthy_realized_over_planned')} for r in rows]
    cap = []
    if os.path.exists(a.capture):
        for x in json.load(open(a.capture)):
            if x.get('arm') == 'E2' and x.get('family') in set(ACT.values()) and x.get('fault_internal_factor') is not None:
                cap.append({'stage': x['stage'], 'family': x['family'], 'regime': 'small_sparse (empirical capture, %s)' % x.get('load_profile'),
                            'amp_fault': x['fault_internal_factor'], 'amp_removal': None, 'rho_internal': None,
                            'rho_internal_fault_only': None, 'healthy_ratio': None,
                            'pre_internal_median': x.get('pre_internal_median'), 'fault_internal_max': x.get('fault_internal_max')})
    allr = flat + cap
    out = {'schema': 'odys.factory.v2.v1-dependency-amplification.v1', 'cases': rows, 'stages': allr, 'families': {}}
    if unsealed:
        out['skipped_unsealed'] = unsealed
    fams = sorted(set(ACT.values()))
    for fam in fams:
        fr = [x for x in allr if x['family'] == fam]
        out['families'][fam] = {k: summarize(fr, k) for k in ('amp_fault', 'amp_removal', 'rho_internal', 'rho_internal_fault_only',
                                                              'healthy_ratio')}
    cls = sorted({CLASS_OF.get(f, f) for f in fams})
    out['class'] = {'class_id': '+'.join(cls), 'families': fams,
                    **{k: summarize(allr, k) for k in ('amp_fault', 'amp_removal', 'rho_internal', 'rho_internal_fault_only',
                                                       'healthy_ratio')}}
    json.dump(out, sys.stdout, indent=1, sort_keys=True)
    print()


if __name__ == '__main__':
    main()
