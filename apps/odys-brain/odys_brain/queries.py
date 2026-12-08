"""Read-only investigation queries over the cut view (data at or before t only).

Each query returns a Result: a hashed result object, a summary, evidence items whose JSON pointers resolve in the view
(or in a score record), and likelihood factors per hypothesis with a stated reason. Factors are fixed design constants
(STRONG_SUPPORT ... STRONG_CONTRADICT), never fitted and never tuned per episode. NODATA always gives factor 1.
"""
import collections
import statistics

from . import candidate
from .common import r6, sha256_obj
from .view import BASELINE_S, CHANGE_LOOKBACK_S, ROLLOUT_REASON, WEAK_POD_REASONS, crash_events, workload_of

KINDS = ('METRIC_RANGE', 'LOG_SEARCH', 'TRACE_LOOKUP', 'K8S_STATUS', 'MODEL_SCORE_LOOKUP', 'TOPOLOGY')
NOMINAL_COST_S = {'METRIC_RANGE': 0.2, 'LOG_SEARCH': 0.5, 'TRACE_LOOKUP': 0.5, 'K8S_STATUS': 0.2, 'TOPOLOGY': 0.5,
                  'MODEL_SCORE_LOOKUP': 0.1}
WRITE_OPS = ('update', 'set', 'insert', 'put', 'delete', 'write')
SERVICE_OWN = ('ERROR_RATE', 'LATENCY', 'RESOURCE_SATURATION')
MIN_SPANS = 5
# datastore mechanisms that are latency-only: a slow cache / object store answers late but successfully (BRAIN-P1 R1)
LATENCY_ONLY_DS = ('CACHE_LATENCY', 'OBJECT_STORE_LATENCY')

# The Brain-safe lock-contention signature of a PostgreSQL datastore: its failures concentrate on write operations.
# decide.candidate_actions proposes terminate_db_connections only for a leader that carries it.
LOCK_SIGNATURE = 'failures concentrate on write operations (lock-contention signature)'


class Result:
    def __init__(self, kind, target):
        self.kind, self.target = kind, target
        self.result = {}
        self.summary = ''
        self.evidence = []          # dicts: key, kind, pointer, summary, source (None = the view)
        self.effects = collections.defaultdict(list)   # hypothesis_id -> [(factor, reason, [evidence keys])]
        self.citations = []                             # (hypothesis_id, 'support'|'contra', evidence key): factor 1
        self.basis = collections.defaultdict(list)      # hypothesis_id -> [basis of each effect] (candidate B1 only)
        self.nodata = False

    def ev(self, kind, pointer, summary, source=None):
        key = 'e%d' % len(self.evidence)
        self.evidence.append({'key': key, 'kind': kind, 'pointer': pointer, 'summary': summary, 'source': source})
        return key

    def effect(self, h, factor, reason, keys, basis=None):
        """basis (candidate B1): 'PRESENCE' = the factor cites observed items on the query's stream; 'ABSENCE' = it is
        inferred from items missing on that stream; None = unclassified (treated as ABSENCE on an uncovered stream)."""
        if factor != 1.0:
            self.effects[h['hypothesis_id']].append((factor, reason, [k for k in keys if k]))
            self.basis[h['hypothesis_id']].append(basis)

    @property
    def result_sha256(self):
        return sha256_obj({'kind': self.kind, 'target': self.target, 'result': self.result})


def _hyps(ctx, ctype, *ident):
    return [h for h in ctx['hyps'] if h['component'][0] == ctype and h['component'][1:1 + len(ident)] == ident]


def _fmt(x):
    return 'n/a' if x is None else ('%.4g' % x)


def _ratio(post, base):
    if len(post) < MIN_SPANS or len(base) < MIN_SPANS:
        return None
    b = statistics.median(base)
    return None if b <= 0 else r6(statistics.median(post) / b)


