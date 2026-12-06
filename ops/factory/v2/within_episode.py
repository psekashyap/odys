"""Within-episode effect assessment (odys.e-research.within-episode.v1): an EVALUATOR-ONLY description of ONE valid Factory V2
episode, healthy baseline -> fault -> recovery -> post-recovery, from its verified sealed measurements. NOT QUALIFY.

  python3 -I -B ops/factory/v2/within_episode.py --store ~/factory-store \
      --scenarios ~/odys-evidence/v1/evaluator/SCENARIOS.json --out ~/odys-work/e-research/within-episode-1 [--episode ep-...]

What it is
  For each fault step (constituent) of the episode it describes every EXPECTED effect of the step's actuator: observed magnitude
  and direction, baseline / effect-window coverage (sample instants present vs expected at the 15 s cadence), recovery and
  post-recovery observations, missingness, the sampling caveats of the one short baseline, supporting and contradicting
  per-interval measurements, and a verdict SUPPORTED / NOT_SUPPORTED / INSUFFICIENT_EVIDENCE. Compounds get one result per
  constituent plus a combined DESCRIPTION (no interaction / synergy claim).

What it is not
  Not QUALIFY, not a statistical test, not a training admission. It controls no false-positive rate, claims no generalization,
  never emits QUALIFIED, never promotes SUPPORTED to anything, and never rewrites a sealed or historical verdict (the episode's
  recorded Factory / evaluator labels are cited unchanged). Its windows are cut at the fault journals' applied_at / removed_at
  (injection ground truth): every number here is LABEL-ALIGNED, evaluator-only, never a Brain or model input.

Sources (reused, read-only)
  verification + identity     tools/dataset_provider.process (stage seal, archive seal + every entry, identity agreement,
                              release binding, the per-episode telemetry tolerance of telemetry_quality via qualify_replay)
  sealed measurements         the stage's sealed baseline + final Prometheus captures (dataset_provider._sealed_json /
                              parse_series), the dataset manifest phases, the sealed fault journals, the archive truth (targets)
  effect definitions          the actuator's effect / recovery criteria (metric + comparator = expected direction) and effect
                              window of the V1 Q01 v3 tolerance record C13 (ops/factory/v2/smoke/tests/fixtures/q01/C13.json),
                              re-hashed against families/base.BINDINGS['C13'] (the pin the family adapters bind). Its numeric
                              thresholds are V1, world-bound values: cited as REFERENCE ONLY, never applied.
  metric arithmetic           the independent evaluator's Q01 metric registry (evaluator/metrics.py over evaluator/prom.Export:
                              coverage, increase with reset refusal, histogram quantile, gauge max, pod replacement)
  verdict rule                (missing coverage of the baseline, healthy reference or effect window -> INSUFFICIENT_EVIDENCE; the
                              unobserved interval between the sealed baseline and final captures is recorded, not a scrape gap;
                              a p95 whose effect value and envelope edge share one histogram bucket -> INSUFFICIENT_EVIDENCE)
                              episode_features' data-relative rule: a value is 'affected' when it lies outside the envelope
                              (min..max) of the same statistic over the healthy per-scrape intervals [baseline.start, first
                              applied_at). SUPPORTED = the effect-window statistic lies beyond that envelope in the expected
                              direction (pod replacement: the event metric is 1). Missing coverage or a healthy envelope of fewer
                              than 2 intervals is INSUFFICIENT_EVIDENCE, never SUPPORTED. A constituent is SUPPORTED only when
                              every expected effect is (the Q01 convention: effect criteria hold together); NOT_SUPPORTED when
                              any is NOT_SUPPORTED; else INSUFFICIENT_EVIDENCE.
Policy context (unchanged by this module): science policy PROPOSED, D-STAT-4 (>= 3 Gate-A segments over >= 6 h) unmet by any
single episode, world-group isolation and training admission unchanged, KURTOSIS_MAX = 1 kept provisionally (the evaluator
spec value 2.0 is an unresolved operator policy issue, not a reason to relax). Real qualified records 0, real learning admission 0.
"""
import argparse
import collections
import glob
import json
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
from v2 import common, episode_features as ef, qualify_transfer as qt, science_policy as sp  # noqa: E402
from v2.evaluator import metrics as M, prom  # noqa: E402

SCHEMA = 'odys.e-research.within-episode.v1'
SUMMARY_SCHEMA = 'odys.e-research.within-episode-summary.v1'
MODE = 'WITHIN_EPISODE_DESCRIPTION'
NOT_QUALIFY = ('NOT QUALIFY: an evaluator-only, label-aligned description of one sealed Factory episode. No statistical test, no '
               'controlled false-positive rate, no generalization, no qualification, no training admission; SUPPORTED is never '
               'promoted to QUALIFIED and no historical verdict is modified.')
SUPPORTED, NOT_SUPPORTED, INSUFFICIENT = 'SUPPORTED', 'NOT_SUPPORTED', 'INSUFFICIENT_EVIDENCE'
VERDICTS = (SUPPORTED, NOT_SUPPORTED, INSUFFICIENT)
CADENCE_S = 15.0
CONTRACT = 'arena.d9.q01.v3'
Q01_RECORD = os.path.join(HERE, 'smoke', 'tests', 'fixtures', 'q01', 'C13.json')
Q01_PIN_SOURCE = "ops/factory/v2/families/base.py BINDINGS['C13']['q01']['sha256']"
DATA_STATE = 'REPLAY'
FORBIDDEN_CLAIMS = ('causal synergy or interaction between compound constituents', 'a controlled false-positive rate',
                    'generalization beyond this one episode and world', 'QUALIFIED or any promotion of SUPPORTED',
                    'a change to any sealed or historical verdict', 'training or learning admission')
# metric -> (series used for its coverage, selector kind (evaluator/metrics._sel), statistic kind)
STAT = {M.TARGET_NON2XX_DELTA: ('http_requests_total', 'target', 'non2xx'),
        M.NS_NON2XX_DELTA: ('http_requests_total', 'ns', 'non2xx'),
        M.TARGET_P95_DELTA_S: ('http_request_duration_seconds_bucket', 'target', 'p95'),
        M.SLOT_DATASTORE_P95_DELTA_S: ('datastore_duration_seconds_bucket', 'slot', 'p95'),
        M.SLOT_OP_RATE_RATIO: ('datastore_ops_total', 'slot', 'rate'),
        M.SLOT_QUEUE_DEPTH_GROWTH: ('queue_depth', 'queue', 'gauge'),
        M.TARGET_POD_REPLACED: ('up', 'pod', 'event')}
