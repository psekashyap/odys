"""F06 test fixtures (family workstream C-F06). SYNTHETIC, deterministic, never evidence.

Data files (regenerate with the command below; the tests pin byte equality):
  p00-19svc.json        a raw fixture world in the shared fixture schema: 19 arena-node services at replicas 1 (+ Redis and
                        PostgreSQL), the shape of Run 1's p00 world, with finer latency buckets (so the post-recovery p95 is
                        resolvable); derived guard floor 21;
  gate-a.json           p00-19svc only: its I1 `measurement.gate_a` (rollout_s, undo_s, harness_check_latency_s, ... as {value,
                        provenance, source, at, evidence_id}) and the release-runtime record whose {schema, sha256} ref goes into
                        `profile.release_runtime`.
Hand-authored (NOT regenerated, never derived from science_policy.default_policy: LEAD ruling FAMILY-ROUND3 3):
  science-policy.json   {note, policy}: the family-owned I3 science-policy.v1 the tests run under.
views(name) -> (world_profile, measurement, overrides, policy) for F06Adapter.requirements(wp, m, ov, policy=policy):
  - the shared worlds (tests/families/worlds, never edited): EXACTLY as given (r3: gate_a, release_runtime on the worldgen worlds,
    latency.namespace, segment.services); a discovered world (unseen) carries no release_runtime;
  - p00-19svc: the world_planner profile of p00-19svc.json + release_runtime, and an I1 measurement with one healthy segment carrying
    target (front door), namespace, segment.services for every other app service, cumulative latency.target / latency.namespace with
    histogram_bounds_s, scrape gaps, and gate_a. Dated as the r3 shared worlds: discovery < Gate-A < segment < seal < export.

  cd ops/factory && nice -n 19 python3 -I -B v2/tests/fixtures/families/f06/make_fixtures.py
"""
import copy
import hashlib
import json
import math
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
OPS_FACTORY = os.path.abspath(os.path.join(HERE, '..', '..', '..', '..', '..'))
FAMILIES_TESTS = os.path.join(OPS_FACTORY, 'v2', 'tests', 'families')
for p in (OPS_FACTORY, FAMILIES_TESTS):
    if p not in sys.path:
        sys.path.insert(0, p)
import worlds as W  # noqa: E402
from v2 import common, world_planner as wpl  # noqa: E402
from v2.families import f06  # noqa: E402

PROVENANCE = 'SYNTHETIC test fixture (C-F06): not measured, never evidence'
FINE_BOUNDS = [0.005, 0.01, 0.015, 0.02, 0.025, 0.03, 0.035, 0.04, 0.045, 0.05, 0.06, 0.07, 0.08, 0.09, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0]
NAMES = W.NAMES + ('p00-19svc',)
P00_GATE_A_AT = '2026-11-03T23:41:00Z'   # discovery (W.PRODUCED_AT 23:40) < Gate-A < segment 23:42-23:57 < seal < export
P00_SEGMENT = ('2026-11-03T23:42:00Z', '2026-11-03T23:57:00Z')
P00_SEALED_AT = '2026-11-03T23:58:00Z'
P00_MEASURED_AT = '2026-11-03T23:59:00Z'


def u(*key):
    """Deterministic uniform [0, 1) from a key."""
    return int(hashlib.sha256('|'.join(str(k) for k in key).encode()).hexdigest()[:13], 16) / float(16 ** 13)


def series(total, windows, key):
    """`windows` per-window counts summing exactly to `total`, with deterministic mean-preserving jitter."""
    base, rem = divmod(int(total), windows)
    xs = [base + (1 if i < rem else 0) for i in range(windows)]
    amp = max(1, int(round(base ** 0.5)))
    for i in range(0, windows - 1, 2):
        d = int(round((u(key, i) - 0.5) * 2 * amp))
        d = max(-xs[i], min(d, xs[i + 1]))
        xs[i] += d
        xs[i + 1] -= d
    return xs


def le(b):
    return repr(b) if b != int(b) else '%.1f' % b