# --------------------------------------------------------------------------------------------- METRIC_RANGE
def metric_range(view, ctx, target):
    res = Result('METRIC_RANGE', target)
    sig, lo, hi = ctx['signals'], ctx['post_lo_b'], ctx['post_hi_b']
    scope, _, rest = target.partition(':')

    def one(key, label):
        s = sig.get(key)
        if s is None:
            return 'NODATA', None
        g = s.grade(lo, hi)
        st = s.stats(lo, hi)
        res.result[label] = dict(st, grade=g)
        if g == 'NODATA':
            return g, None
        k = res.ev('METRIC', view.sample_ptr(s.primary, ctx['t']), '%s: baseline %s -> post-onset median %s (mean %s), '
                   '%d of %d points outside the baseline band (%s)' % (
                       s.describe(), _fmt(st['baseline_mean']), _fmt(st['post_median']), _fmt(st['post_mean']),
                       st['post_anomalous_points'], st['post_points'], g))
        return g, k
    if scope == 'service':
        s = rest
        g_err, e_err = one(('http_err', s), 'http_err')
        g_lat, e_lat = one(('http_lat', s), 'http_lat')
        g_rate, e_rate = one(('http_rate', s), 'http_rate')
        g_inf, e_inf = one(('inflight', s), 'inflight')
        dn_lat = [k for k in sorted(sig, key=str) if k[0] == 'dn_lat' and k[1] == s and sig[k].grade(lo, hi) == 'STRONG']
        e_dn = one(dn_lat[0], 'dn_lat')[1] if dn_lat else None
        dn_err = [k for k in sorted(sig, key=str) if k[0] == 'dn_err' and k[1] == s and sig[k].grade(lo, hi) == 'STRONG']
        e_dne = one(dn_err[0], 'dn_err')[1] if dn_err else None
        for h in _hyps(ctx, 'service', s):
            m = h['mechanism']
            if m == 'ERROR_RATE':
                f = {'STRONG': 3.0, 'WEAK': 1.5, 'NONE': 0.3}.get(g_err, 1.0)
                res.effect(h, f, 'own HTTP 5xx ratio %s relative to baseline' % g_err, [e_err])
                if e_dne:
                    res.effect(h, 0.6, 'its downstream calls fail too (errors may be inherited)', [e_dne])
            elif m == 'LATENCY':
                f = {'STRONG': 3.0, 'WEAK': 1.5, 'NONE': 0.3}.get(g_lat, 1.0)
                res.effect(h, f, 'own HTTP latency %s relative to baseline' % g_lat, [e_lat])
                if e_dn:
                    res.effect(h, 0.6, 'its downstream calls slowed too (latency may be inherited)', [e_dn])
            elif m == 'RESOURCE_SATURATION':
                if g_inf == 'STRONG':
                    res.effect(h, 3.0, 'in-flight requests rose above baseline', [e_inf])
                elif g_inf == 'WEAK':
                    res.effect(h, 1.3, 'in-flight requests briefly above baseline', [e_inf])
                elif g_inf == 'NONE':
                    res.effect(h, 0.6 if g_lat == 'STRONG' else 0.3, 'no in-flight build-up', [e_inf])
            elif m == 'POD_CRASH':
                if g_rate == 'STRONG':
                    res.effect(h, 2.5, 'request rate collapsed below half of baseline', [e_rate])
                elif g_rate == 'NONE':
                    res.effect(h, 0.7, 'request rate stayed near baseline', [e_rate])
            elif m == 'BAD_DEPLOY':
                # a bad rollout explains a regression of either errors or latency: the stronger symptom counts
                f_err = {'STRONG': 3.0, 'WEAK': 1.5, 'NONE': 0.3}.get(g_err)
                f_lat = {'STRONG': 3.0, 'WEAK': 1.5, 'NONE': 0.3}.get(g_lat)
                cands = [(f, g, e) for f, g, e in ((f_err, 'errors ' + g_err, e_err), (f_lat, 'latency ' + g_lat, e_lat))
                         if f is not None]
                if cands:
                    f, g, e = max(cands, key=lambda x: x[0])
                    res.effect(h, f, 'own regression (%s relative to baseline), as a bad rollout would cause' % g, [e])
        res.nodata = all(g == 'NODATA' for g in (g_err, g_lat, g_rate, g_inf))
    elif scope == 'datastore':
        svc, slot, kind = rest.split('/')
        g1, e1 = one(('ds_err', svc, slot, kind), 'ds_err')
        g2, e2 = one(('ds_lat', svc, slot, kind), 'ds_lat')
        best = 'STRONG' if 'STRONG' in (g1, g2) else 'WEAK' if 'WEAK' in (g1, g2) else 'NONE' \
            if 'NONE' in (g1, g2) else 'NODATA'
        keys = [e1 if g1 == best else None, e2 if g2 == best else None] if best in ('STRONG', 'WEAK') else [e1, e2]
        sig_ = lock_signature(view, ctx, svc, slot, kind)
        if sig_ is not None:
            res.result['ops_by_op'] = sig_['ops']
        e_lock = res.ev('METRIC', sig_['pointer'], '%s: %d of %d operations on datastore %s failed after onset, %d of them '
                        'writes (op-labelled operation counters)' % (svc, sig_['bad'], sig_['n'], slot, sig_['bad_writes'])) \
            if sig_ and sig_['signature'] else None
        for h in _hyps(ctx, 'datastore', svc, slot, kind):
            f = {'STRONG': 4.0, 'WEAK': 1.5, 'NONE': 0.2}.get(best, 1.0)
            res.effect(h, f, 'datastore latency/failures %s relative to baseline' % best, keys)
            if e_lock and h['mechanism'] == 'DB_LOCK_CONTENTION':
                res.effect(h, 1.5, LOCK_SIGNATURE, [e_lock])
        if best == 'STRONG':
            for h in _hyps(ctx, 'service', svc):
                if h['mechanism'] in ('ERROR_RATE', 'LATENCY'):
                    res.effect(h, 0.6, 'its datastore %s degraded; symptoms at %s are explained by it' % (slot, svc), keys)
        res.nodata = best == 'NODATA'
    elif scope == 'queue':
        svc, slot = rest.split('/')
        g1, e1 = one(('q_depth', svc, slot), 'q_depth')
        g2, e2 = one(('q_lat', svc, slot), 'q_lat')
        best = 'STRONG' if 'STRONG' in (g1, g2) else 'WEAK' if 'WEAK' in (g1, g2) else 'NONE' \
            if 'NONE' in (g1, g2) else 'NODATA'
        keys = [e1 if g1 == best else None, e2 if g2 == best else None] if best in ('STRONG', 'WEAK') else [e1, e2]
        for h in _hyps(ctx, 'queue', svc, slot):
            f = {'STRONG': 4.0, 'WEAK': 1.5, 'NONE': 0.2}.get(best, 1.0)
            res.effect(h, f, 'queue depth/consume duration %s relative to baseline' % best, keys)
        res.nodata = best == 'NODATA'
    res.summary = '; '.join('%s %s' % (k, v['grade']) for k, v in sorted(res.result.items()) if 'grade' in v) or 'no series'
    return res


def _increase(view, i, lo, hi):
    """Counter increase of metric series i over (lo, hi], from samples at or before hi only (a series first observed after
    lo started from zero, as in View.signals; a decrease is a counter reset)."""
    pts = [(a, v) for a, v in view.series[i][3] if a <= hi + 1e-9]
    before = [v for a, v in pts if a <= lo + 1e-9]
    prev, tot = (before[-1] if before else 0.0), 0.0
    for a, v in pts:
        if a > lo + 1e-9:
            tot += v - prev if v >= prev else v
            prev = v
    return tot