CODE_FILES = ('ops/factory/v2/within_episode.py', 'ops/factory/v2/episode_features.py', 'ops/factory/v2/tools/dataset_provider.py',
              'ops/factory/v2/evaluator/metrics.py', 'ops/factory/v2/evaluator/prom.py', 'ops/factory/v2/science_policy.py')
REPO = os.path.dirname(os.path.dirname(os.path.dirname(HERE)))
EP_RE = re.compile(r'^ep-[0-9a-f]{20}$')


class Refused(Exception):
    pass


# ---------------------------------------------------------------- definitions
def q01_pin():
    from v2.families import base as fb      # imported lazily: the family base pulls the smoke driver
    return fb.BINDINGS['C13']['q01']['sha256']


def load_definitions(path=Q01_RECORD, pin=None):
    """The actuator effect / recovery definitions of the pinned V1 Q01 v3 record; refused unless it re-hashes to the pin."""
    pin = pin or q01_pin()
    sha = common.sha256_file(path)
    if sha != pin:
        raise Refused('Q01 definition record %s sha256 %s != pin %s (%s)' % (path, sha, pin, Q01_PIN_SOURCE))
    rec = common.read_json(path)
    if rec.get('contract') != CONTRACT:
        raise Refused('Q01 definition record contract %r is not %s' % (rec.get('contract'), CONTRACT))
    return {'families': rec['families'], 'timing': rec.get('timing') or {}, 'sha256': sha, 'path': os.path.relpath(path, REPO),
            'contract': rec['contract'], 'pin_source': Q01_PIN_SOURCE}


def direction(op):
    return 'increase' if op == '>=' else 'decrease' if op == '<=' else None


# ---------------------------------------------------------------- measurement helpers
class Ctx(object):
    """What an evaluator/metrics.py metric reads (the evaluator's q01.Context attributes)."""

    def __init__(self, x, service, slot, telemetry, pre):
        self.x, self.target_service, self.target_slot, self.telemetry, self.pre = x, service or '', slot or '', telemetry, pre
        self.stage_dir = self.episode_id = ''
        self.holes = ()


def export_from(series):
    """An evaluator/prom.Export over already-parsed sealed series [(labels, [(t, v)])] (no directory read)."""
    x = prom.Export.__new__(prom.Export)
    x.dir, x.read, x.files, x.namespace, x.start, x.end, x.step = None, None, {}, '', None, None, CADENCE_S
    by = collections.defaultdict(list)
    for lab, smp in series:
        if smp:
            by[lab.get('__name__')].append(prom.Series({k: v for k, v in lab.items() if k != '__name__'},
                                                       [float(t) for t, _ in smp], [float(v) for _, v in smp]))
    x.metrics = dict(by)
    return x


def _series_of(ctx, name):
    st = STAT[name]
    if st[2] == 'event':
        return ctx.x.pods_of(ctx.target_service)
    return ctx.x.sel(st[0], M._sel(ctx, st[1]))


def statistic(ctx, name, w):
    """(value, why) of the metric's underlying window statistic S(w) (the quantity metrics.py differences / divides)."""
    st = STAT[name]
    sel = M._sel(ctx, st[1])
    if st[2] == 'non2xx':
        return ctx.x.non2xx_ratio(sel, w)
    if st[2] == 'p95':
        return ctx.x.quantile(0.95, st[0], sel, w)
    if st[2] == 'rate':
        return aligned_rate(ctx, st[0], sel, w)
    if st[2] == 'gauge':
        v, ok = ctx.x.gauge_max(st[0], sel, w)
        return (v, '') if ok else (0.0, '%s: no sample' % st[0])
    return 0.0, 'event metric: no window statistic'


def aligned_rate(ctx, metric, sel, w):
    """Counter rate with the window snapped to real sample instants: from the last instant at or before w[0] (else the first after
    it) to the last instant at or before w[1], divided by those covered seconds (episode_features' covered-seconds rule), so an
    unaligned window edge does not under-read the rate."""
    ts = sorted({t for s in ctx.x.sel(metric, sel) for t in s.t})
    lo = [t for t in ts if t <= w[0]]
    a = lo[-1] if lo else next((t for t in ts if t >= w[0]), None)
    hi = [t for t in ts if t <= w[1]]
    b = hi[-1] if hi else None
    if a is None or b is None or not b > a:
        return 0.0, '%s: fewer than two sample instants in the window' % metric
    return ctx.x.rate(metric, sel, (a, b))


def exceedance(ctx, name, H, X):
    """Fraction of observations above each finite bucket bound (I10 latency_exceedance_fraction form): effect window vs the
    healthy per-interval envelope; the unit histogram quantile cannot resolve inside one bucket, these fractions can."""
    ss = _series_of(ctx, name)

    def frac(w):
        by, why = prom.bucket_increases(ss, w)
        if why or not by or not by.get(float('inf')):
            return None
        tot = by[float('inf')]
        return {le: 1.0 - c / tot for le, c in by.items() if le != float('inf')}
    fx = frac(X) if X else None
    ts = instants(ss, H) if H else []
    hv = [f for f in (frac((a, b)) for a, b in zip(ts, ts[1:]) if b - a <= ctx.telemetry['max_gap_seconds'] + 1e-6) if f]
    out = []
    for le in sorted(fx or {}):
        h = [f[le] for f in hv if le in f]
        if not h:
            continue
        out.append({'le': le, 'effect_fraction_above': _r(fx[le]), 'healthy_envelope': [_r(min(h)), _r(max(h))],
                    'beyond_healthy_max': fx[le] > max(h)})
    return out


def instants(ss, w):
    return sorted({t for s in ss for t in s.t if w[0] <= t <= w[1]})


