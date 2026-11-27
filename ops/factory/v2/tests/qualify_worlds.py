"""Deterministic synthetic healthy-telemetry worlds for the QUALIFY transfer tests (no cluster, no docker, stdlib only).

World SHAPES come from the generator's real regime statistics recorded in docs/factory-v2/analysis/data/seed-capacity-summary.json
(services min / mean / max, sync / async edges, datastore kinds, async providers per regime, 16-201 services); telemetry is a seeded
model: per-window request counts Poisson(lambda x step x exp(x_t + d_seg)), x_t an AR(1) log-rate modulation, d_seg an hour-scale
segment offset (what only a multi-segment Gate-A sees), error counts with over-dispersion, latency histograms (cumulative Prometheus
buckets) whose location follows x_t. lambda scales with the services, the traffic profile and the call amplification 1 + sync / n.
"""
import datetime
import hashlib
import json
import math
import os
import random
import statistics

HERE = os.path.dirname(os.path.abspath(__file__))
DATA = os.path.join(HERE, '..', '..', '..', '..', 'docs', 'factory-v2', 'analysis', 'data', 'seed-capacity-summary.json')
STEP = 15.0
LE = [0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0]
REL = {'generator_sha': 'c4328fd56fb87f304e30cab39689504cfb269969',
       'runtime_image_digest': 'sha256:c102c6eb847253c17a2919bea5303c5df7d838c99d2012c84023022f14dfb709',
       'traffic_engine': 'arena-traffic@c4328fd'}
T0 = 1794420000.0
REGIME_ORDER = ('small_sparse', 'small_dense', 'medium_mixed', 'large_sparse', 'large_dense')
_CACHE = {}


def regimes():
    if 'r' not in _CACHE:
        with open(DATA) as f:
            d = json.load(f)
        _CACHE['r'] = {r: {'services': v['services'], 'sync_mean': v['edges_mean']['sync'], 'async_mean': v['edges_mean']['async'],
                           'providers': v['async_provider'], 'datastores': v['datastore_kinds_mean']}
                       for r, v in d['regimes'].items()}
    return _CACHE['r']


def iso(t):
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


def shape(regime, seed, services=None, provider='kafka', host='linux-amd64-kind', rps_per_service=0.5, amplification_x=1.0, async_x=None,
          fan_x=None):
    R = regimes()[regime]
    rnd = random.Random('%s:%s:shape' % (regime, seed))
    n = services if services is not None else rnd.randint(R['services']['min'], R['services']['max'])
    fan = R['sync_mean'] / R['services']['mean']
    fx, ax = rnd.uniform(0.9, 1.1), rnd.uniform(0.8, 1.2)
    sync = max(n - 1, int(round(n * fan * (fan_x if fan_x is not None else fx))))
    asy = int(round(R['async_mean'] * (async_x if async_x is not None else ax)))
    kinds = sorted(k for k, m in R['datastores'].items() if m >= 0.5)
    providers = sorted(set(kinds + ([provider] if provider not in (None, 'none') else [])))
    amp = (1.0 + sync / float(n)) * amplification_x
    f = {'world_id': '%s-s%s' % (regime.replace('_', '-'), seed), 'regime': regime, 'services': n, 'sync_edges': sync,
         'async_edges': asy, 'fanout': sync / float(n), 'amplification': amp, 'providers': providers, 'host_profile': host,
         'step_s': STEP, 'world_bundle_sha256': hashlib.sha256(('%s:%s' % (regime, seed)).encode()).hexdigest()}
    f.update(REL)
    return f, {'ns_rate': rps_per_service * n * amp, 'target_rate': rps_per_service * n * amp * 3.0 / n}


def _pois(rnd, mu):
    if mu <= 0:
        return 0
    if mu < 30:
        L, k, p = math.exp(-mu), 0, 1.0
        while True:
            p *= rnd.random()
            if p <= L:
                return k
            k += 1
    return max(0, int(round(rnd.gauss(mu, math.sqrt(mu)))))


def _cdf_ln(x, mu, s):
    return 0.5 * (1 + math.erf((math.log(x) - mu) / (s * math.sqrt(2))))


def _hist(rnd, n, mu, s):
    cum, run, prev = {}, 0, 0.0
    for le in LE:
        p = _cdf_ln(le, mu, s)
        run += _pois(rnd, n * max(0.0, p - prev))
        prev = p
        cum[repr(le)] = float(run)
    cum['+Inf'] = float(run + _pois(rnd, n * max(0.0, 1 - prev)))
    return cum


def jumps(features, noise):
    """The reviewer's regime/jump model (review 1, e6): a world-level random-walk log-rate level that jumps by N(0, jump_sd) at
    Poisson times of rate jump_rate_h per hour, on ONE timeline shared by every segment of the world (Gate-A, baseline, extension,
    judged windows). Deterministic per world_id. None when the model is off."""
    nz = noise or {}
    if not nz.get('jump_rate_h') or not nz.get('jump_sd'):
        return None
    key = (features['world_id'], nz['jump_rate_h'], nz['jump_sd'])
    if key in _CACHE:
        return _CACHE[key]
    rnd = random.Random('%s:jumps:%s:%s' % key)
    t, out = T0 - 3600.0, []
    while t < T0 + 3 * 86400.0:
        t += rnd.expovariate(nz['jump_rate_h'] / 3600.0)
        out.append((t, rnd.gauss(0.0, nz['jump_sd'])))
    _CACHE[key] = out
    return out