def lock_signature(view, ctx, svc, slot, kind):
    """The lock-contention signature of a datastore slot from its op-labelled datastore_ops_total counters (metrics are in
    every view, live ones included; logs may be missing): {'ops': {op: [ops, failed]}, 'n', 'bad', 'bad_writes',
    'signature', 'pointer'} over (onset, cutoff], or None when the slot has no op-labelled counter. The signature holds
    under the same rule as LOG_SEARCH: at least 3 failed operations, a failure fraction >= 5 % and more than 5 points
    above the baseline window's, and >= 70 % of the failures on write operations (WRITE_OPS)."""
    s = (ctx.get('signals') or {}).get(('ds_err', svc, slot, kind))
    series = [i for i in (s.pointers if s is not None else ()) if view.series[i][1] == 'datastore_ops_total'
              and view.series[i][2].get('op')]
    if not series:
        return None
    t, t0 = ctx['t'], view.t0

    def count(lo, hi):
        ops, worst = {}, None
        for i in series:
            lab = view.series[i][2]
            n = _increase(view, i, lo, hi)
            x = ops.setdefault(lab['op'], [0.0, 0.0])
            x[0] += n
            if lab.get('outcome') not in ('ok', 'success'):
                x[1] += n
                if n > 0 and lab['op'] in WRITE_OPS and (worst is None or n > worst[0]):
                    worst = (n, i)
        return ops, worst
    ops, worst = count(ctx['onset'], t)
    base, _ = count(t0, t0 + BASELINE_S)
    n, bad = sum(v[0] for v in ops.values()), sum(v[1] for v in ops.values())
    badw = sum(v[1] for op, v in ops.items() if op in WRITE_OPS)
    bn, bbad = sum(v[0] for v in base.values()), sum(v[1] for v in base.values())
    ok = bad >= 3 and n > 0 and bad / n >= 0.05 and bad / n > (bbad / bn if bn else 0.0) + 0.05 and badw >= 0.7 * bad
    return {'ops': {op: [r6(v[0]), r6(v[1])] for op, v in sorted(ops.items())}, 'n': int(round(n)), 'bad': int(round(bad)),
            'bad_writes': int(round(badw)), 'signature': ok and worst is not None,
            'pointer': view.sample_ptr(worst[1], t) if worst else None}


# --------------------------------------------------------------------------------------------- TRACE_LOOKUP
def _slot_kinds(ctx, svc):
    return {k[2]: k[3] for k in ctx['signals'] if k[0] in ('ds_lat', 'ds_err') and k[1] == svc}


def _trace_window(view, svc, lo, hi, kinds):
    traces = view.raw['traces']
    st = {'n': 0, 'err': 0, 'origin': [], 'blamed': collections.Counter(), 'blamed_ex': {}, 'self': [], 'dur': [],
          'child': collections.defaultdict(list), 'child_ex': {}, 'cons': collections.defaultdict(list),
          'delay': collections.defaultdict(list), 'slowest': None, 'first': None,
          # BRAIN-P1 R2: per queue slot, the consumer spans' own time and time per child call target
          'cself': collections.defaultdict(list), 'cchild': collections.defaultdict(lambda: collections.defaultdict(list)),
          'cchild_ex': collections.defaultdict(dict)}
    for i in view.spans(svc, lo, hi):
        s = traces[i]
        if s['kind'] == 'CONSUMER' and s.get('queue_slot'):
            q = s['queue_slot']
            st['cons'][q].append(view.span_end[i] - view.span_start[i])
            p = view.span_idx.get(s.get('parent_span_id'))
            if p is not None and view.span_end[p] <= hi:
                st['delay'][q].append(max(0.0, view.span_start[i] - view.span_start[p]))
        if s['kind'] not in ('SERVER', 'CONSUMER'):
            continue
        dur = view.span_end[i] - view.span_start[i]
        st['n'] += 1
        st['first'] = i if st['first'] is None else st['first']
        if st['slowest'] is None or dur > st['slowest'][0]:
            st['slowest'] = (dur, i)
        child_sum, bad_children, kids = 0.0, [], []
        for c in view.children.get(s['span_id'], ()):
            if view.span_end[c] > hi:
                continue
            cs = traces[c]
            cd = view.span_end[c] - view.span_start[c]
            child_sum += cd
            if cs.get('datastore_slot'):
                tgt = ('datastore', cs['datastore_slot'], kinds.get(cs['datastore_slot']))
            elif cs['kind'] == 'PRODUCER':
                tgt = ('queue', cs.get('queue_slot'))
            else:
                callee = None
                for g in view.children.get(cs['span_id'], ()):
                    if view.span_end[g] <= hi and traces[g].get('service') != svc:
                        callee = traces[g]['service']
                        break
                tgt = ('service', callee) if callee else ('unanswered',)
            st['child'][tgt].append(cd)
            st['child_ex'].setdefault(tgt, c)
            kids.append((tgt, cd, c))
            if cs.get('status') == 'ERROR' or (cs.get('http_status_code') or 0) >= 500:
                bad_children.append((tgt, c))
        st['self'].append(max(0.0, dur - child_sum))
        st['dur'].append(dur)
        if s['kind'] == 'CONSUMER' and s.get('queue_slot'):
            q = s['queue_slot']
            st['cself'][q].append(max(0.0, dur - child_sum))
            for tgt, cd, c in kids:
                st['cchild'][q][tgt].append(cd)
                st['cchild_ex'][q].setdefault(tgt, c)
        if s.get('status') == 'ERROR' or (s.get('http_status_code') or 0) >= 500:
            st['err'] += 1
            if not bad_children:
                st['origin'].append(i)
            for tgt, c in bad_children:
                st['blamed'][tgt] += 1
                st['blamed_ex'].setdefault(tgt, c)
    return st