def cumulative(counts):
    out, c = [], 0
    for x in counts:
        c += x
        out.append(c)
    return out


def _hist(total, median):
    """A latency histogram over FINE_BOUNDS (+Inf bucket empty): log-normal shape (sigma 0.35) around `median`, deterministic."""
    weights = []
    for lo, hi in zip([0.0] + FINE_BOUNDS[:-1], FINE_BOUNDS):
        mid = (lo + hi) / 2
        weights.append(math.exp(-((math.log(mid) - math.log(median)) ** 2) / (2 * 0.35 ** 2)) * (hi - lo) / mid)
    weights.append(0.0)
    s = sum(weights)
    counts = [int(total * w / s) for w in weights]
    counts[max(range(len(counts)), key=lambda i: weights[i])] += total - sum(counts)
    return {'bounds_s': list(FINE_BOUNDS), 'counts': counts, 'total': total}


def p00_doc():
    small = W.load('small')
    names = ['svc-%03d' % i for i in range(19)]
    services, edges = [], []
    for i, n in enumerate(names):
        rps = round(1.4 if i == 0 else 0.5 + 0.9 * u('p00', n, 'rps'), 3)
        services.append({'median_latency_s': round(0.012 + 0.02 * u('p00', n, 'lat'), 4), 'name': n, 'replicas': 1,
                         'role': 'front_door' if i == 0 else 'internal', 'rps': rps, 'technology': [], 'workload_kind': 'deployment'})
        if i:
            edges.append({'callee': n, 'caller': names[(i - 1) // 2], 'kind': 'sync', 'rps': rps})
    services += [{'median_latency_s': 0.002, 'name': 'ds-redis-0', 'replicas': 1, 'role': 'datastore', 'rps': 0.9, 'technology': ['cache.redis'],
                  'workload_kind': 'statefulset'},
                 {'median_latency_s': 0.004, 'name': 'ds-pg-0', 'replicas': 1, 'role': 'datastore', 'rps': 0.6, 'technology': ['db.postgres'],
                  'workload_kind': 'statefulset'}]
    edges += [{'callee': 'ds-redis-0', 'caller': 'svc-004', 'kind': 'sync', 'rps': 0.9}, {'callee': 'ds-pg-0', 'caller': 'svc-005', 'kind': 'sync', 'rps': 0.6}]
    world = {'datastores': [{'kind': 'redis', 'name': 'ds-redis-0', 'users': ['svc-004']},
                            {'kind': 'postgres', 'lock_timeout_ms': None, 'name': 'ds-pg-0', 'users': ['svc-005']}],
             'edges': edges, 'queues': [], 'regime': 'small_sparse', 'services': services,
             'telemetry': {'observed_gaps_s': [15, 15, 15], 'scrape_interval_s': 15, 'signals': ['metrics', 'traces', 'kube_state', 'kube_events']},
             'topology_class': 'sparse',
             'traffic': {'front_door_milli_rps': 1400, 'ingress_ceiling_milli_rps': 3000, 'internal_ceiling_milli_rps': 300000, 'targeted_load_milli_rps': {}}}
    dur = 900
    seg_services = {s['name']: {'errors': 0, 'latency': _hist(int(round(s['rps'] * dur)), s['median_latency_s']), 'requests': int(round(s['rps'] * dur))}
                    for s in services}
    healthy = {'duration_s': dur, 'queues': {}, 'scrape': {'gaps_s': [15, 15, 15], 'interval_s': 15}, 'segment': 'healthy',
               'services': seg_services, 'stage': 'gate-a'}
    healthy['sha256'] = common.sha256_obj(healthy)
    return {'schema': W.SCHEMA, 'fixture_id': 'f06-p00-19svc', 'provenance': PROVENANCE + ' (the shape of Run 1 p00: 19 services, replicas 1)',
            'profile': small['profile'], 'world': world, 'world_sha256': common.sha256_obj(world), 'measurement': {'segments': [healthy]}}


def raw(name):
    if name in W.NAMES:
        return W.load(name)
    with open(os.path.join(HERE, name + '.json')) as fh:
        doc = json.load(fh)
    why = W.problems(doc)
    if why:
        raise ValueError('%s: %s' % (name, why))
    return doc


def release_runtime(name):
    """The synthetic release-runtime record (pinned good / bad-v1 digests) whose ref is profile.release_runtime."""
    good = 'sha256:' + hashlib.sha256(('good|' + name).encode()).hexdigest()
    bad = 'sha256:' + hashlib.sha256(('bad|' + name).encode()).hexdigest()
    return {'schema': f06.RELEASE_RUNTIME_SCHEMA, 'image_repository': 'arena-node', 'good_digest': good, 'bad_reference': 'arena-node@' + bad,
            'recipe_sha256': hashlib.sha256(('recipe|' + name).encode()).hexdigest(), 'provenance': PROVENANCE}


def base_profile(name):
    if name in W.NAMES:
        return W.world_profile(name)
    doc = raw(name)
    return wpl.to_world_profile(doc['world'], doc['profile'], 'fixture-' + name, 'arena-fixture-' + name, W.PRODUCED_AT, {},
                                {'kind': 'arena-worldgen', 'regime': doc['world']['regime'], 'seed': 0, 'revision': '938618d'},
                                doc['world_sha256'], producer='ops/factory/v2/tests/fixtures/families/f06/make_fixtures.py (SYNTHETIC)')


def profile(name):
    if name in W.NAMES:
        return W.world_profile(name)
    wp = dict(base_profile(name))
    wp.pop('content_sha256', None)
    rt = release_runtime(name)
    wp['release_runtime'] = {'schema': rt['schema'], 'sha256': common.sha256_obj(rt)}
    wp = common.stamp(wp)
    why = wpl.iw.validate_profile(wp)
    if why:
        raise ValueError('%s: I1 profile: %s' % (name, why))
    return wp


def gate_a(name):
    """measurement.gate_a (I1 1.2 / 1.5) of the p00 world: world-level Gate-A timings, deterministic."""
    wp = profile(name)
    elig = [e for e in f06.F06Adapter().eligibility(wp) if e['eligible']]
    r = max([e['replicas'] for e in elig] or [1])
    step = wp['telemetry_cadence']['scrape_interval_s']
    at, eid = P00_GATE_A_AT, 'fixture-%s/gate-a' % name
    v = {'rollout_s': round(8 + 6 * r + 4 * u(name, 'rollout'), 3), 'undo_s': round(8 + 6 * r + 4 * u(name, 'undo'), 3),
         'harness_check_latency_s': round(1.5 + 2 * u(name, 'check'), 3),
         'crash_to_ready_s': round(6 + 4 * u(name, 'crash'), 3), 'pod_churn_per_min': 0.0, 'kube_state_scrape_gaps_s': float(step)}
    src = {'rollout_s': 'Gate-A RollingUpdate of an eligible target to completion (updated == ready == available, old ReplicaSet 0)',
           'undo_s': 'Gate-A kubectl rollout undo to completion', 'crash_to_ready_s': 'Gate-A pod delete -> replacement Ready',
           'pod_churn_per_min': 'healthy Gate-A segment pod events', 'kube_state_scrape_gaps_s': 'max kube-state-metrics scrape gap',
           'harness_check_latency_s': 'max Gate-A recovery-check latency, issue to result'}
    return {k: {'value': x, 'provenance': 'MEASURED', 'source': '%s (%s)' % (src[k], PROVENANCE), 'at': at, 'evidence_id': '%s#%s' % (eid, k)}
            for k, x in sorted(v.items())}


def p00_segment(name):
    doc = raw(name)
    wp = base_profile(name)
    (seg,) = [s for s in doc['measurement']['segments'] if s['segment'] == 'healthy']
    step = doc['world']['telemetry']['scrape_interval_s']
    n = int(seg['duration_s'] // step)
    app = [s['name'] for s in wp['services']]
    fd = wp['traffic_plan']['front_door']['service']
    req = {svc: series(seg['services'][svc]['requests'], n, (name, svc, 'r')) for svc in app}
    err = {svc: series(seg['services'][svc]['errors'], n, (name, svc, 'e')) for svc in app}
    bounds = seg['services'][fd]['latency']['bounds_s']
    keys = [le(b) for b in bounds] + ['+Inf']
    cum = {svc: dict(zip(keys, cumulative(seg['services'][svc]['latency']['counts']))) for svc in app}
    ns_cum = {k: sum(cum[svc][k] for svc in app) for k in keys}
    s = {'evidence_id': 'fixture-%s/healthy' % name, 'episode_id': 'ep-fixture-%s' % name, 'phase': 'healthy_episode',
         'start': P00_SEGMENT[0], 'end': P00_SEGMENT[1], 'step_s': step, 'source': PROVENANCE,
         'target': {'requests': req[fd], 'errors': err[fd]},
         'namespace': {'requests': [sum(x) for x in zip(*req.values())], 'errors': [sum(x) for x in zip(*err.values())]},
         'latency': {'target': cum[fd], 'namespace': ns_cum}, 'histogram_bounds_s': {'target': list(bounds), 'namespace': list(bounds)},
         'scrape': {'gaps_s': [float(g) for g in seg['scrape']['gaps_s']]},
         'services': {svc: {'requests': req[svc], 'errors': err[svc], 'latency': cum[svc], 'histogram_bounds_s': list(bounds)}
                      for svc in app if svc != fd}}
    s['sha256'] = common.sha256_obj(s)
    return s


def measurement(name, ga=None):
    if name in W.NAMES:
        return W.world_measurement(name)
    wp = profile(name)
    if True:
        m = {'schema': wpl.iw.MEASUREMENT_SCHEMA, 'measurement_id': 'fixture-%s-healthy' % name, 'namespace': wp['world']['namespace'],
             'stage': {'kind': 'gate_a', 'path': 'tests/fixtures/families/f06/%s.json' % name, 'sha256sums_sha256': raw(name)['world_sha256'],
                       'sealed_at': P00_SEALED_AT},
             'exporter': {'tool': 'ops/factory/v2/tests/fixtures/families/f06/make_fixtures.py', 'sha256': raw(name)['world_sha256']},
             'measured_at': P00_MEASURED_AT, 'segments': [p00_segment(name)]}
    m['world_profile'] = wpl._v.ref(wp)
    m['gate_a'] = ga if ga is not None else gate_a(name)
    m = common.stamp(m)
    why = wpl.iw.validate_measurement(m)
    if why:
        raise ValueError('%s: I1 measurement: %s' % (name, why))
    return m


def _load(fname):
    with open(os.path.join(HERE, fname)) as fh:
        return json.load(fh)


def views(name):
    """(world_profile, measurement, overrides, policy) for F06Adapter.requirements / derivation."""
    ga = None if name in W.NAMES else _load('gate-a.json')[name]['gate_a']
    return profile(name), measurement(name, ga), (W.world_overrides(name) if name in W.NAMES else None), _load('science-policy.json')['policy']


def outputs():
    out = {'p00-19svc.json': p00_doc()}
    if os.path.isfile(os.path.join(HERE, 'p00-19svc.json')):
        out['gate-a.json'] = {n: {'gate_a': gate_a(n), 'release_runtime': release_runtime(n)} for n in NAMES if n not in W.NAMES}
    return {k: (json.dumps(v, indent=1, sort_keys=True) + '\n').encode() for k, v in out.items()}


def main():
    for _ in range(2):  # the p00 Gate-A record needs the written p00 world
        for name, data in sorted(outputs().items()):
            with open(os.path.join(HERE, name), 'wb') as fh:
                fh.write(data)
    for name, data in sorted(outputs().items()):
        print('%s  %s' % (hashlib.sha256(data).hexdigest(), name))


if __name__ == '__main__':
    main()