def level_at(js, t):
    return sum(sz for tj, sz in js if tj <= t) if js else 0.0


def segment(features, rates, seed, tag, start, seconds, phase='healthy_episode', noise=None):
    """One healthy segment on the 15 s grid: namespace + target requests / errors / latency windows."""
    nz = dict({'sigma': 0.06, 'rho': 0.2, 'sigma_seg': 0.004, 'p0': 0.004, 'err_sd': 0.3, 'lat_mu': math.log(0.02), 'lat_s': 0.6,
               'lat_k': 0.5}, **(noise or {}))
    rnd = random.Random('%s:%s:%s' % (features['world_id'], seed, tag))
    w = int(round(seconds / STEP))
    d = rnd.gauss(0.0, nz['sigma_seg'])
    x, xs = rnd.gauss(0, nz['sigma']), []
    innov = nz['sigma'] * math.sqrt(1 - nz['rho'] ** 2)
    js = jumps(features, noise)
    lv = [level_at(js, start + (i + 0.5) * STEP) for i in range(w)] if js else [0.0] * w
    for i in range(w):
        x = nz['rho'] * x + rnd.gauss(0, innov)
        xs.append(x + lv[i])
    seg = {'evidence_id': '%s.%s' % (features['world_id'], tag), 'phase': phase, 'step_s': STEP, 'start': iso(start),
           'end': iso(start + w * STEP), 'scrape': {'gaps_s': [STEP] * w}, 'latency_windows': {'namespace': [], 'target': []}}
    for which, lam in (('namespace', rates['ns_rate']), ('target', rates['target_rate'])):
        req, err = [], []
        for xt in xs:
            c = _pois(rnd, lam * STEP * math.exp(xt + d - nz['sigma'] ** 2 / 2))
            req.append(c)
            err.append(_pois(rnd, c * nz['p0'] * math.exp(rnd.gauss(0, nz['err_sd']) - nz['err_sd'] ** 2 / 2)))
            seg['latency_windows'][which].append(_hist(rnd, c, nz['lat_mu'] + nz['lat_k'] * xt, nz['lat_s']))
        seg[which] = {'requests': req, 'errors': err}
    seg['latency'] = {}
    for which, wins in seg['latency_windows'].items():
        acc = {}
        for h in wins:
            for le, c in h.items():
                acc[le] = acc.get(le, 0.0) + c
        seg['latency'][which] = acc
    return seg


def gate_a_world(regime, seed, segments=3, seg_s=14400.0, gap_s=5400.0, noise=None, **kw):
    """A calibration world: `segments` Gate-A segments (default 3 x 4 h at 0, 5.5 h, 11 h: span 15 h, gaps 1.5 h; meets D-STAT-4)."""
    f, r = shape(regime, seed, **kw)
    ev = [segment(f, r, seed, 'ga%d' % i, T0 + i * (seg_s + gap_s), seg_s, noise=noise) for i in range(segments)]
    return {'features': f, 'evidence': ev, 'rates': r}


def fresh_world(regime, seed, baseline_s, noise=None, **kw):
    f, r = shape(regime, seed, **kw)
    return {'features': f, 'rates': r, 'baseline_evidence': [segment(f, r, seed, 'bl', T0 + 86400.0, baseline_s, phase='baseline', noise=noise)]}


def extend(world, seed, extra_s, noise=None):
    """The same world's baseline extended (contiguous, same process seed tag continues as a second pre-injection segment)."""
    b = world['baseline_evidence'][-1]
    start = T0 + 86400.0 + len(b['namespace']['requests']) * STEP
    s2 = segment(world['features'], world['rates'], seed, 'bl-ext', start, extra_s, phase='baseline', noise=noise)
    return dict(world, baseline_evidence=world['baseline_evidence'] + [s2])


def mean_or(xs, d=0.0):
    return statistics.mean(xs) if xs else d


def spanning(regime, k=4):
    """Shape kwargs of k calibration worlds that span the regime's recorded service range and the structural jitter extremes."""
    R = regimes()[regime]['services']
    out = []
    for i in range(k):
        lo = i % 2 == 0
        out.append({'services': int(round(R['min'] + i * (R['max'] - R['min']) / float(k - 1))),
                    'fan_x': 0.9 if lo else 1.1, 'async_x': 0.8 if lo else 1.2})
    out[-1].update({'fan_x': 0.9, 'async_x': 1.2} if out[-2]['fan_x'] == 1.1 else {'fan_x': 1.1, 'async_x': 0.8})
    return out


def interior(regime, seed):
    """Shape kwargs of a world inside the spanning box (middle half of the service range, mild jitter)."""
    R = regimes()[regime]['services']
    rnd = random.Random('%s:%s:interior' % (regime, seed))
    lo, hi = R['min'] + (R['max'] - R['min']) / 4.0, R['max'] - (R['max'] - R['min']) / 4.0
    return {'services': int(round(rnd.uniform(lo, hi))), 'fan_x': rnd.uniform(0.95, 1.05), 'async_x': rnd.uniform(0.9, 1.1)}