def trace_lookup(view, ctx, target):
    res = Result('TRACE_LOOKUP', target)
    svc = target.partition(':')[2]
    kinds = _slot_kinds(ctx, svc)
    t0 = view.t0
    base = _trace_window(view, svc, t0, t0 + BASELINE_S, kinds)
    post = _trace_window(view, svc, ctx['onset'], ctx['t'], kinds)
    origin_frac = r6(len(post['origin']) / post['err']) if post['err'] else None
    self_ratio = _ratio(post['self'], base['self'])
    child_ratio = {tgt: _ratio(v, base['child'].get(tgt, [])) for tgt, v in post['child'].items()}
    res.result = {'service': svc, 'post_entry_spans': post['n'], 'post_errors': post['err'],
                  'post_origin_errors': len(post['origin']), 'origin_fraction': origin_frac,
                  'self_time_ratio': self_ratio, 'baseline_entry_spans': base['n'],
                  'blamed_errors': sorted([list(map(str, k)), v] for k, v in post['blamed'].items()),
                  'child_time_ratio': sorted([list(map(str, k)), v] for k, v in child_ratio.items())}
    res.nodata = post['n'] == 0 and not post['cons']
    e_origin = res.ev('TRACE', '/traces/%d' % post['origin'][0], '%s: %d of %d failed requests show no failing '
                      'dependency call (origin in %s)' % (svc, len(post['origin']), post['err'], svc)) if post['origin'] else None
    e_none = res.ev('TRACE', '/traces/%d' % post['first'], '%s: %d requests after onset, none failed' % (svc, post['n'])) \
        if post['first'] is not None and post['err'] == 0 else None
    e_slow = None
    if post['slowest'] and self_ratio is not None:
        e_slow = res.ev('TRACE', '/traces/%d' % post['slowest'][1], '%s: own processing time x%s of baseline (slowest '
                        'request %.3f s)' % (svc, _fmt(self_ratio), post['slowest'][0]))
    e_blame = {tgt: res.ev('TRACE', '/traces/%d' % c, '%s: %d failed requests follow a failing call to %s' % (
        svc, post['blamed'][tgt], '/'.join(str(x) for x in tgt if x))) for tgt, c in sorted(post['blamed_ex'].items(), key=str)
        if post['blamed'][tgt] >= 3}
    e_child = {tgt: res.ev('TRACE', '/traces/%d' % post['child_ex'][tgt], '%s: time in calls to %s x%s of baseline' % (
        svc, '/'.join(str(x) for x in tgt if x), _fmt(r))) for tgt, r in sorted(child_ratio.items(), key=str)
        if r is not None and (r >= 2.0 or r < 1.3)}
    max_child = max([r for r in child_ratio.values() if r is not None] or [0.0])
    origin = None   # (factor, reason, evidence): do failed requests originate in svc itself?
    if post['err'] >= 3 and origin_frac is not None:
        if origin_frac >= 0.5:
            origin = (3.0, 'most failed requests originate in %s itself' % svc, [e_origin], 'ABSENCE')   # no failing child seen
        elif origin_frac < 0.2:
            origin = (0.3, 'failed requests at %s follow failing dependency calls (propagated)' % svc,
                      list(e_blame.values())[:3], 'PRESENCE')
    elif post['err'] == 0 and post['n'] >= 10:
        origin = (0.5, 'no failed requests at %s in traces' % svc, [e_none], 'ABSENCE')
    for h in _hyps(ctx, 'service', svc):
        m = h['mechanism']
        if m == 'ERROR_RATE' and origin:
            res.effect(h, *origin)
        elif m == 'BAD_DEPLOY':
            # a bad rollout originates errors or slows the service itself
            if origin and origin[0] != 0.5:
                res.effect(h, *origin)
            elif self_ratio is not None and self_ratio >= 2.0:
                res.effect(h, 3.0, 'own processing time rose x%s' % _fmt(self_ratio), [e_slow], basis='PRESENCE')
            elif origin and self_ratio is not None and self_ratio < 1.3:
                res.effect(h, 0.5, 'no failed requests and unchanged own processing time at %s' % svc, [e_none, e_slow],
                           basis='ABSENCE')
        elif m in ('LATENCY', 'RESOURCE_SATURATION') and self_ratio is not None:
            if self_ratio >= 2.0:
                res.effect(h, 3.0 if m == 'LATENCY' else 1.5, 'own processing time rose x%s' % _fmt(self_ratio), [e_slow],
                           basis='PRESENCE')
            elif self_ratio < 1.3:
                slow = [e_child[t] for t, r in child_ratio.items() if r is not None and r >= 2.0 and t in e_child]
                if m == 'LATENCY' and max_child >= 2.0:
                    res.effect(h, 0.3, 'own processing time unchanged; the time is spent in slower dependency calls',
                               [e_slow] + slow[:2], basis='PRESENCE')
                else:
                    res.effect(h, 0.6, 'own processing time unchanged (x%s)' % _fmt(self_ratio), [e_slow], basis='PRESENCE')
    for h in ctx['hyps']:
        c = h['component']
        if c[0] == 'datastore' and c[1] == svc:
            tg = [t for t in post['child'] if t[0] == 'datastore' and t[1] == c[2] and t[2] in (c[3], None)]
            sup = [(t, 'blame') for t in tg if t in e_blame] + [(t, 'slow') for t in tg if (child_ratio.get(t) or 0) >= 2.0]
            if sup:
                res.effect(h, 3.0, 'requests of %s fail or slow down in calls to datastore %s' % (svc, c[2]),
                           [e_blame.get(t) if why == 'blame' else e_child.get(t) for t, why in sup], basis='PRESENCE')
            elif tg and all(child_ratio.get(t) is not None and child_ratio[t] < 1.3 for t in tg):
                res.effect(h, 0.4, 'calls to datastore %s are as fast as baseline and do not fail' % c[2],
                           [e_child.get(t) for t in tg], basis='ABSENCE')     # "do not fail": no failing call seen
        elif c[0] == 'queue' and c[1] == svc:
            r1 = _ratio(post['cons'].get(c[2], []), base['cons'].get(c[2], []))
            r2 = _ratio(post['delay'].get(c[2], []), base['delay'].get(c[2], []))
            # BRAIN-P1 R2: where the consume time went (own processing vs child calls), as for service LATENCY
            r_own = _ratio(post['cself'].get(c[2], []), base['cself'].get(c[2], []))
            r_kid = {tg: _ratio(v, base['cchild'].get(c[2], {}).get(tg, [])) for tg, v in post['cchild'].get(c[2], {}).items()}
            slow_kids = sorted((tg for tg, r in r_kid.items() if r is not None and r >= 2.0), key=str)
            res.result.setdefault('queue', {})[c[2]] = {
                'consume_ratio': r1, 'delay_ratio': r2, 'own_time_ratio': r_own,
                'child_time_ratio': sorted([list(map(str, tg)), r] for tg, r in r_kid.items())}
            vals = [r for r in (r1, r2) if r is not None]
            if vals:
                idx = next((i for i in reversed(view.spans(svc, ctx['onset'], ctx['t']))
                            if view.raw['traces'][i].get('queue_slot') == c[2] and view.raw['traces'][i]['kind'] == 'CONSUMER'), None)
                k = res.ev('TRACE', '/traces/%d' % idx, '%s consumer of %s: consume x%s, queue delay x%s of baseline' % (
                    svc, c[2], _fmt(r1), _fmt(r2))) if idx is not None else None
                if r1 is not None and r1 >= 2.0 and r_own is not None and r_own < 1.3 and slow_kids:
                    tg = slow_kids[0]
                    name = '/'.join(str(x) for x in tg if x)
                    kk = res.ev('TRACE', '/traces/%d' % post['cchild_ex'][c[2]][tg], '%s consumer of %s: own time x%s of '
                                'baseline; time in calls to %s x%s of baseline' % (svc, c[2], _fmt(r_own), name, _fmt(r_kid[tg])))
                    res.effect(h, 0.3, 'consume duration rose x%s but the consumer\'s own time is unchanged (x%s): the time '
                               'is spent in slower dependency calls (%s); the slowdown is inherited' % (
                                   _fmt(r1), _fmt(r_own), name), [k, kk], basis='PRESENCE')
                elif max(vals) >= 2.0:
                    res.effect(h, 3.0, 'consume duration or queue delay rose x%s' % _fmt(max(vals)), [k], basis='PRESENCE')
                elif max(vals) < 1.3:
                    res.effect(h, 0.4, 'consume duration and queue delay near baseline', [k], basis='PRESENCE')
        elif c[0] == 'service' and c[1] != svc and ('service', c[1]) in post['child']:
            tgt = ('service', c[1])
            r = child_ratio.get(tgt)
            m = h['mechanism']
            if tgt in e_blame and m in ('ERROR_RATE', 'POD_CRASH', 'BAD_DEPLOY'):
                res.effect(h, 2.0 if m == 'ERROR_RATE' else 1.5, 'failed %s requests follow failing calls to %s' % (
                    svc, c[1]), [e_blame[tgt]], basis='PRESENCE')
            elif r is not None and r >= 2.0 and m in ('LATENCY', 'RESOURCE_SATURATION'):
                res.effect(h, 2.0 if m == 'LATENCY' else 1.5, '%s calls to %s slowed x%s' % (svc, c[1], _fmt(r)),
                           [e_child.get(tgt)], basis='PRESENCE')
            elif r is not None and r < 1.3 and tgt not in e_blame and m in ('ERROR_RATE', 'LATENCY'):
                res.effect(h, 0.6, 'calls from %s to %s neither fail nor slow down' % (svc, c[1]), [e_child.get(tgt)],
                           basis='ABSENCE')
    res.summary = '%s: %d post-onset requests, %d failed (%s originate locally), own-time x%s' % (
        svc, post['n'], post['err'], len(post['origin']), _fmt(self_ratio))
    return res