def coverage(ctx, name, w):
    """Sample instants present vs expected at the 15 s cadence, the largest gap (window edges included), and the evaluator's
    coverage verdict at the episode's telemetry tolerance."""
    if w is None:
        return {'window': None, 'present': 0, 'expected_at_cadence': None, 'max_gap_s': None, 'ok': False, 'why': 'no window'}
    ss = _series_of(ctx, name)
    ts = instants(ss, w)
    pairs = list(zip([w[0]] + ts, ts + [w[1]])) if ts else [(w[0], w[1])]
    holes = [h for h in getattr(ctx, 'holes', ()) or () if w[0] < h[1] and h[0] < w[1]]
    # a gap that spans an unobserved interval BETWEEN two sealed captures (nothing was captured there) is recorded as unobserved
    # time, not as a scrape gap; every other gap is judged at the episode's max_gap (the evaluator's coverage rule)
    span_hole = [(a, b) for a, b in pairs if any(a <= h[0] + 0.5 and h[1] - 0.5 <= b for h in holes)]   # ms-truncated sample times
    gaps = [b - a for a, b in pairs if (a, b) not in span_hole] or [0.0]
    unobs = sum(min(b, w[1]) - max(a, w[0]) for a, b in holes)
    why = None
    if not ts:
        why = 'no sample in the window'
    elif len(ts) < ctx.telemetry['min_samples']:
        why = '%d sample instants < %d' % (len(ts), ctx.telemetry['min_samples'])
    elif max(gaps) > ctx.telemetry['max_gap_seconds']:
        why = 'a %.1f s gap > %.1f s' % (max(gaps), ctx.telemetry['max_gap_seconds'])
    expected = int(max(0.0, (w[1] - w[0]) - unobs) // CADENCE_S)
    return {'window': [w[0], w[1]], 'seconds': round(w[1] - w[0], 3), 'present': len(ts), 'expected_at_cadence': expected,
            'max_gap_s': round(max(gaps), 3), 'unobserved_between_captures_s': round(unobs, 3), 'ok': why is None, 'why': why}


def per_interval(ctx, name, w):
    """The statistic over every adjacent pair of real sample instants inside w at most max_gap apart (gauges: per instant)."""
    if w is None:
        return []
    ts = instants(_series_of(ctx, name), w)
    out = []
    if STAT[name][2] == 'gauge':
        for t in ts:
            v, why = statistic(ctx, name, (t, t))
            if not why:
                out.append(((t, t), v))
        return out
    for a, b in zip(ts, ts[1:]):
        if b - a <= ctx.telemetry['max_gap_seconds'] + 1e-6:
            v, why = statistic(ctx, name, (a, b))
            if not why:
                out.append(((a, b), v))
    return out


def _r(x, n=6):
    return None if x is None else round(x, n)


def _beyond(v, env, d):
    return v > env[1] if d == 'increase' else v < env[0]


def _place(v, env, d):
    if v is None or env is None:
        return 'NOT_OBSERVABLE'
    if env[0] <= v <= env[1]:
        return 'WITHIN_HEALTHY_ENVELOPE'
    return 'BEYOND_HEALTHY_ENVELOPE_EXPECTED_DIRECTION' if _beyond(v, env, d) else 'BEYOND_HEALTHY_ENVELOPE_OPPOSITE_DIRECTION'


# ---------------------------------------------------------------- one expected effect
def assess_effect(ctx, crit, W, gate_problems):
    """One expected effect (a Q01 effect criterion) of one constituent over the windows W {B, H, X, R, post}."""
    name, d = crit['metric'], direction(crit['op'])
    out = {'metric': name, 'expected_direction': d, 'definition': M.get(name, CONTRACT).description if M.known(name, CONTRACT)
           else None, 'v1_reference_threshold': {'op': crit['op'], 'value': crit['value'], 'applied': False,
                                                 'note': 'V1 C13 world-bound value; reference only, not a pass line here'}}
    why = []
    if name not in STAT or not M.known(name, CONTRACT):
        why.append('metric %s is not in the closed Q01 v1-v3 registry' % name)
    if d is None:
        why.append('criterion comparator %r has no direction' % crit.get('op'))
    if why or gate_problems:
        out.update(verdict=INSUFFICIENT, reasons=list(gate_problems) + why)
        return out
    B, H, X, R, P = W['baseline'], W['healthy'], W['effect'], W['recovery'], W['post']
    m = M.get(name, CONTRACT)
    val, vwhy = m.compute(ctx, B, X, R, X)
    out['coverage'] = {k: coverage(ctx, name, w) for k, w in (('baseline', B), ('healthy', H), ('effect', X), ('recovery', R),
                                                              ('post', P))}
    out['magnitude'] = {'value': None if vwhy else _r(val), 'form': 'catalogue: window vs baseline', 'why_missing': vwhy or None,
                        'observed_direction': None if vwhy else ('increase' if val > m.no_change else 'decrease'
                                                               if val < m.no_change else 'no_change'),
                        'no_change_value': m.no_change}
    if STAT[name][2] == 'rate' and not vwhy:
        ab, w1 = statistic(ctx, name, B)
        ax, w2 = statistic(ctx, name, X)
        if not (w1 or w2) and ab > 0:
            al = ax / ab
            out['magnitude']['edge_aligned_value'] = _r(al)
            out['magnitude']['observed_direction'] = ('increase' if al > m.no_change else 'decrease' if al < m.no_change else 'no_change')
            out['magnitude']['note'] = ('value is the catalogue arithmetic (window-length divisor, see sampling.edge_caveat); '
                                        'edge_aligned_value and observed_direction use sample-aligned rates')
    if STAT[name][2] == 'event':
        pods_b = sorted(ctx.x.pods_reporting(ctx.target_service, B)) if B else []
        pods_a = sorted(ctx.x.pods_reporting(ctx.target_service, R)) if R else []
        out['event'] = {'baseline_pods': pods_b, 'pods_after_effect': pods_a, 'after_window': 'recovery (Q01-EFFECT after = R)'}
        out['supporting'] = ['no baseline pod of the target reports after the effect and a new one does'] if not vwhy and val == 1 else []
        out['contradicting'] = ['a baseline pod still reports after the effect'] if not vwhy and val == 0 else []
        out['verdict'] = INSUFFICIENT if vwhy else SUPPORTED if val == 1 else NOT_SUPPORTED
        out['reasons'] = [vwhy] if vwhy else []
        out['recovery'] = {'note': 'event metric: recovery is described by the family recovery metrics'}
        return out
    healthy = per_interval(ctx, name, H)
    hv = [v for _, v in healthy]
    env = [min(hv), max(hv)] if hv else None
    sx, swhy = statistic(ctx, name, X) if X else (None, 'no effect window')
    sb, bwhy = statistic(ctx, name, B) if B else (None, 'no baseline window')
    eff = per_interval(ctx, name, X)
    sup = [x for x in eff if env and _beyond(x[1], env, d)]
    opp = [x for x in eff if env and not env[0] <= x[1] <= env[1] and not _beyond(x[1], env, d)]
    inside = [x for x in eff if env and env[0] <= x[1] <= env[1]]
    out['statistic'] = {'kind': STAT[name][2], 'baseline': None if bwhy else _r(sb), 'effect_window': None if swhy else _r(sx),
                        'healthy_envelope': [_r(e) for e in env] if env else None, 'healthy_intervals': len(hv),
                        'healthy_mean': _r(sum(hv) / len(hv)) if hv else None,
                        'healthy_sd': _r((sum((v - sum(hv) / len(hv)) ** 2 for v in hv) / len(hv)) ** 0.5) if hv else None,
                        'effect_intervals': len(eff)}
    out['supporting'] = ['%d of %d effect-window intervals beyond the healthy envelope in the expected direction' % (len(sup), len(eff))]
    out['contradicting'] = ['%d of %d effect-window intervals inside the healthy envelope; %d beyond it in the opposite direction'
                            % (len(inside), len(eff), len(opp))]
    rec = {}
    for wn, w in (('recovery', R), ('post', P)):
        if w is None:
            rec[wn] = {'statistic': None, 'placement': 'NOT_OBSERVABLE', 'why': 'no %s window' % wn}
            continue
        s, w_why = statistic(ctx, name, w)
        cv, c_why = m.compute(ctx, B, w, w, w)
        rec[wn] = {'statistic': None if w_why else _r(s), 'magnitude_vs_baseline': None if c_why else _r(cv),
                   'placement': 'NOT_OBSERVABLE' if w_why else _place(s, env, d), 'why': (w_why or c_why) or None}
    out['recovery'] = rec
    reasons = []
    if vwhy:
        reasons.append('catalogue magnitude missing: %s' % vwhy)
    if swhy:
        reasons.append('effect-window statistic missing: %s' % swhy)
    if len(hv) < 2:
        reasons.append('healthy envelope has %d interval(s) (< 2): no healthy variability reference' % len(hv))
    if not out['coverage']['healthy']['ok']:
        reasons.append('healthy reference coverage: %s' % out['coverage']['healthy']['why'])
    if not reasons and STAT[name][2] == 'p95':
        res = bucket_resolution(ctx, name, sx, env, d)
        res['exceedance'] = exceedance(ctx, name, H, X)
        res['note'] = ('a p95 inside one bucket is linear interpolation: a window whose 95th rank falls in (lo, hi] reads between '
                       'lo and hi by its rank share only (e.g. 0.4875 is the value of a (0.25, 0.5] bucket holding the whole tail)')
        out['histogram_resolution'] = res
        beyond_ex = [e2 for e2 in res['exceedance'] if e2['beyond_healthy_max']]
        out['supporting'].append('exceedance: effect-window fraction above %s s beyond its healthy per-interval envelope' % (
            [e2['le'] for e2 in beyond_ex]) if beyond_ex else 'exceedance: no bucket bound whose effect-window fraction above it '
                                 'exceeds its healthy per-interval envelope')
        if res['same_bucket']:
            reasons.append('HISTOGRAM_RESOLUTION: the effect-window p95 %.6f and the healthy envelope edge %.6f lie in the same '
                           'histogram bucket %s: the difference is within-bucket interpolation, not a resolved latency difference '
                           '(iface/metrics.py: a histogram metric\'s resolution is bounded by its bucket bounds)' % (
                               sx, res['edge'], res['bucket']))
    if not reasons and STAT[name][0] == 'datastore_ops_total':
        out['by_outcome'] = by_outcome(ctx, B, X)
    if reasons:
        out.update(verdict=INSUFFICIENT, reasons=reasons)
    else:
        out.update(verdict=SUPPORTED if _beyond(sx, env, d) else NOT_SUPPORTED, reasons=[])
    out['rule'] = ('SUPPORTED iff the effect-window statistic lies beyond the healthy per-interval envelope (min..max over '
                   '[baseline.start, first applied_at)) in the expected direction; data-relative (episode_features), not a test')
    return out


def bucket_of(les, v):
    lo = 0.0
    for le in les:
        if v <= le:
            return [lo, le]
        lo = le
    return [lo, None]


def bucket_resolution(ctx, name, v, env, d):
    les = sorted({float(s.labels['le']) for s in _series_of(ctx, name) if s.labels.get('le') not in (None, '+Inf')})
    edge = env[1] if d == 'increase' else env[0]
    b1, b2 = bucket_of(les, v), bucket_of(les, edge)
    return {'bucket_bounds_s': les, 'value': _r(v), 'edge': _r(edge), 'bucket': b1, 'edge_bucket': b2, 'same_bucket': b1 == b2}


def by_outcome(ctx, B, X):
    """datastore_ops_total of the target slot split by outcome: rates over the baseline and the effect window (context for the
    op-rate definition: the C13 criterion counts every outcome; the I10 catalogue's F04 entries name outcome=timeout)."""
    sel = M._sel(ctx, 'slot')
    out = {}
    for oc in sorted({s.labels.get('outcome', '') for s in ctx.x.sel('datastore_ops_total', sel)}):
        q = dict(sel, outcome=oc)
        b, w1 = aligned_rate(ctx, 'datastore_ops_total', q, B)
        x, w2 = aligned_rate(ctx, 'datastore_ops_total', q, X)
        out[oc or '<none>'] = {'baseline_rate': None if w1 else _r(b), 'effect_rate': None if w2 else _r(x), 'why': (w1 or w2) or None}
    out['_note'] = ('context only, not judged: a counter child absent in a window (no series) is reported, never read as 0 '
                    '(a CounterVec child appears at its first increment)')
    return out


def combine(verdicts):
    if verdicts and all(v == SUPPORTED for v in verdicts):
        return SUPPORTED
    if any(v == NOT_SUPPORTED for v in verdicts):
        return NOT_SUPPORTED
    return INSUFFICIENT


# ---------------------------------------------------------------- one episode (pure: synthetic fixtures use this directly)
def assess(inp, defs):
    """inp: {episode_id, scenario, series, manifest, journals, truth_faults, telemetry {min_samples, max_gap_s, ...}, gate_problems,
    observation_end, recorded_labels, ...}. Returns the record body (not yet stamped)."""
    man = inp.get('manifest') or {}
    ph = man.get('phases') or {}
    gate = list(inp.get('gate_problems') or [])
    tol = inp.get('telemetry') or {}
    if tol.get('min_samples') is None or tol.get('max_gap_s') is None:
        gate.append('TELEMETRY_TOLERANCE_MISSING: no per-episode telemetry tolerance')
    tel = {'min_samples': int(tol.get('min_samples') or 0), 'max_gap_seconds': float(tol.get('max_gap_s') or 0.0)}
    x = export_from(inp.get('series') or [])
    first = min([t for _, smp in inp.get('series') or [] for t, _ in smp[:1]] or [None]) if inp.get('series') else None

    def clamp(w):
        # prom.increase counts a series 'born inside w' from zero; at the start of the sealed capture every series is 'born',
        # so a window opening before the first captured instant is clamped to it (the cumulative counter is never counted).
        if w is None or first is None:
            return w
        w = (max(w[0], first), w[1])
        return w if w[1] > w[0] else None
    bl, ob = ph.get('baseline') or {}, ph.get('observation') or {}
    B = (ef.ts(bl.get('start')), ef.ts(bl.get('end')))
    B = clamp(B) if None not in B and B[1] > B[0] else None
    mfaults = list(ph.get('faults') or [])
    journals = list(inp.get('journals') or [])
    wins = ef.windows(man, journals, {'end': inp.get('observation_end')} if inp.get('observation_end') else None)
    H, post = (clamp(wins['windows'].get('healthy')), clamp(wins['windows'].get('post')))
    if B is None:
        gate.append('BASELINE_WINDOW_MISSING: the manifest has no dated baseline phase')
    if H is None:
        gate.append('HEALTHY_WINDOW_MISSING: %s' % '; '.join(wins['reasons']))
    cw = sorted((ef.ts(a), ef.ts(b)) for a, b in inp.get('capture_windows') or [])
    holes = [(a[1], b[0]) for a, b in zip(cw, cw[1:]) if None not in a + b and b[0] > a[1]]
    applied0 = min([ef.ts(f.get('applied_at')) for f in mfaults if ef.ts(f.get('applied_at')) is not None] or [None])
    pre_s = float((defs.get('timing') or {}).get('pre_injection_seconds') or 0.0)
    obs0 = ef.ts(ob.get('start'))
    P = (max(obs0 if obs0 is not None else -1e18, applied0 - pre_s), applied0) if applied0 is not None else None
    tf = list(inp.get('truth_faults') or [])
    used = set()
    cons = []
    if not mfaults:
        gate.append('NO_FAULT_PHASE: the manifest records no fault')
    for i, f in enumerate(mfaults):
        fid = f.get('fault_id')
        j = next((jj for k, jj in enumerate(journals) if jj.get('fault_id') == fid and ('j', k) not in used), None)
        if j is not None:
            used.add(('j', journals.index(j)))
        t = next((tt for k, tt in enumerate(tf) if tt.get('fault_id') == fid and ('t', k) not in used), None)
        if t is not None:
            used.add(('t', tf.index(t)))
        tgt = (t or {}).get('target') or {}
        fam = (defs['families'] or {}).get(fid)
        cp = list(gate)
        if fam is None:
            cp.append('NO_DEFINITION: actuator %s has no effect definition in the Q01 record' % fid)
        if j is None:
            cp.append('JOURNAL_MISSING: no sealed journal for %s' % fid)
        if not tgt.get('service'):
            cp.append('TARGET_UNKNOWN: the sealed truth names no target service for %s' % fid)
        a, c = ef.ts(f.get('applied_at')), ef.ts(f.get('cleared_at'))
        ja, jr = (ef.ts((j or {}).get('applied_at')), ef.ts((j or {}).get('removed_at')))
        if c is None:
            c = jr
        X = None
        if fam is not None and a is not None and c is not None:
            ew = fam['effect_window']
            anc = {'applied': a, 'cleared': c}
            X = (anc[ew['from']] + ew['start_offset_seconds'], anc[ew['to']] + ew['end_offset_seconds'])
            X = clamp(X) if X[1] > X[0] else None
        if X is None:
            cp.append('EFFECT_WINDOW_MISSING: application / clearance not dated')
        rr = f.get('recovery') or {}
        R = (ef.ts(rr.get('start')), ef.ts(rr.get('end')))
        R = clamp(R) if None not in R and R[1] > R[0] else None
        W = {'baseline': B, 'healthy': H, 'effect': X, 'recovery': R, 'post': post}
        ctx = Ctx(x, tgt.get('service'), tgt.get('slot'), tel, P)
        ctx.holes = holes
        effects = [assess_effect(ctx, cr, W, cp) for cr in (fam or {}).get('effect') or []]
        if fam is not None and not effects:
            cp.append('NO_EFFECT_CRITERION')
        eff_metrics = {e['metric'] for e in effects}
        recov = []
        for cr in (fam or {}).get('recovery') or []:
            if cr['metric'] in eff_metrics or cp:
                continue
            m = M.get(cr['metric'], CONTRACT)
            if m is None or cr['metric'] not in STAT:
                continue
            row = {'metric': cr['metric'], 'v1_reference_threshold': {'op': cr['op'], 'value': cr['value'], 'applied': False}}
            for wn, w in (('effect', X), ('recovery', R), ('post', post)):
                v, why = m.compute(ctx, B, w, w, w) if w else (None, 'no window')
                row[wn] = {'magnitude_vs_baseline': None if why else _r(v), 'why': why or None}
            recov.append(row)
        overlap = []
        for k, g in enumerate(mfaults):
            if k == i:
                continue
            ga, gc = ef.ts(g.get('applied_at')), ef.ts(g.get('cleared_at'))
            if X and ga is not None and gc is not None and min(X[1], gc) > max(X[0], ga):
                overlap.append({'with': g.get('fault_id'), 'seconds': round(min(X[1], gc) - max(X[0], ga), 3)})
        cons.append({
            'step': i, 'actuator': fid, 'family': inp.get('actuator_family', {}).get(fid), 'target': {k: tgt.get(k) for k in
                                                                                                    ('service', 'slot', 'provider_kind')},
            'windows': {k: (None if w is None else [round(w[0], 6), round(w[1], 6)]) for k, w in W.items()},
            'effect_window_definition': (fam or {}).get('effect_window'),
            'timing_check': {'manifest_applied_at': f.get('applied_at'), 'journal_applied_at': (j or {}).get('applied_at'),
                             'manifest_cleared_at': f.get('cleared_at'), 'journal_removed_at': (j or {}).get('removed_at'),
                             'applied_skew_s': _r(a - ja, 6) if a is not None and ja is not None else None},
            'overlap_with_other_constituents': overlap,
            'attribution_note': ('effect-window seconds overlapping another constituent are not attributable to this constituent '
                                 'alone' if overlap else None),
            'expected_effects': effects, 'family_recovery_metrics': recov,
            'verdict': INSUFFICIENT if (fam is None or not effects) else combine([e['verdict'] for e in effects]),
            'verdict_rule': 'SUPPORTED only when every expected effect is SUPPORTED (Q01: effect criteria hold together)'})
    rec = {'schema': SCHEMA, 'data_state': inp.get('data_state') or DATA_STATE, 'evaluator_only': True, 'mode': MODE, 'not_qualify': NOT_QUALIFY,
           'qualify_status': 'NOT_QUALIFY', 'label_alignment': {'status': 'LABEL_ALIGNED', 'model_input_allowed': False,
                                                                'brain_input_allowed': False},
           'episode_id': inp.get('episode_id'), 'scenario': inp.get('scenario'), 'compound': len(mfaults) > 1,
           'gate_problems': gate, 'constituents': cons,
           'sampling': {'cadence_s': CADENCE_S, 'scrape_interval_s': tol.get('scrape_interval_s'),
                        'telemetry_tolerance': {'min_samples': tel['min_samples'], 'max_gap_s': tel['max_gap_seconds'],
                                                'rule': tol.get('rule')},
                        'baseline_seconds': round(B[1] - B[0], 3) if B else None,
                        'healthy_seconds': round(H[1] - H[0], 3) if H else None,
                        'first_captured_instant': first,
                        'caveat': ('one short single same-episode baseline at a 15 s cadence: the healthy envelope is the min..max of '
                                   'a handful of per-interval values, no sampling distribution is modelled, magnitudes are point '
                                   'values and no false-positive rate is controlled'),
                        'edge_caveat': ('the catalogue arithmetic (evaluator/prom) takes counter values at the last sample at or '
                                        'before each window edge and divides a rate by the window length: a window not aligned to '
                                        'the 15 s sample instants reads up to one interval short (rates low by up to 15 s / '
                                        'window length); healthy per-interval values are aligned to real sample instants')},
           'forbidden_claims': list(FORBIDDEN_CLAIMS)}
    if len(cons) > 1:
        rec['combined'] = combined(x, cons, B, tel, mfaults)
    vs = [c['verdict'] for c in cons]
    rec['episode_verdict'] = (combine(vs) if cons else INSUFFICIENT) if len(cons) <= 1 else None
    assert all(v in VERDICTS for v in vs) and 'QUALIFIED' not in json.dumps(vs)
    return rec


def combined(x, cons, B, tel, mfaults):
    """Compound: a DESCRIPTION over the union of the constituents' active intervals; no interaction or synergy claim."""
    a = [ef.ts(f.get('applied_at')) for f in mfaults]
    c = [ef.ts(f.get('cleared_at')) for f in mfaults]
    U = (min(a), max(c)) if None not in a + c else None
    d = {'constituent_verdicts': [{'actuator': k['actuator'], 'family': k['family'], 'target': k['target']['service'],
                                   'verdict': k['verdict']} for k in cons],
         'all_constituents_supported': all(k['verdict'] == SUPPORTED for k in cons),
         'union_window': [U[0], U[1]] if U else None,
         'overlap_s': _r(max(0.0, min(c) - max(a)), 3) if None not in a + c else None,
         'claims_forbidden': ['causal synergy', 'interaction contrast', 'attribution inside overlapping intervals']}
    if U and B:
        ctx = Ctx(x, '', '', tel, None)
        nb, w1 = x.non2xx_ratio({}, B)
        nu, w2 = x.non2xx_ratio({}, U)
        pb, w3 = x.quantile(0.95, 'http_request_duration_seconds_bucket', {}, B)
        pu, w4 = x.quantile(0.95, 'http_request_duration_seconds_bucket', {}, U)
        d['namespace'] = {'non2xx_ratio_baseline': None if w1 else _r(nb), 'non2xx_ratio_union': None if w2 else _r(nu),
                          'http_p95_s_baseline': None if w3 else _r(pb), 'http_p95_s_union': None if w4 else _r(pu),
                          'http_p95_rel_delta': None if (w3 or w4 or not pb) else _r((pu - pb) / pb),
                          'coverage_union': coverage(ctx, M.NS_NON2XX_DELTA, U), 'why': ' '.join(w for w in (w1, w2, w3, w4) if w) or None}
    d['description'] = ('%d constituent(s); %s SUPPORTED. A combined description only: the constituents are judged separately and '
                        'nothing here measures an interaction.' % (len(cons), sum(k['verdict'] == SUPPORTED for k in cons)))
    return d


# ---------------------------------------------------------------- sealed inputs (read-only over the store)
def locate(store, entry):
    """(lifecycle EPISODE.json, run dir) of a SCENARIOS entry (run_dir = <rd>/state/run)."""
    rel = entry['run_dir']
    if not rel.endswith('/state/run'):
        raise Refused('run_dir %r is not <run>/state/run' % rel)
    rd = os.path.join(store, rel[:-len('/state/run')])
    if os.path.basename(rd) == 'run':
        lc = os.path.join(os.path.dirname(rd), 'lifecycle', 'EPISODE.json')
    else:
        lc = rd + '-lifecycle/EPISODE.json'
    return lc, rd


def load_episode(store, entry):
    """Verified inputs of one SCENARIOS entry through dataset_provider (no write, no cluster)."""
    from v2.tools import dataset_provider as dp, qualify_replay as rp
    rp._RA['store'] = store
    lc, rd = locate(store, entry)
    gate = []
    if not os.path.isfile(lc):
        return {'episode_id': entry['episode_id'], 'scenario': entry['scenario'], 'gate_problems': ['LIFECYCLE_MISSING: %s' % lc]}, None
    r = dp.process(lc, rd, store, qt.load_registry(qt.REGISTRY_PATH), sp.default_policy())
    v, lb = r['verification'], r['labels']
    for k in ('sealed', 'seal_ok', 'archive_present', 'archive_ok', 'archive_entries_ok', 'journals_sealed', 'world_sealed'):
        if v.get(k) is not True:
            gate.append('VERIFICATION_%s=%s' % (k.upper(), v.get(k)))
    if v.get('identity_problems'):
        gate.append('IDENTITY: %s' % '; '.join(v['identity_problems']))
    if not v.get('release_bound'):
        gate.append('RELEASE_UNBOUND')
    if len(v.get('telemetry_sealed') or []) < 2:
        gate.append('TELEMETRY_SEALED: %d capture(s)' % len(v.get('telemetry_sealed') or []))
    if lb['factory']['execution'] != 'VALID_EPISODE':
        gate.append('EXECUTION_%s: not a valid episode' % lb['factory']['execution'])
    if r['identity']['episode_id'] != entry['episode_id']:
        gate.append('EPISODE_ID %s != SCENARIOS %s' % (r['identity']['episode_id'], entry['episode_id']))
    if r['identity']['seals']['archive_sha256'] != entry.get('archive_sha256'):
        gate.append('ARCHIVE_BINDING: dataset archive_sha256 %s != SCENARIOS %s' % (r['identity']['seals']['archive_sha256'],
                                                                                   entry.get('archive_sha256')))
    st = os.path.join(rd, 'state')
    sums = dp._sums(st)
    ds = sorted(glob.glob(os.path.join(st, 'run', 'dataset', 'ep-*.json')))
    man = dp._sealed_json(st, os.path.relpath(ds[0], st), sums) if ds else None
    journals = []
    for p in sorted(glob.glob(os.path.join(st, 'run', 'journal', '*', '*.json'))):
        j = dp._sealed_json(st, os.path.relpath(p, st), sums)
        if isinstance(j, dict):
            journals.append(j)
    tel = []
    caps = []
    for p in sorted(glob.glob(os.path.join(st, 'run', 'telemetry', 'episodes', '*.json'))):
        doc = dp._sealed_json(st, os.path.relpath(p, st), sums)
        if doc:
            tel.append(doc)
            caps.append({'file': os.path.basename(p), 'phase': doc.get('capture_phase'), 'status': doc.get('capture_status'),
                         'window_start': doc.get('window_start'), 'window_end': doc.get('window_end')})
    tol = ((r.get('features') or {}).get('quality') or {}).get('telemetry_tolerance') or {}
    arc = dp.read_archive(st)
    truth = arc['docs'].get('evaluator/truth.json') or {}
    obsm = arc['docs'].get('observation/metrics.json') or {}
    wins = ef.windows(man, journals, obsm.get('window'))
    series, bad = dp.parse_series(tel, wins['span'], float(tol.get('max_gap_s') or 30.0))
    _, _, world = dp._world(st, sums)
    entry_services = sorted(set(((world or {}).get('traffic') or {}).get('entry_services') or (world or {}).get('entry_services') or []))
    capw = sorted((ef.ts(c['window_start']), ef.ts(c['window_end'])) for c in caps)
    cap_gaps = [round(b[0] - a[1], 3) for a, b in zip(capw, capw[1:]) if None not in a + b]
    inp = {'episode_id': entry['episode_id'], 'scenario': entry['scenario'], 'series': series, 'manifest': man, 'journals': journals,
           'truth_faults': truth.get('faults') or [], 'telemetry': tol, 'gate_problems': gate,
           'observation_end': (obsm.get('window') or {}).get('end'), 'entry_services': entry_services,
           'capture_windows': [(c['window_start'], c['window_end']) for c in caps],
           'actuator_family': {j.get('fault_id'): f for j, f in zip(journals, lb.get('actuator_families') or [])}}
    ctxt = {'identity': {k: r['identity'].get(k) for k in ('episode_id', 'episode_seed', 'world_bundle_sha256', 'release',
                                                           'source_revision', 'generator_sha', 'cluster_uid', 'world_profile')},
            'seals': r['identity']['seals'], 'verification': v,
            'recorded_labels_unchanged': {'factory': lb['factory'], 'evaluator_outcome': lb['evaluator_outcome'],
                                          'factory_dataset_decision': r.get('factory_dataset_decision'),
                                          'structural_admission': r['admission']},
            'training_eligibility': r['readiness']['training_eligibility'],
            'telemetry_quality': r['quality'].get('telemetry_quality'),
            'missingness': {'bad_samples': bad, 'captures': caps, 'capture_gaps_s': cap_gaps,
                            'kubernetes_capture': ((r.get('features') or {}).get('quality') or {}).get('archive_capture'),
                            'window_reasons': wins['reasons']},
            'scenario_binding': {'scenarios_archive_sha256': entry.get('archive_sha256'),
                                 'dataset_archive_sha256': r['identity']['seals']['archive_sha256'],
                                 'match': r['identity']['seals']['archive_sha256'] == entry.get('archive_sha256')}}
    return inp, ctxt


def policy_context():
    pol = sp.default_policy()
    from v2.evaluator import v4
    return {'science_policy': {'policy_id': pol.get('policy_id'), 'status': pol.get('status'), 'unchanged': True},
            'd_stat_4': {'MIN_GATE_A_SEGMENTS': sp.DESIGN['MIN_GATE_A_SEGMENTS'], 'MIN_GATE_A_SPAN_S': sp.DESIGN['MIN_GATE_A_SPAN_S'],
                         'MIN_GATE_A_GAP_S': sp.DESIGN['MIN_GATE_A_GAP_S'],
                         'status': 'UNMET: one episode carries one short baseline segment; preserved unchanged'},
            'kurtosis': {'KURTOSIS_MAX': sp.DESIGN['KURTOSIS_MAX'], 'source': 'ops/factory/v2/science_policy.py DESIGN',
                         'kept': 'provisionally', 'evaluator_spec_value': v4.GATE_KURTOSIS_MAX,
                         'evaluator_spec_source': 'ops/factory/v2/evaluator/v4.py GATE_KURTOSIS_MAX (D-STAT-6, spec v2 5.5)',
                         'issue': 'UNRESOLVED operator policy issue (1 vs 2.0); not a reason to relax anything'},
            'world_group_isolation': 'unchanged (dataset_provider world-group split not touched)',
            'training_admission': 'unchanged (nothing here admits anything)',
            'real_qualified_records': 0, 'real_learning_admission': 0}


def code_identity():
    return {p: common.sha256_file(os.path.join(REPO, p)) for p in CODE_FILES if os.path.isfile(os.path.join(REPO, p))}


# ---------------------------------------------------------------- output (write-once, sealed)
def _write(path, obj):
    with open(path, 'w') as f:
        json.dump(obj, f, indent=1, sort_keys=True)
        f.write('\n')
    os.chmod(path, 0o444)


def _md_row(rec):
    rows = []
    for c in rec['constituents']:
        mags = []
        for e in c['expected_effects']:
            s = e.get('statistic') or {}
            mg = (e.get('magnitude') or {}).get('value')
            if s:
                mags.append('%s %s (S base %s, effect %s, healthy env %s, n=%s) %s' % (
                    e['metric'], mg, s.get('baseline'), s.get('effect_window'), s.get('healthy_envelope'), s.get('healthy_intervals'),
                    e['verdict']))
            else:
                mags.append('%s %s %s' % (e['metric'], mg, e['verdict']))
        rows.append('| %s | %s | %s | %s %s | %s | %s |' % (rec['scenario'], rec['episode_id'], c['actuator'], c['target']['service'],
                                                         c['target'].get('slot') or '', c['verdict'], '; '.join(mags)))
    return rows


def run(store, scenarios, out, only=None):
    store, out = os.path.realpath(store), os.path.realpath(out)
    for root in (store, REPO):
        if out == root or out.startswith(root + os.sep):
            raise Refused('--out must lie outside %s' % root)
    if os.path.exists(out) and os.listdir(out):
        raise Refused('--out %s exists and is not empty (write-once)' % out)
    defs = load_definitions()
    ent = [e for e in common.read_json(scenarios)['scenarios'] if not only or e['episode_id'] in only]
    if not ent:
        raise Refused('no SCENARIOS entry selected')
    os.makedirs(os.path.join(out, 'records'), exist_ok=True)
    pol, code = policy_context(), code_identity()
    rows, recs = [], []
    print(NOT_QUALIFY)
    for e in ent:
        if not EP_RE.match(e['episode_id']):
            raise Refused('bad episode id %r' % e['episode_id'])
        inp, ctxt = load_episode(store, e)
        rec = assess(inp, defs)
        rec.update(ctxt or {})
        rec['definitions'] = {k: defs[k] for k in ('path', 'sha256', 'contract', 'pin_source')}
        rec['definitions']['thresholds_applied'] = False
        rec['policy_context'] = pol
        rec['code'] = code
        rec['inputs'] = {'scenarios_sha256': common.sha256_file(scenarios), 'store': 'read-only'}
        rec = common.stamp(rec)
        _write(os.path.join(out, 'records', '%s.json' % e['episode_id']), rec)
        recs.append(rec)
        rows += _md_row(rec)
    summ = {'schema': SUMMARY_SCHEMA, 'data_state': DATA_STATE, 'evaluator_only': True, 'mode': MODE, 'not_qualify': NOT_QUALIFY,
            'episodes': [{'episode_id': r['episode_id'], 'scenario': r['scenario'], 'episode_verdict': r['episode_verdict'],
                          'constituents': [{'actuator': c['actuator'], 'target': c['target']['service'], 'verdict': c['verdict'],
                                            'effects': {x['metric']: [x['verdict'], (x.get('magnitude') or {}).get('value')]
                                                        for x in c['expected_effects']}} for c in r['constituents']],
                          'gate_problems': r['gate_problems'], 'record_content_sha256': r['content_sha256']} for r in recs],
            'counts': dict(collections.Counter(c['verdict'] for r in recs for c in r['constituents'])),
            'derived_zeros': {'training_eligibility_counts': dict(collections.Counter(str(r.get('training_eligibility')) for r in recs)),
                              'learning_admission_eligible': sum(1 for r in recs if r.get('training_eligibility') == 'ELIGIBLE'),
                              'qualified_verdicts': sum(1 for r in recs for c in r['constituents'] if c['verdict'] == 'QUALIFIED'),
                              'science_policy_status': pol['science_policy']['status'],
                              'note': 'dataset_provider readiness per record; QUALIFIED is unreachable while no QUALIFY contract is frozen'},
            'policy_context': pol, 'definitions': recs[0]['definitions'], 'code': code, 'forbidden_claims': list(FORBIDDEN_CLAIMS)}
    assert 'QUALIFIED' not in json.dumps(summ['counts']) and all(c['verdict'] in VERDICTS for r in recs for c in r['constituents'])
    summ = common.stamp(summ)
    _write(os.path.join(out, 'SUMMARY.json'), summ)
    md = ['# Within-episode effect assessment (evaluator-only, REPLAY, NOT QUALIFY)', '', NOT_QUALIFY, '',
          'Definitions: %s sha256 %s (V1 thresholds cited, never applied). Verdict rule: effect-window statistic beyond the '
          'healthy per-interval envelope in the expected direction (episode_features); missing coverage -> INSUFFICIENT_EVIDENCE.'
          % (defs['path'], defs['sha256']), '',
          'Sampling: 15 s cadence; one short single same-episode baseline per episode; no false-positive rate is controlled.', '',
          'Policy: science policy %s; D-STAT-4 unmet and unchanged; KURTOSIS_MAX = %s kept provisionally, evaluator-spec value %s '
          'is an unresolved operator policy issue. Real qualified records 0; real learning admission 0.' % (
              pol['science_policy']['status'], pol['kurtosis']['KURTOSIS_MAX'], pol['kurtosis']['evaluator_spec_value']), '',
          '| scenario | episode | actuator | target | verdict | effects: metric magnitude (statistic) verdict |',
          '|---|---|---|---|---|---|'] + rows + ['', 'Counts: %s' % json.dumps(summ['counts'], sort_keys=True), '']
    with open(os.path.join(out, 'SUMMARY.md'), 'w') as f:
        f.write('\n'.join(md))
    os.chmod(os.path.join(out, 'SUMMARY.md'), 0o444)
    files = sorted(os.path.relpath(p, out) for p in glob.glob(os.path.join(out, '**', '*'), recursive=True) if os.path.isfile(p))
    with open(os.path.join(out, 'SHA256SUMS'), 'w') as f:
        for rel in files:
            f.write('%s  %s\n' % (common.sha256_file(os.path.join(out, rel)), rel))
    os.chmod(os.path.join(out, 'SHA256SUMS'), 0o444)
    return recs, summ


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('--store', default=os.path.expanduser('~/factory-store'))
    ap.add_argument('--scenarios', default=os.path.expanduser('~/odys-evidence/v1/evaluator/SCENARIOS.json'))
    ap.add_argument('--out', required=True)
    ap.add_argument('--episode', action='append', help='restrict to these episode ids (repeatable)')
    a = ap.parse_args(argv)
    try:
        recs, summ = run(a.store, a.scenarios, a.out, a.episode)
    except Refused as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3
    print('%s | evaluator-only, %s' % (MODE, DATA_STATE))
    for r in summ['episodes']:
        print('%-7s %s %s' % (r['scenario'], r['episode_id'], ' | '.join('%s %s %s' % (c['actuator'], c['target'], c['verdict'])
                                                                          for c in r['constituents'])))
    print('counts %s  SUMMARY content_sha256 %s' % (json.dumps(summ['counts'], sort_keys=True), summ['content_sha256']))
    return 0


if __name__ == '__main__':
    sys.exit(main())