# --------------------------------------------------------------------------------------------- LOG_SEARCH
def _log_window(view, svc, lo, hi):
    logs = view.raw['logs']
    st = {'n': 0, 'req': 0, '5xx': 0, 'first5xx': None, 'ds': collections.defaultdict(lambda: [0, 0, 0, None]),
          'dn': collections.defaultdict(lambda: [0, 0, None]), 'q': collections.defaultdict(lambda: [0, 0, None]),
          'first': None}
    for i in view.logs(svc, lo, hi):
        x = logs[i]
        st['n'] += 1
        st['first'] = i if st['first'] is None else st['first']
        ev = x.get('event')
        if ev == 'request_complete':
            st['req'] += 1
            if (x.get('status') or 0) >= 500:
                st['5xx'] += 1
                st['first5xx'] = i if st['first5xx'] is None else st['first5xx']
        elif ev == 'datastore_op':
            d = st['ds'][x.get('datastore_slot')]
            d[0] += 1
            if x.get('outcome') != 'ok':
                d[1] += 1
                d[2] += x.get('op') in WRITE_OPS
                d[3] = i if d[3] is None else d[3]
        elif ev == 'downstream_call':
            d = st['dn'][x.get('call_slot')]
            d[0] += 1
            if x.get('outcome') != 'ok':
                d[1] += 1
                d[2] = i if d[2] is None else d[2]
        elif ev in ('queue_consume', 'queue_publish'):
            d = st['q'][(ev, x.get('queue_slot'))]
            d[0] += 1
            if x.get('outcome') not in ('ok', None):
                d[1] += 1
                d[2] = i if d[2] is None else d[2]
    return st


def log_search(view, ctx, target):
    res = Result('LOG_SEARCH', target)
    svc = target.partition(':')[2]
    t0, t = view.t0, ctx['t']
    base = _log_window(view, svc, t0, t0 + BASELINE_S)
    post = _log_window(view, svc, ctx['onset'], t)
    dur_post = max(t - ctx['onset'], 1e-9)
    base_rate, post_rate = base['n'] / BASELINE_S, post['n'] / dur_post
    depbad = sum(v[1] for v in post['ds'].values()) + sum(v[1] for v in post['dn'].values())
    res.result = {'service': svc, 'post_lines': post['n'], 'post_requests': post['req'], 'post_5xx': post['5xx'],
                  'baseline_rate_per_s': r6(base_rate), 'post_rate_per_s': r6(post_rate),
                  'datastore': {str(k): v[:3] for k, v in sorted(post['ds'].items(), key=str)},
                  'downstream': {str(k): v[:2] for k, v in sorted(post['dn'].items(), key=str)},
                  'queue': {'%s:%s' % k: v[:2] for k, v in sorted(post['q'].items(), key=str)}}
    res.nodata = post['n'] == 0 and base['n'] == 0
    e5 = res.ev('LOG', '/logs/%d' % post['first5xx'], '%s logged %d HTTP 5xx responses after onset, with %d failing '
                'dependency operations' % (svc, post['5xx'], depbad)) if post['first5xx'] is not None else None
    e_ok = res.ev('LOG', '/logs/%d' % post['first'], '%s: %d log lines after onset, %d requests, no 5xx' % (
        svc, post['n'], post['req'])) if post['first'] is not None and post['5xx'] == 0 else None
    e_ds = {}
    for slot, (n, bad, badw, first) in sorted(post['ds'].items(), key=str):
        if bad:
            e_ds[slot] = res.ev('LOG', '/logs/%d' % first, '%s: %d of %d datastore ops on %s failed (%d writes)' % (
                svc, bad, n, slot, badw))
    for h in ctx['hyps']:
        c, m = h['component'], h['mechanism']
        if c[0] == 'datastore' and c[1] == svc:
            n, bad, badw, _ = post['ds'].get(c[2], [0, 0, 0, None])
            bn, bbad = base['ds'].get(c[2], [0, 0, 0, None])[:2]
            if bad >= 3 and bad / n >= 0.05 and bad / n > (bbad / bn if bn else 0.0) + 0.05:
                res.effect(h, 2.5, '%d of %d %s datastore ops failed after onset' % (bad, n, c[2]), [e_ds.get(c[2])],
                           basis='PRESENCE')
                if m == 'DB_LOCK_CONTENTION' and badw >= 0.7 * bad and lock_signature(view, ctx, svc, c[2], c[3]) is None:
                    # only when the metrics carry no op-labelled operation counters: the signature is one fact, weighed
                    # once (METRIC_RANGE reads it from the counters whenever they exist)
                    res.effect(h, 1.5, LOCK_SIGNATURE,
                               [e_ds.get(c[2])], basis='PRESENCE')
            elif n >= 10 and bad == 0 and m not in LATENCY_ONLY_DS:
                # BRAIN-P1 R1: logged outcomes carry no duration, so success cannot contradict a latency mechanism
                res.effect(h, 0.5, 'all %d %s datastore ops succeeded after onset' % (n, c[2]), [e_ok or e5], basis='ABSENCE')
        elif c[0] == 'queue' and c[1] == svc:
            bad = sum(v[1] for k, v in post['q'].items() if k[1] == c[2])
            first = next((v[2] for k, v in sorted(post['q'].items(), key=str) if k[1] == c[2] and v[2] is not None), None)
            if bad >= 3 and first is not None:
                k = res.ev('LOG', '/logs/%d' % first, '%s: %d failed queue operations on %s' % (svc, bad, c[2]))
                res.effect(h, 2.0, '%d failed queue operations on %s' % (bad, c[2]), [k], basis='PRESENCE')
        elif c[0] == 'service' and c[1] == svc:
            if m in ('ERROR_RATE', 'BAD_DEPLOY'):
                if post['5xx'] >= 3:
                    if depbad >= 0.8 * post['5xx']:
                        res.effect(h, 0.4, '%s 5xx are matched by failing dependency operations' % svc,
                                   [e5] + list(e_ds.values())[:2], basis='PRESENCE')
                    elif depbad <= 0.2 * post['5xx']:
                        res.effect(h, 2.0, '%s 5xx have no matching dependency failures' % svc, [e5], basis='ABSENCE')
                elif m == 'ERROR_RATE' and post['req'] >= 20 and post['5xx'] == 0:
                    res.effect(h, 0.6, 'no 5xx logged by %s after onset' % svc, [e_ok], basis='ABSENCE')
            elif m == 'POD_CRASH' and base_rate >= 0.5:
                anchor = post['first'] if post['first'] is not None else base['first']
                k = res.ev('LOG', '/logs/%d' % anchor, '%s log volume %.2f/s after onset vs %.2f/s baseline' % (
                    svc, post_rate, base_rate)) if anchor is not None else None
                if post_rate < 0.5 * base_rate:
                    res.effect(h, 2.0, 'log volume dropped below half of baseline (service interruption)', [k],
                               basis='ABSENCE')     # inferred from missing log lines
                elif post_rate >= 0.8 * base_rate:
                    res.effect(h, 0.8, 'log volume stayed near baseline', [k], basis='ABSENCE')   # volume = coverage-bound
    res.summary = '%s: %d lines after onset, %d 5xx, %d failing dependency operations' % (svc, post['n'], post['5xx'], depbad)
    return res


# --------------------------------------------------------------------------------------------- K8S_STATUS
def k8s_status(view, ctx, target):
    res = Result('K8S_STATUS', target)
    w = target.partition(':')[2]
    t, onset = ctx['t'], ctx['onset']
    evs = view.events_until(t)
    crashes = [x for x in crash_events(view, t, view.t0 + BASELINE_S) if x[3] == w]
    probes = [x for x in crash_events(view, t, view.t0 + BASELINE_S, WEAK_POD_REASONS) if x[3] == w]
    rollouts = [(i, at, e) for i, at, e in evs if e['reason'] == ROLLOUT_REASON and e['object_kind'] == 'Deployment'
                and e['object_name'] == w and onset - CHANGE_LOOKBACK_S <= at <= t]
    pods = [(i, at, p) for i, at, p in view.pods_until(t) if p.get('workload') == w]
    restarts = [(i, p) for i, _, p in pods if any((c.get('restart_count') or 0) > 0 for c in p.get('containers', []))]
    deps = [(i, d) for i, _, d in view.deployments_until(t) if d.get('workload') == w]
    rev = max([d.get('revision') or 0 for _, d in deps] or [0])
    res.result = {'workload': w, 'crash_events': len(crashes), 'rollout_events': len(rollouts), 'pods_observed': len(pods),
                  'pods_with_restarts': len(restarts), 'deployment_revision': rev or None,
                  'probe_warning_events': len(probes), 'events_until_t': len(evs)}
    e_crash = res.ev('K8S_STATUS', '/kubernetes/events/%d' % crashes[0][0], '%s: %s event at %s (%d crash/kill events '
                     'after baseline)' % (w, crashes[0][2]['reason'], crashes[0][2]['at'], len(crashes))) if crashes else None
    e_roll = res.ev('K8S_STATUS', '/kubernetes/events/%d' % rollouts[0][0], 'Deployment %s rollout (ScalingReplicaSet) '
                    'at %s' % (w, rollouts[0][2]['at'])) if rollouts else None
    e_rst = res.ev('K8S_STATUS', '/kubernetes/pods/%d' % restarts[0][0], '%s pod %s restart_count > 0 (cumulative; time '
                   'unknown)' % (w, restarts[0][1].get('pod'))) if restarts else None
    e_rev = res.ev('K8S_STATUS', '/kubernetes/deployments/%d' % deps[0][0], 'Deployment %s at revision %d' % (w, rev)) \
        if deps and rev > 1 and not rollouts else None
    e_probe = res.ev('K8S_STATUS', '/kubernetes/events/%d' % probes[0][0], '%s: %s probe warning at %s (%d after '
                     'baseline; weak, not a crash by itself)' % (w, probes[0][2]['reason'], probes[0][2]['at'], len(probes))) \
        if probes and not crashes else None
    e_none = res.ev('K8S_STATUS', view.event_ptr(t), 'no crash, kill or rollout events for %s up to the cutoff (%d '
                    'events observed in total)' % (w, len(evs))) if not crashes and not rollouts and not probes else None
    any_events = len(evs) > 0   # events observed up to the cutoff only (causality)
    for h in ctx['hyps']:
        c, m = h['component'], h['mechanism']
        if c[0] not in ('service', 'workload') or c[1] != w:
            continue
        if m == 'POD_CRASH':
            if crashes:
                res.effect(h, 5.0, 'crash/kill events for %s after baseline' % w, [e_crash], basis='PRESENCE')
            elif probes or restarts:
                res.effect(h, 1.5, 'probe warnings or container restarts (weak: no crash/kill event)', [e_probe, e_rst],
                           basis='PRESENCE')
            else:
                res.effect(h, 0.4 if any_events else 0.7, 'no crash or kill events for %s' % w, [e_none], basis='ABSENCE')
        elif m == 'BAD_DEPLOY':
            if rollouts:
                res.effect(h, 6.0, 'a rollout of %s started within %ds before onset or after it' % (w, CHANGE_LOOKBACK_S),
                           [e_roll], basis='PRESENCE')
            elif e_rev:
                res.effect(h, 1.5, 'deployment revision > 1 (rollout time unknown)', [e_rev], basis='PRESENCE')
            else:
                e_nr = e_none or res.ev('K8S_STATUS', view.event_ptr(t), 'no rollout (ScalingReplicaSet) of %s '
                                        'within %ds before onset up to the cutoff' % (w, CHANGE_LOOKBACK_S))
                res.effect(h, 0.15, 'no rollout of %s observed' % w, [e_nr], basis='ABSENCE')
        elif m in SERVICE_OWN:
            if rollouts:
                res.effect(h, 0.6, 'a rollout of %s explains a change better than a spontaneous one' % w, [e_roll],
                           basis='PRESENCE')
            elif crashes:
                res.effect(h, 0.7, 'crash events explain the interruption better', [e_crash], basis='PRESENCE')
    res.summary = '%s: %d crash/kill events, %d rollouts, %d pods with restarts, revision %s' % (
        w, len(crashes), len(rollouts), len(restarts), rev or 'n/a')
    return res


# --------------------------------------------------------------------------------------------- TOPOLOGY
def topology(view, ctx, target):
    res = Result('TOPOLOGY', target)
    edges, anom, dep_anom = ctx['edges'], ctx['anomalous_services'], ctx['anomalous_deps']
    res.result = {'edges': sorted([a, b] for a in edges for b in edges[a]), 'anomalous_services': sorted(anom),
                  'anomalous_dependencies': sorted('/'.join(map(str, d)) for d in dep_anom)}
    res.nodata = not edges and not anom
    # a service whose own downstream calls are confirmed failing or slow (dn_err / dn_lat, metrics) is never the deepest
    # anomalous service, whether or not the callee shows a signal of its own (a low-rate callee may have none)
    dn = {}
    for key in sorted(ctx['signals'], key=str):
        x = ctx['signals'][key]
        if key[0] in ('dn_err', 'dn_lat') and x.confirmed and x.confirm_time <= ctx['t'] and key[1] not in dn:
            dn[key[1]] = x
    deepest = {}
    for s in sorted({h['component'][1] for h in ctx['hyps'] if h['component'][0] == 'service'}):
        down = sorted(set(edges.get(s, {})) & anom)
        own_dep = sorted('/'.join(map(str, d[1:])) for d in dep_anom if d[1] == s)
        if s in anom and (down or own_dep):
            if down:
                k = res.ev('TOPOLOGY', '/traces/%d' % edges[s][down[0]], '%s calls anomalous %s' % (s, ', '.join(down)))
            else:
                k = res.ev('TOPOLOGY', ctx['dep_ptr'][next(d for d in sorted(dep_anom, key=str) if d[1] == s)],
                           '%s depends on anomalous %s' % (s, ', '.join(own_dep)))
            deepest[s] = (False, k, down + own_dep)
        elif s in dn:
            x = dn[s]
            k = res.ev('TOPOLOGY', view.sample_ptr(x.primary, ctx['t']), '%s: its own downstream calls (%s) are anomalous: '
                       'not the deepest anomalous service' % (s, x.describe()))
            deepest[s] = (False, k, ['its downstream calls (%s)' % '/'.join(x.dep)])
        elif s in anom and not edges:
            continue    # no call edge observed (no spans in the view): whether s is the deepest is unobserved
        elif s in anom:
            k = res.ev('TOPOLOGY', ctx['svc_ptr'][s], '%s is the deepest anomalous service: none of its '
                       'callees (%s) or dependencies is anomalous' % (s, ', '.join(sorted(edges.get(s, {}))) or 'none'))
            deepest[s] = (True, k, [])
    for h in ctx['hyps']:
        c, m = h['component'], h['mechanism']
        if c[0] == 'service' and c[1] in deepest:
            is_deep, k, down = deepest[c[1]]
            if is_deep:
                res.effect(h, 2.0, '%s is the deepest anomalous service on the call graph' % c[1], [k])
            else:
                res.effect(h, 0.3, 'symptoms at %s can be inherited from %s' % (
                    c[1], ', '.join(down)), [k])
        elif c in dep_anom:
            k = res.ev('TOPOLOGY', ctx['dep_ptr'][c], '%s is an anomalous leaf dependency of %s' % (
                h['suspected_component'], c[1]))
            res.effect(h, 1.5, 'an anomalous leaf dependency (nothing below it)', [k])
    res.summary = '%d call edges; anomalous services %s; anomalous dependencies %d' % (
        sum(len(v) for v in edges.values()), ', '.join(sorted(anom)) or 'none', len(dep_anom))
    return res


# --------------------------------------------------------------------------------------------- MODEL_SCORE_LOOKUP
def model_score_lookup(view, ctx, target):
    """The score gate's admitted records become MODEL_SCORE evidence; refused records (inputs.rejected_scores) never do.

    No score moves a posterior (likelihood factor 1 for every hypothesis): the model streams read the same
    telemetry the other queries already weigh, so multiplying them in would count that evidence twice. A SCORED record
    with a verdict and a SERVICE subject is cited (supporting if ANOMALOUS, contradicting if NOT_ANOMALOUS) only for
    the hypotheses whose component is that service. NOT_SCOREABLE records, NO_THRESHOLD scores and VIEW-subject records
    are abstentions: recorded, cited for nothing."""
    res = Result('MODEL_SCORE_LOOKUP', target)
    rows = []
    for s in ctx['scores']:
        sid = s['stream']['stream_id']
        subj = (s.get('binding') or {}).get('subject') or {}
        where = '%s %s' % (subj.get('kind'), subj.get('id'))
        if s['status'] == 'NOT_SCOREABLE':
            txt = '%s NOT_SCOREABLE (%s) for %s: abstention, not signal' % (sid, s['not_scoreable']['reason'], where)
            ptr = '/not_scoreable/reason'
        else:
            txt = '%s SCORED %s, verdict %s for %s' % (sid, _fmt(s['score']), s['verdict'], where)
            ptr = '/verdict'
        rows.append([sid, subj.get('kind'), subj.get('id'), s['status'], s['seal']['content_sha256']])
        k = res.ev('MODEL_SCORE', ptr, txt, source=s['seal']['content_sha256'])
        if s['status'] == 'SCORED' and subj.get('kind') == 'SERVICE' and s['verdict'] in ('ANOMALOUS', 'NOT_ANOMALOUS'):
            for h in ctx['hyps']:
                if h['component'] == ('service', subj.get('id')):
                    res.citations.append((h['hypothesis_id'], 'support' if s['verdict'] == 'ANOMALOUS' else 'contra', k))
    refused = dict(ctx.get('refusal_counts') or {})      # every refusal, listed or not
    if not refused:
        for x in ctx.get('rejected') or ():
            refused[x['reason']] = refused.get(x['reason'], 0) + 1
    res.result = {'scores': rows, 'refused': dict(sorted(refused.items()))}
    res.nodata = not rows and not refused
    res.summary = '; '.join(e['summary'] for e in res.evidence) or 'no score record admitted'
    if refused:
        res.summary += '; refused by the score gate: %s' % ', '.join('%s x%d' % kv for kv in sorted(refused.items()))
    return res


RUNNERS = {'METRIC_RANGE': metric_range, 'TRACE_LOOKUP': trace_lookup, 'LOG_SEARCH': log_search,
           'K8S_STATUS': k8s_status, 'TOPOLOGY': topology, 'MODEL_SCORE_LOOKUP': model_score_lookup}


STREAM_OF = {'K8S_STATUS': 'kubernetes', 'LOG_SEARCH': 'logs', 'TRACE_LOOKUP': 'traces'}


def run(view, ctx, kind, target):
    res = RUNNERS[kind](view, ctx, target)
    stream = STREAM_OF.get(kind)
    if not candidate.ON or not stream:
        return res
    lo = min(view.t0, ctx['onset'] - CHANGE_LOOKBACK_S) if kind == 'K8S_STATUS' else None   # the rollout lookback
    if not view.stream_covered(stream, ctx['t'], lo):
        # B1 (candidate): the view does not cover this stream over [lo, cutoff], so a factor inferred from missing items
        # on it (ABSENCE, or unclassified) is UNOBSERVED in either direction: it is not applied. PRESENCE factors cite
        # observed items and apply in both directions. Evidence items cited only by dropped factors are withdrawn.
        n = 0
        for h in list(res.effects):
            pairs = list(zip(res.effects[h], res.basis[h]))
            keep = [e for e, b in pairs if b == 'PRESENCE']
            n += len(pairs) - len(keep)
            if keep:
                res.effects[h] = keep
            else:
                del res.effects[h]
        used = {k for effs in res.effects.values() for _, _, ks in effs for k in ks} | {k for _, _, k in res.citations}
        res.evidence = [e for e in res.evidence if e['key'] in used]
        res.result = dict(res.result, stream_covered_at_cutoff=False, unobserved_factors_dropped=n)
        res.summary += ' [%s not covered by the view at the cutoff: absence UNOBSERVED, %d absence-based factor(s) ' \
                       'not applied]' % (stream, n)
    return res


def anomaly_context(view, det):
    """Anomalous services and dependencies at the cutoff, each with a JSON pointer (for TOPOLOGY evidence)."""
    anom, dep, svc_ptr, dep_ptr = set(), set(), {}, {}
    for s in det['confirmed']:
        if s.kind in ('ds_err', 'ds_lat'):
            d = ('datastore', s.service, s.key[2], s.key[3])
        elif s.kind in ('q_lat', 'q_depth'):
            d = ('queue', s.service, s.key[2])
        else:
            d = None
        if d:
            dep.add(d)
            dep_ptr.setdefault(d, view.sample_ptr(s.primary, det['cutoff']))
        if s.kind == 'http_rate':
            continue    # a traffic drop is also what an upstream fault causes downstream: not a localizing anomaly
        anom.add(s.service)
        svc_ptr.setdefault(s.service, view.sample_ptr(s.primary, det['cutoff']))
    for i, _, _, w in det['events']:
        if w.startswith('svc-'):
            anom.add(w)
            svc_ptr.setdefault(w, '/kubernetes/events/%d' % i)
    return anom, dep, svc_ptr, dep_ptr


def workload_from_event(e):
    return workload_of(e['object_kind'], e['object_name'])
