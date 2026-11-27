"""Compound-interaction evaluator (odys.factory.v2.compound-evaluation.v1), offline only.

Evaluates one N-member (N >= 2) compound episode (executor shapes E3 independent / E4 + DC-1 causal_chain; any compound-spec.v1
via compound_spec.evaluator_timeline) from sealed evidence. A two-member record is unchanged by the N-member generalisation:
"BOTH" in a class name means every member; OVERLAP is any segment with >= 2 members active; the additive reference sums every
member-ALONE excess; timing checks of N >= 3 carry the pair suffix (-a-b); PARTIALLY_MANIFESTED (N >= 3 only) is 2..N-1
members manifested. It
injects nothing, imports no writer and is wired into no executor. Every number comes from the Prometheus export through
v2.measurement; there is no compound "score". The record states, with every reason:

  members       per-member manifestation: the member's own signal on its own target over its effect interval, against the
                in-episode baseline band (mean +- k sd of windowed baseline values) AND the baseline aggregate Wilson CI.
                MANIFESTED | NOT_MANIFESTED | MISSING | INVALID (a measurement failure is never NOT_MANIFESTED).
                Slot signals (COMPOUND-IC-V2): datastore_latency (F05/F09) reads datastore_duration_seconds_bucket on
                {service, datastore_slot} (slow fraction at the member's slow_threshold_s with the CI rule, plus the registered
                slot_datastore_p95_delta_s when min_p95_delta_s is pre-registered); queue_backlog (F07/F08) reads queue_depth on
                {service, queue_slot} in the registered growth form max(effect) - max(baseline) >= min_growth (a gauge has no CI),
                with the consumer handler time reported. Both need the target slot (or a contract match) and their criterion.
  timing        applied / cleared instants against the spec's resolved starts, `after` relations, durations and the
                relationship (causal_chain: B applied strictly after A and before A cleared), within contract.timing.tolerance_s.
  combined      system (and front-door, if declared) error ratio and slow-request fraction with Wilson 95% CIs, and the
                p-quantile latency (reported, never decides), during OVERLAP, each member-ALONE interval and the baseline.
  interaction   per CI signal: OVERLAP vs the larger member-ALONE value. A difference counts only when the two Wilson CIs are
                disjoint. causal_chain additionally needs callee->caller propagation: a pre-registered edge
                (downstream_calls_total{service, call_slot} with outcome != ok) whose OVERLAP CI lies above the baseline CI;
                downstream_attempts_total retry fractions are reported when exported.
  remediation   FACTORY_AUTO_REMEDIATION capture: mode true needs a record per member; mode false forbids any executed action.
  recovery      recovery_time of the system error ratio after the last member clears, against the baseline band.

Classification (exactly one; precedence top-down):
  INADMISSIBLE        inputs/contract malformed, fewer than two members, a member not applied or not cleared, a baseline window
                      overlapping a member, any timing check FAIL, remediation capture violated, external evaluator REJECT,
                      or (with valid telemetry) no member manifested.
  INVALID_TELEMETRY   a required metric absent, a scrape gap > max_gap_factor x scrape interval, the export not covering the
                      span, a baseline band MISSING, a member manifestation MISSING/INVALID, an OVERLAP combined measure
                      MISSING, a causal_chain edge MISSING, the recovery measurement MISSING, or external evaluator INCONCLUSIVE.
  ONLY_ONE_MANIFESTED exactly one member MANIFESTED (`only_manifested` names it).
  BOTH_INJECTED_INTERACTING  both MANIFESTED and >= 1 CI signal shows OVERLAP disjoint from the larger ALONE value
                      (causal_chain: and >= 1 propagation edge observed).
  BOTH_INJECTED_NO_MEASURABLE_INTERACTION  both MANIFESTED otherwise (including "not separable": no ALONE interval).
"""
import math
import datetime
import glob
import json
import os

from . import common, families, measurement

SCHEMA = common.schema('compound-evaluation')
CONTRACT_SCHEMA = common.schema('compound-contract')
CLASSES = ('BOTH_INJECTED_INTERACTING', 'BOTH_INJECTED_NO_MEASURABLE_INTERACTION', 'ONLY_ONE_MANIFESTED', 'INVALID_TELEMETRY',
           'INADMISSIBLE', 'PARTIALLY_MANIFESTED')
RELATIONSHIPS = ('independent', 'causal_chain')
HTTP, HIST = 'http_requests_total', 'http_request_duration_seconds_bucket'
DCALLS, DATT = 'downstream_calls_total', 'downstream_attempts_total'
# Per-member slot signals (COMPOUND-IC-V2): the datastore-operation histogram of one local datastore slot (F05/F09, the Q01
# slot_datastore_p95_delta_s series) and the queue-depth gauge of one consumer queue slot (F07/F08, the Q01
# slot_queue_depth_growth series), with the consumer handler time (R1 form) reported beside it.
DSHIST, QDEPTH = 'datastore_duration_seconds_bucket', 'queue_depth'
QCSUM, QCCNT = 'queue_consume_duration_seconds_sum', 'queue_consume_duration_seconds_count'
SIGNALS = {'error_ratio': HTTP, 'latency': HIST, 'downstream_error_ratio': DCALLS, 'datastore_latency': DSHIST,
           'queue_backlog': QDEPTH}
# The slot label a slot signal's default match adds to {'service': target}.
SLOT_LABEL = {'datastore_latency': 'datastore_slot', 'queue_backlog': 'queue_slot'}
# Default member signal by family (contract.members[step].signal overrides; a family without a default must declare one).
DEFAULT_SIGNAL = {'F01': 'error_ratio', 'F02': 'latency', 'F03': 'error_ratio', 'F04': 'latency', 'F05': 'datastore_latency',
                  'F06': 'error_ratio', 'F07': 'queue_backlog', 'F08': 'queue_backlog', 'F09': 'datastore_latency'}
ACTUATOR_FAMILY = {v['actuator']: k for k, v in families.FAMILIES.items()}
DEFAULTS = {'scrape_interval_s': 5.0, 'max_gap_factor': 3.0, 'step_s': 15.0, 'band_k': 3.0, 'min_requests': 30,
            'latency': {'quantile': 0.99, 'slow_threshold_s': 0.5}, 'recovery': {'observe_s': 120.0, 'consecutive': 3}}
EPS = 1e-6


def ts(x):
    """Epoch seconds from a number or an RFC 3339 string (nanoseconds truncated to microseconds). None stays None."""
    if x is None or isinstance(x, (int, float)) and not isinstance(x, bool):
        return None if x is None else float(x)
    s = str(x).rstrip('Z')
    off = 0.0
    if len(s) > 19 and s[-6] in '+-' and s[-3] == ':':
        sign = 1 if s[-6] == '+' else -1
        off = sign * (int(s[-5:-3]) * 3600 + int(s[-2:]) * 60)
        s = s[:-6]
    if '.' in s:
        a, b = s.split('.')
        s, f = a + '.' + b[:6], '%Y-%m-%dT%H:%M:%S.%f'
    else:
        f = '%Y-%m-%dT%H:%M:%S'
    return datetime.datetime.strptime(s, f).replace(tzinfo=datetime.timezone.utc).timestamp() - off


def _match(d):
    """JSON match -> measurement.series match (a list value means 'label in list')."""
    return {k: ((lambda v, s=frozenset(val): v in s) if isinstance(val, (list, tuple)) else val) for k, val in (d or {}).items()}


def _jsonable_match(d):
    return {k: sorted(v) if isinstance(v, (list, tuple)) else v for k, v in (d or {}).items()}


def _dur(segs):
    return sum(b - a for a, b in segs)


def _stitch(export, segs, match, relabel=None):
    """Synthetic export whose series carry each source series' counter increase over the union of half-open-left segments
    (a, b] (no double count at shared edges), so measurement.error_ratio / histogram_quantile run unchanged on [0, 1]."""
    out, resets = [], 0
    for s in measurement.series(export, **match):
        tot = None
        for a, b in segs:
            x, r = measurement.increase(s.get('values') or [], a + EPS, b)
            if x is None:
                continue
            tot, resets = (tot or 0.0) + x, resets + r
        if tot is not None:
            met = dict(s.get('metric') or {})
            if relabel:
                met['status'] = met.get(relabel, '')
            out.append({'metric': met, 'values': [[0.0, 0.0], [1.0, tot]]})
    return {'data': {'result': out}}, resets


def _min_n(r, min_n):
    if r.get('status') == 'MEASURED' and r.get('n') is not None and r['n'] < min_n:
        return measurement.m(None, 'MISSING', n=r['n'], observed_value=r['value'],
                             reason='%d observations < contract min_requests %d' % (r['n'], min_n))
    return r


def _slow_fraction(exports, metric, segs, mt, thr, min_n):
    syn, rs = _stitch(exports.get(metric), segs, mt)
    inf = below = None
    for s in syn['data']['result']:
        le, v = (s['metric'] or {}).get('le'), s['values'][-1][1]
        if le in ('+Inf', 'Inf'):
            inf = (inf or 0.0) + v
        elif le is not None and abs(float(le) - thr) < 1e-9:
            below = (below or 0.0) + v
    if not inf:
        r = measurement.m(None, 'MISSING', reason='no %s observations in the interval' % metric)
    elif below is None:
        r = measurement.m(None, 'MISSING', reason='no %s bucket at slow_threshold_s %g' % (metric, thr))
    else:
        n, k = int(round(inf)), int(round(inf - below))
        r = _min_n(measurement.m(k / n if n else None, n=n, ci=measurement.wilson(k, n), k=k, threshold_s=thr), min_n)
    return r, rs


def _gauge_max(export, segs, mt):
    """Largest gauge sample over the union of segs (queue_depth): MISSING when no sample of a matching series falls inside."""
    ss = measurement.series(export, **mt)
    if not ss:
        return measurement.m(None, 'MISSING', reason='no matching gauge series')
    vals = [float(v) for s in ss for t, v in s.get('values') or [] if any(a <= float(t) <= b for a, b in segs)]
    if not vals:
        return measurement.m(None, 'MISSING', reason='no gauge sample in the interval')
    return measurement.m(max(vals), n=len(vals))


def measure(kind, exports, segs, match, c, thr=None):
    """One measurement of `kind` over the union of `segs`: error_ratio | downstream_error_ratio | slow_fraction | quantile |
    rate | retry_fraction | ds_slow_fraction | ds_quantile | queue_depth_max | handler_mean_s. Returns the measurement.m shape
    plus window_s. A measurement that cannot be made is MISSING, never zero."""
    if not segs or _dur(segs) <= 0:
        return measurement.m(None, 'MISSING', reason='empty interval')
    mt = _match(match)
    rs = 0
    if kind == 'error_ratio':
        syn, rs = _stitch(exports.get(HTTP), segs, mt)
        r = _min_n(measurement.error_ratio(syn, 0.0, 1.0), c['min_requests'])
    elif kind == 'downstream_error_ratio':
        syn, rs = _stitch(exports.get(DCALLS), segs, mt, relabel='outcome')
        r = _min_n(measurement.error_ratio(syn, 0.0, 1.0, ok=lambda o: o == 'ok'), c['min_requests'])
    elif kind == 'retry_fraction':
        syn, rs = _stitch(exports.get(DATT), segs, mt, relabel='attempt')
        r = _min_n(measurement.error_ratio(syn, 0.0, 1.0, ok=lambda o: o == 'first'), c['min_requests'])
    elif kind == 'quantile':
        syn, rs = _stitch(exports.get(HIST), segs, mt)
        r = measurement.histogram_quantile(syn, 0.0, 1.0, c['latency']['quantile'])
        r['quantile'] = c['latency']['quantile']
    elif kind == 'slow_fraction':
        thr = float(c['latency']['slow_threshold_s'])
        syn, rs = _stitch(exports.get(HIST), segs, mt)
        inf = below = None
        for s in syn['data']['result']:
            le, v = (s['metric'] or {}).get('le'), s['values'][-1][1]
            if le in ('+Inf', 'Inf'):
                inf = (inf or 0.0) + v
            elif le is not None and abs(float(le) - thr) < 1e-9:
                below = (below or 0.0) + v
        if not inf:
            r = measurement.m(None, 'MISSING', reason='no histogram observations in the interval')
        elif below is None:
            r = measurement.m(None, 'MISSING', reason='no histogram bucket at slow_threshold_s %g' % thr)
        else:
            n, k = int(round(inf)), int(round(inf - below))
            r = _min_n(measurement.m(k / n if n else None, n=n, ci=measurement.wilson(k, n), k=k, threshold_s=thr),
                       c['min_requests'])
    elif kind == 'ds_slow_fraction':
        r, rs = _slow_fraction(exports, DSHIST, segs, mt, float(thr), c['min_requests'])
    elif kind == 'ds_quantile':
        syn, rs = _stitch(exports.get(DSHIST), segs, mt)
        r = measurement.histogram_quantile(syn, 0.0, 1.0, 0.95)
        r['quantile'] = 0.95
    elif kind == 'queue_depth_max':
        r = _gauge_max(exports.get(QDEPTH), segs, mt)
    elif kind == 'handler_mean_s':
        ssum, rs = _stitch(exports.get(QCSUM), segs, mt)
        scnt, _ = _stitch(exports.get(QCCNT), segs, mt)
        tot_s = sum(x['values'][-1][1] for x in ssum['data']['result'])
        tot_n = sum(x['values'][-1][1] for x in scnt['data']['result'])
        r = measurement.m(tot_s / tot_n, n=int(round(tot_n)), unit='seconds') if scnt['data']['result'] and tot_n > 0 else \
            measurement.m(None, 'MISSING', reason='no consumed record in the interval')
    elif kind == 'rate':
        syn, rs = _stitch(exports.get(HTTP), segs, mt)
        tot = sum(s['values'][-1][1] for s in syn['data']['result'])
        r = measurement.m(tot / _dur(segs), n=int(round(tot)), unit='per_second') if syn['data']['result'] else \
            measurement.m(None, 'MISSING', reason='no counter in the interval')
    else:
        return measurement.m(None, 'INVALID', reason='unknown measurement kind %r' % kind)
    r['window_s'] = _dur(segs)
    r['counter_resets'] = rs
    return r


def ci_disjoint(x, y):
    """None unless both are MEASURED with a CI. Otherwise {'disjoint', 'direction' (x ABOVE/BELOW y), 'delta' = x - y}.
    A difference counts only when the Wilson 95% intervals do not overlap."""
    if not x or not y or x.get('status') != 'MEASURED' or y.get('status') != 'MEASURED' or not x.get('ci95') or not y.get('ci95'):
        return None
    (xl, xh), (yl, yh) = x['ci95'], y['ci95']
    above, below = xl > yh, xh < yl
    return {'disjoint': above or below, 'direction': 'ABOVE' if above else 'BELOW' if below else 'OVERLAPPING',
            'delta': x['value'] - y['value'], 'x_ci95': x['ci95'], 'y_ci95': y['ci95']}


def _band(kind, exports, baseline_windows, match, c, measure_fn=None):
    fn = measure_fn or measure
    pts = []
    for a, b in baseline_windows:
        pts += measurement.windowed(exports, a, b, c['step_s'], lambda e, x, y: fn(kind, e, [(x, y)], match, c))
    band, base = measurement.baseline_band(pts, k=c['band_k'], floor=0.0)
    return band, base


def _queue_member(sid, mb, exports, bw, wins, c):
    """queue_backlog manifestation in the registered R4 / Q01 form: growth = max(depth over the effect interval, from applied +
    effect_offset_s) - max(depth over the baseline) >= the pre-registered min_growth. A gauge has no Wilson CI, so the CI rule does
    not apply; the windowed baseline band (max depth per step) is reported. No sample in either interval is MISSING, never 0.
    The consumer handler time (queue_consume_duration_seconds sum/count, the R1 form) is reported beside it, never decides."""
    G = float(mb['cfg']['min_growth'])
    off = float(mb['cfg'].get('effect_offset_s', 15.0))
    a, b = mb['effect_interval']
    eff_iv = [a + off, b] if b > a + off else [a, b]
    band, base = _band('queue_depth_max', exports, bw, mb['match'], c)
    agg = measure('queue_depth_max', exports, bw, mb['match'], c)
    eff = measure('queue_depth_max', exports, [eff_iv], mb['match'], c)
    mm = {'fault_id': mb['fault_id'], 'family': mb['family'], 'target_service': mb['target_service'], 'target_slot': mb['target_slot'],
          'signal': 'queue_backlog', 'measure': 'queue_depth_max', 'match': _jsonable_match(mb['match']), 'effect_interval': eff_iv,
          'baseline_band': base, 'baseline': agg, 'effect': eff, 'criterion': {'metric': 'slot_queue_depth_growth', 'op': '>=', 'value': G},
          'by_window': {w: measure('queue_depth_max', exports, segs, mb['match'], c) for w, segs in wins.items()},
          'handler_mean_s': {'baseline': measure('handler_mean_s', exports, bw, mb['match'], c),
                             'effect': measure('handler_mean_s', exports, [eff_iv], mb['match'], c)}}
    if eff['status'] != 'MEASURED' or agg['status'] != 'MEASURED':
        bad = eff if eff['status'] != 'MEASURED' else agg
        mm['status'], mm['reason'] = bad['status'], '%s: %s' % ('effect' if bad is eff else 'baseline', bad.get('reason'))
        return mm
    growth = eff['value'] - agg['value']
    mm['growth'] = growth
    mm['status'] = 'MANIFESTED' if growth >= G else 'NOT_MANIFESTED'
    mm['reason'] = 'queue depth growth %g (max %g over the effect interval - max %g over the baseline) against >= %g' % (
        growth, eff['value'], agg['value'], G)
    return mm


def _contract(contract):
    why = []
    if not isinstance(contract, dict):
        return None, ['contract is not an object']
    c = json.loads(json.dumps(DEFAULTS))
    for k, v in contract.items():
        if isinstance(v, dict) and isinstance(c.get(k), dict):
            c[k].update(v)
        else:
            c[k] = v
    if not contract.get('id'):
        why.append('contract.id is required')
    tol = (contract.get('timing') or {}).get('tolerance_s')
    if not isinstance(tol, (int, float)) or isinstance(tol, bool) or tol < 0:
        why.append('contract.timing.tolerance_s (>= 0) is required: timing is judged within a declared tolerance only')
    if not isinstance((contract.get('remediation') or {}).get('mode'), bool):
        why.append('contract.remediation.mode (FACTORY_AUTO_REMEDIATION true|false) is required')
    c.setdefault('members', {})
    return c, why


def _segments(intervals, order):
    """N-member elementary segments: 'alone:<sid>' where exactly that member is active, 'overlap' where >= 2 are."""
    pts = sorted({v for sid in order for v in intervals[sid]})
    lab = dict({'alone:' + sid: [] for sid in order}, overlap=[])
    for x, y in zip(pts, pts[1:]):
        mid = (x + y) / 2
        on = [sid for sid in order if intervals[sid][0] <= mid < intervals[sid][1]]
        if len(on) >= 2:
            lab['overlap'].append([x, y])
        elif len(on) == 1:
            lab['alone:' + on[0]].append([x, y])
    return lab


def _subtract(segs, cuts):
    """[[a, b]] minus the union of [[c, d]]; empty pieces dropped."""
    out = [list(x) for x in segs]
    for c0, d0 in cuts:
        nxt = []
        for a, b in out:
            if d0 <= a or c0 >= b:
                nxt.append([a, b])
                continue
            if a < c0:
                nxt.append([a, c0])
            if d0 < b:
                nxt.append([d0, b])
        out = nxt
    return [x for x in out if x[1] - x[0] > EPS]


def _timing(members, tl, c, order):
    """members: {sid: {'applied','cleared'}} (epoch). Returns (checks, failures)."""
    tol = float(c['timing']['tolerance_s'])
    chk, fails = [], []

    def add(cid, ok, detail, **kv):
        chk.append(dict({'check': cid, 'status': 'PASS' if ok else 'FAIL', 'detail': detail}, **kv))
        if not ok:
            fails.append('%s: %s' % (cid, detail))

    first = order[0]
    t0 = members[first]['applied']
    rel = tl.get('start_relations') or {}
    for sid in order:
        mb, st = members[sid], tl['start_s'][sid]
        dur = tl['step_end_s'][sid] - st
        r = rel.get(sid) or {}
        if 'after' in r:
            ref = members[r['after']['step']]
            exp = (ref['applied'] if r['after']['edge'] == 'start' else ref['cleared']) + float(r['after'].get('delay_s', 0))
            basis = 'after %s.%s + %ss (actual instant)' % (r['after']['step'], r['after']['edge'], r['after'].get('delay_s', 0))
        elif tl.get('onset_at') is not None:
            exp, basis = ts(tl['onset_at']) + st, 'onset_at + at_s'
        else:
            exp, basis = t0 + (st - tl['start_s'][first]), 'first member applied + spec offset'
        add('TIMING-START-' + sid, abs(mb['applied'] - exp) <= tol,
            'applied %.3f vs expected %.3f (%s): |d| %.3f s, tolerance %.3f s' % (mb['applied'], exp, basis, abs(mb['applied'] - exp), tol),
            observed=mb['applied'], expected=exp)
        pend = mb['applied'] + dur
        rule = (c['members'].get(sid) or {}).get('clear', c['timing'].get('clear', 'by_end'))
        ok = mb['applied'] < mb['cleared'] <= pend + tol and (rule != 'exact' or mb['cleared'] >= pend - tol)
        add('TIMING-CLEAR-' + sid, ok, 'cleared %.3f, applied %.3f, planned end %.3f (rule %s, duration %.0f s, tolerance %.3f s)'
            % (mb['cleared'], mb['applied'], pend, rule, dur, tol), observed=mb['cleared'], planned_end=pend, rule=rule)
    # Pairwise overlap checks (every pair), order and causal checks (consecutive pairs). Two members keep the bare check ids.
    n2 = len(order) == 2
    sfx = (lambda *ids: '') if n2 else (lambda *ids: '-' + '-'.join(ids))
    for i, a in enumerate(order):
        for b in order[i + 1:]:
            A, B = members[a], members[b]
            actual_ov = min(A['cleared'], B['cleared']) - max(A['applied'], B['applied'])
            planned_ov = any(set(p) == {a, b} for p in tl.get('overlaps') or [])
            if planned_ov:
                add('TIMING-OVERLAP' + sfx(a, b), actual_ov > 0, 'planned overlap; actual overlap %.3f s' % actual_ov,
                    actual_overlap_s=actual_ov)
            else:
                add('TIMING-NO-OVERLAP' + sfx(a, b), actual_ov <= tol, 'planned no overlap; actual overlap %.3f s (tolerance %.3f s)'
                    % (actual_ov, tol), actual_overlap_s=actual_ov)
    for a, b in zip(order, order[1:]):
        A, B = members[a], members[b]
        add('TIMING-ORDER' + sfx(a, b), A['applied'] <= B['applied'] + tol,
            'spec order %s then %s; applied %.3f, %.3f' % (a, b, A['applied'], B['applied']))
        if tl.get('relationship') == 'causal_chain':
            add('TIMING-CAUSAL' + sfx(a, b), A['applied'] < B['applied'] < A['cleared'],
                'causal_chain: effect %s must be applied strictly after cause %s (%.3f) and while it is active (cleared %.3f); got %.3f'
                % (b, a, A['applied'], A['cleared'], B['applied']))
    return chk, fails


def evaluate(export_by_metric, manifest_faults, spec_timeline, baseline_windows, contract, external_verdict=None):
    """Evaluate one N-member (N >= 2) compound episode.

    export_by_metric  {metric_name: Prometheus matrix export} (http_requests_total, http_request_duration_seconds_bucket,
                      downstream_calls_total, optionally downstream_attempts_total)
    manifest_faults   [{'step_id', 'fault_id', 'family'?, 'target': {'service'}, 'applied_at', 'cleared_at' (epoch or RFC 3339),
                        'remediation'?: arena FaultRemediation, 'recovery'?: executor RECOVERY phase record}]
    spec_timeline     spec.timeline(spec) + {'relationship': independent|causal_chain, 'start_relations'?: {sid: start},
                      'onset_at'?}  (see timeline_for)
    baseline_windows  [[a, b], ...] in-episode healthy windows (epoch)
    contract          odys.factory.v2.compound-contract.v1 (see DEFAULTS; required: id, timing.tolerance_s, remediation.mode)
    external_verdict  optional {'evaluator', 'outcome': PASS|REJECT|INCONCLUSIVE} of an independent evaluator (e.g. q01c)
    """
    exports = export_by_metric or {}
    inadm, invalid, notes = [], [], []
    c, why = _contract(contract)
    inadm += why
    rec = {'schema': SCHEMA, 'contract_id': (contract or {}).get('id') if isinstance(contract, dict) else None,
           'evaluator': 'ops/factory/v2/compound.py (offline; wired into no executor)'}
    tl = spec_timeline or {}
    relationship = tl.get('relationship')
    rec['relationship'] = relationship
    if relationship not in RELATIONSHIPS:
        inadm.append('spec_timeline.relationship must be one of %s, got %r' % (RELATIONSHIPS, relationship))
    order = list(tl.get('order') or [])
    mf = {}
    for f in manifest_faults or []:
        sid = f.get('step_id')
        if sid in mf:
            inadm.append('manifest names step %s twice' % sid)
        mf[sid] = f
    if len(order) < 2 or len(mf) != len(order):
        inadm.append('compound evaluation needs N >= 2 members with one manifest entry each: spec %d, manifest %d'
                     % (len(order), len(mf)))
    elif set(order) != set(mf):
        inadm.append('manifest steps %s differ from spec steps %s' % (sorted(map(str, mf)), sorted(order)))
    rec['members_order'] = order
    if inadm:
        return _finish(rec, inadm, invalid, notes, None)

    members = {}
    for sid in order:
        f = mf[sid]
        fam = f.get('family') or ACTUATOR_FAMILY.get(f.get('fault_id'))
        a, b = ts(f.get('applied_at')), ts(f.get('cleared_at'))
        if a is None:
            inadm.append('member %s (%s) was never applied (no applied_at): the experiment did not execute its spec' % (sid, f.get('fault_id')))
        if b is None:
            inadm.append('member %s (%s) has no cleared_at: removal is not proven' % (sid, f.get('fault_id')))
        svc = (f.get('target') or {}).get('service')
        mc = c['members'].get(sid) or {}
        sig = mc.get('signal') or DEFAULT_SIGNAL.get(fam)
        if sig not in SIGNALS:
            inadm.append('member %s (family %s): no declared signal (contract.members.%s.signal in %s)' % (sid, fam, sid, sorted(SIGNALS)))
        slot = (f.get('target') or {}).get('slot')
        match = mc.get('match') or ({'service': svc} if svc else None)
        if not mc.get('match') and sig in SLOT_LABEL:
            match = {'service': svc, SLOT_LABEL[sig]: slot} if svc and slot else None
            if not match:
                inadm.append('member %s: signal %s needs the target service and its %s (target.slot) or a contract match'
                             % (sid, sig, SLOT_LABEL[sig]))
        elif not match:
            inadm.append('member %s has no target service and no contract match' % sid)
        if sig == 'queue_backlog' and not isinstance(mc.get('min_growth'), (int, float)):
            inadm.append('member %s: queue_backlog needs the pre-registered growth criterion contract.members.%s.min_growth '
                         '(a gauge has no CI rule)' % (sid, sid))
        if sig == 'datastore_latency' and not isinstance(mc.get('slow_threshold_s'), (int, float)):
            inadm.append('member %s: datastore_latency needs contract.members.%s.slow_threshold_s (a datastore histogram bucket '
                         'bound below the injected latency)' % (sid, sid))
        if sig == 'downstream_error_ratio' and not mc.get('match'):
            inadm.append('member %s: downstream_error_ratio needs a pre-registered contract match (callers of the target)' % sid)
        members[sid] = {'fault_id': f.get('fault_id'), 'family': fam, 'target_service': svc, 'target_slot': slot, 'signal': sig,
                        'match': match, 'applied': a, 'cleared': b, 'cfg': mc}
    bw = [[ts(a), ts(b)] for a, b in (baseline_windows or [])]
    if not bw or any(b <= a for a, b in bw):
        inadm.append('baseline_windows must be non-empty [a, b] intervals with b > a')
    if inadm:
        return _finish(rec, inadm, invalid, notes, None)

    # Effect intervals: [applied, cleared], or [applied, applied + effect_window_s] when the contract pre-registers a member effect
    # window (e.g. DC-1's F01 member B_EFFECT = 60 s, whose cleared_at is the replacement Ready).
    for sid, mb in members.items():
        ew = (c['members'].get(sid) or {}).get('effect_window_s')
        mb['effect_interval'] = [mb['applied'], mb['applied'] + float(ew) if ew else mb['cleared']]
    for a, b in bw:
        for sid, mb in members.items():
            p, q = mb['effect_interval']
            if a < max(q, mb['cleared']) and p < b:
                inadm.append('baseline window [%.3f, %.3f] overlaps member %s [%.3f, %.3f]: the baseline is not healthy' % (a, b, sid, p, q))

    tchk, tfail = _timing(members, tl, c, order)
    rec['timing'] = {'tolerance_s': c['timing']['tolerance_s'], 'checks': tchk,
                     'status': 'FAIL' if tfail else 'PASS'}
    inadm += tfail
    sa = order[0]
    wins = _segments({sid: members[sid]['effect_interval'] for sid in order}, order)
    guard = float(tl.get('removal_guard_s') or 0.0)
    if guard > 0:
        # Removal guard band (compound_spec.windows; opt-in through the timeline so existing records are unchanged): another
        # member's removal transient (cleared, cleared + guard] is never this member's ALONE evidence.
        for sid in order:
            cuts = [[members[o]['cleared'], members[o]['cleared'] + guard] for o in order if o != sid]
            wins['alone:' + sid] = _subtract(wins['alone:' + sid], cuts)
    t_last = max(max(mb['cleared'], mb['effect_interval'][1]) for mb in members.values())
    rec_ends = [ts(((mf[s].get('recovery') or {}).get('end'))) for s in order]
    r_end = max([e for e in rec_ends if e is not None] + [t_last + float(c['recovery']['observe_s'])])
    span = [min(a for a, _ in bw), r_end]
    rec['windows'] = dict({k: v for k, v in wins.items()}, baseline=bw, recovery=[[t_last, r_end]], span=span)

    # Telemetry validity.
    uses_dcalls = any(mb['signal'] == 'downstream_error_ratio' for mb in members.values()) or relationship == 'causal_chain'
    required = [HTTP, HIST] + ([DCALLS] if uses_dcalls else []) + \
        sorted({SIGNALS[mb['signal']] for mb in members.values() if mb['signal'] in SLOT_LABEL})
    tel = {}
    gap_tol = c['max_gap_factor'] * c['scrape_interval_s']
    for name in required:
        ex = exports.get(name)
        ss = measurement.series(ex)
        if not ss:
            tel[name] = {'status': 'MISSING', 'reason': 'metric %s absent from the export' % name}
            invalid.append('TELEMETRY %s: absent from the export' % name)
            continue
        fr = measurement.freshness(ex, span[1], c['scrape_interval_s'], c['max_gap_factor'])
        tss = [float(t) for s in ss for t, _ in s.get('values') or []]
        cov = [min(tss), max(tss)]
        st = fr['status']
        why_t = fr.get('reason')
        if st == 'MEASURED' and (cov[0] > span[0] + gap_tol or cov[1] < span[1] - gap_tol):
            st, why_t = 'INVALID', 'export covers [%.0f, %.0f], judged span [%.0f, %.0f]' % (cov[0], cov[1], span[0], span[1])
        tel[name] = {'status': 'VALID' if st == 'MEASURED' else st, 'max_gap_s': fr.get('max_gap_s'), 'coverage': cov,
                     'reason': why_t}
        if st != 'MEASURED':
            invalid.append('TELEMETRY %s: %s' % (name, why_t))
    rec['telemetry'] = {'required': required, 'scrape_interval_s': c['scrape_interval_s'], 'max_gap_factor': c['max_gap_factor'],
                        'metrics': tel}

    # Per-member manifestation on its own target/signal.
    kind_of = {'error_ratio': 'error_ratio', 'latency': 'slow_fraction', 'downstream_error_ratio': 'downstream_error_ratio',
               'datastore_latency': 'ds_slow_fraction', 'queue_backlog': 'queue_depth_max'}
    man = {}
    for sid in order:
        mb = members[sid]
        k = kind_of[mb['signal']]
        if mb['signal'] == 'queue_backlog':
            man[sid] = _queue_member(sid, mb, exports, bw, wins, c)
            if man[sid]['status'] in ('MISSING', 'INVALID'):
                invalid.append('MANIFESTATION %s: %s %s' % (sid, man[sid]['status'], man[sid]['reason']))
            continue
        if mb['signal'] == 'datastore_latency':
            thr = float(mb['cfg']['slow_threshold_s'])
            measure_ = lambda kk, e, segs, mt, cc, _t=thr: measure(kk, e, segs, mt, cc, thr=_t)
        else:
            measure_ = measure
        band, base = _band(k, exports, bw, mb['match'], c, measure_)
        agg = measure_(k, exports, bw, mb['match'], c)
        eff = measure_(k, exports, [mb['effect_interval']], mb['match'], c)
        sub = {w: measure_(k, exports, segs, mb['match'], c) for w, segs in wins.items()}
        mm = {'fault_id': mb['fault_id'], 'family': mb['family'], 'target_service': mb['target_service'], 'signal': mb['signal'],
              'measure': k, 'match': _jsonable_match(mb['match']), 'effect_interval': mb['effect_interval'],
              'baseline_band': base, 'baseline': agg, 'effect': eff, 'by_window': sub}
        if mb['signal'] == 'latency':
            mm['effect_quantile'] = measure('quantile', exports, [mb['effect_interval']], mb['match'], c)
            mm['baseline_quantile'] = measure('quantile', exports, bw, mb['match'], c)
        p95_crit = None
        if mb['signal'] == 'datastore_latency':
            # The registered Q01 criterion slot_datastore_p95_delta_s, when pre-registered (min_p95_delta_s), must also hold.
            mm['effect_quantile'] = measure('ds_quantile', exports, [mb['effect_interval']], mb['match'], c)
            mm['baseline_quantile'] = measure('ds_quantile', exports, bw, mb['match'], c)
            p95_crit = mb['cfg'].get('min_p95_delta_s')
        if band is None:
            mm['status'], mm['reason'] = 'MISSING', 'baseline band: %s' % base.get('reason')
        elif eff['status'] != 'MEASURED' or agg['status'] != 'MEASURED':
            bad = eff if eff['status'] != 'MEASURED' else agg
            mm['status'], mm['reason'] = bad['status'], '%s: %s' % ('effect' if bad is eff else 'baseline', bad.get('reason'))
        else:
            cmp_ = ci_disjoint(eff, agg)
            above_band = eff['value'] > band[1]
            min_delta = (c['members'].get(sid) or {}).get('min_delta')
            delta_ok = min_delta is None or eff['value'] - agg['value'] >= float(min_delta)
            if p95_crit is not None:
                eq, bq = mm['effect_quantile'], mm['baseline_quantile']
                if eq['status'] != 'MEASURED' or bq['status'] != 'MEASURED':  # a +Inf-bucket effect quantile is a lower bound: conservative
                    mm['p95_delta'] = measurement.m(None, 'MISSING', reason='datastore p95: %s' % (eq.get('reason') or bq.get('reason')))
                    delta_ok = None
                else:
                    mm['p95_delta'] = measurement.m(eq['value'] - bq['value'], criterion=float(p95_crit))
                    delta_ok = delta_ok and eq['value'] - bq['value'] >= float(p95_crit)
            if cmp_ is None or delta_ok is None:
                mm['status'], mm['reason'] = 'MISSING', 'no CI comparison or p95 delta could be made'
                man[sid] = mm
                invalid.append('MANIFESTATION %s: MISSING %s' % (sid, mm['reason']))
                continue
            ok = above_band and cmp_['disjoint'] and cmp_['direction'] == 'ABOVE' and delta_ok
            mm['vs_baseline'] = cmp_
            mm['status'] = 'MANIFESTED' if ok else 'NOT_MANIFESTED'
            mm['reason'] = ('%s %.6f over %s vs baseline band hi %.6f (above band: %s), CI %s vs baseline CI %s (%s)%s'
                            % (k, eff['value'], mb['target_service'] or 'match', band[1], above_band, eff['ci95'], agg['ci95'],
                               cmp_['direction'], '' if min_delta is None else ', min_delta %s met: %s' % (min_delta, delta_ok)))
        man[sid] = mm
        if mm['status'] in ('MISSING', 'INVALID'):
            invalid.append('MANIFESTATION %s: %s %s' % (sid, mm['status'], mm['reason']))
    rec['members'] = man

    # Combined effect and interaction.
    scopes = {'system': c.get('system_match') or {}}
    if c.get('front_door_match'):
        scopes['front_door'] = c['front_door_match']
    comb, inter_hits = {}, []
    alone = [w for w in wins if w.startswith('alone:') and wins[w]]
    for scope, match in scopes.items():
        for k in ('error_ratio', 'slow_fraction'):
            name = '%s.%s' % (scope, k)
            base = measure(k, exports, bw, match, c)
            ov = measure(k, exports, wins['overlap'], match, c)
            al = {w[6:]: measure(k, exports, wins[w], match, c) for w in alone}
            d = {'baseline': base, 'overlap': ov, 'alone': al, 'overlap_vs_baseline': ci_disjoint(ov, base),
                 'overlap_vs_alone': {s: ci_disjoint(ov, x) for s, x in al.items()}}
            measured_alone = {s: x for s, x in al.items() if x['status'] == 'MEASURED'}
            if measured_alone:
                big = max(measured_alone, key=lambda s: measured_alone[s]['value'])
                d['larger_alone'] = big
                d['interaction'] = ci_disjoint(ov, measured_alone[big])
                add_ok = relationship == 'causal_chain'   # a cascade is proven by its propagation edges (required below)
                if base['status'] == 'MEASURED' and ov['status'] == 'MEASURED' and len(measured_alone) == len(order):
                    d['additive_reference'] = base['value'] + sum(x['value'] - base['value'] for x in measured_alone.values())
                    # Integration-lead decision (ledger 2026-11-03): an interaction must also depart from the ADDITIVE expectation
                    # a1 + a2 - base, beyond the combined 95% uncertainty (normal approximation from the Wilson half-widths), so two
                    # independent effects that simply add are never reported as interacting.
                    def _sd(x):
                        ci = x.get('ci95')
                        return ((ci[1] - ci[0]) / (2 * 1.959963984540054)) if ci else None
                    sds = [_sd(x) for x in list(measured_alone.values()) + [base, ov]]
                    if all(s is not None for s in sds):
                        sd_add = math.sqrt(sum(s * s for s in sds[:3]))
                        z = (ov['value'] - d['additive_reference']) / math.sqrt(sd_add ** 2 + sds[3] ** 2) if (sd_add or sds[3]) else 0.0
                        d['additive_test'] = {'z': z, 'departs': abs(z) > 1.959963984540054,
                                              'type': 'SUPERADDITIVE' if z > 0 else 'SUBADDITIVE'}
                        add_ok = add_ok or abs(z) > 1.959963984540054
                    else:
                        d['additive_test'] = {'z': None, 'departs': False, 'reason': 'no CI to test additivity'}
                if d['interaction'] and d['interaction']['disjoint'] and add_ok:
                    inter_hits.append('%s: OVERLAP %.6f %s larger ALONE (%s) %.6f, CIs %s vs %s disjoint'
                                      % (name, ov['value'], d['interaction']['direction'], big, measured_alone[big]['value'],
                                         ov['ci95'], measured_alone[big]['ci95']))
            else:
                d['larger_alone'] = None
                d['interaction'] = None
                d['interaction_reason'] = ('NOT_SEPARABLE: no member-ALONE interval' if not alone
                                           else 'no MEASURED member-ALONE interval')
            if ov['status'] != 'MEASURED':
                invalid.append('COMBINED %s OVERLAP %s: %s' % (name, ov['status'], ov.get('reason')))
            comb[name] = d
        comb['%s.latency_quantile' % scope] = {
            'note': 'reported only (no CI; never decides)', 'baseline': measure('quantile', exports, bw, match, c),
            'overlap': measure('quantile', exports, wins['overlap'], match, c),
            'alone': {w[6:]: measure('quantile', exports, wins[w], match, c) for w in alone}}
        comb['%s.request_rate' % scope] = {'baseline': measure('rate', exports, bw, match, c),
                                           'overlap': measure('rate', exports, wins['overlap'], match, c)}
    rec['combined'] = comb

    # Propagation (causal_chain).
    prop = {'claimed': relationship == 'causal_chain', 'edges': []}
    prop_hits = []
    if relationship == 'causal_chain':
        edges = (c.get('propagation') or {}).get('edges') or []
        if not edges:
            inadm.append('causal_chain claims a cascade: contract.propagation.edges (pre-registered callee->caller call slots) required')
        for e in edges:
            base = measure('downstream_error_ratio', exports, bw, e['match'], c)
            ov = measure('downstream_error_ratio', exports, wins['overlap'], e['match'], c)
            ca = e.get('cause') if e.get('cause') in members else sa   # N-member chains name the edge's cause
            cause = measure('downstream_error_ratio', exports, wins['alone:' + ca], e['match'], c) if wins['alone:' + ca] else None
            cmp_ = ci_disjoint(ov, base)
            ed = {'name': e.get('name'), 'match': _jsonable_match(e['match']), 'baseline': base, 'overlap': ov, 'cause_alone': cause,
                  'overlap_vs_baseline': cmp_, 'overlap_vs_cause_alone': ci_disjoint(ov, cause) if cause else None}
            if exports.get(DATT) and measurement.series(exports[DATT]):
                ed['retry_fraction'] = {'baseline': measure('retry_fraction', exports, bw, e['match'], c),
                                        'overlap': measure('retry_fraction', exports, wins['overlap'], e['match'], c)}
            ed['observed'] = bool(cmp_ and cmp_['disjoint'] and cmp_['direction'] == 'ABOVE')
            if ov['status'] != 'MEASURED' or base['status'] != 'MEASURED':
                bad = ov if ov['status'] != 'MEASURED' else base
                invalid.append('PROPAGATION %s: %s %s' % (e.get('name'), bad['status'], bad.get('reason')))
            elif ed['observed']:
                prop_hits.append('%s: OVERLAP failed-call ratio %.6f CI %s above baseline CI %s'
                                 % (e.get('name'), ov['value'], ov['ci95'], base['ci95']))
            prop['edges'].append(ed)
    prop['observed'] = bool(prop_hits) if relationship == 'causal_chain' else None
    rec['propagation'] = prop
    rec['interaction'] = {'rule': 'OVERLAP vs the larger member-ALONE value per CI signal AND vs the additive expectation (|z| > 1.96); counts only if Wilson 95% CIs are '
                                  'disjoint' + ('; causal_chain also needs >= 1 propagation edge above baseline' if relationship == 'causal_chain' else ''),
                          'signals_with_interaction': inter_hits, 'propagation_observed': prop_hits}

    # Remediation capture.
    mode = c['remediation']['mode']
    rem = {'factory_auto_remediation': mode, 'members': {}}
    for sid in order:
        r = mf[sid].get('remediation')
        d = (r or {}).get('decision') or {}
        executed = bool(r) and (bool(d.get('execute')) or bool(r.get('record')) or r.get('outcome') in ('SUCCEEDED', 'FAILED'))
        rem['members'][sid] = {'captured': r is not None, 'action': d.get('action'), 'execute': d.get('execute'),
                               'reason': d.get('reason'), 'outcome': (r or {}).get('outcome'),
                               'events': [e.get('name') for e in (r or {}).get('events') or []]}
        if mode and r is None:
            inadm.append('REMEDIATION %s: FACTORY_AUTO_REMEDIATION=true but no remediation record was captured' % sid)
        if not mode and executed:
            inadm.append('REMEDIATION %s: FACTORY_AUTO_REMEDIATION=false (Brain-validation mode) but a remediation action was executed' % sid)
    rec['remediation'] = rem

    # Recovery capture.
    smatch = scopes['system']
    band, base = _band('error_ratio', exports, bw, smatch, c)
    rcv = {'window': [t_last, r_end], 'baseline_band': base,
           'executor': {sid: {k: (mf[sid].get('recovery') or {}).get(k) for k in ('criterion', 'stop_reason', 'start', 'end')}
                        for sid in order}}
    if band is None:
        rcv['system_error_ratio'] = measurement.m(None, 'MISSING', reason='baseline band: %s' % base.get('reason'))
    else:
        pts = measurement.windowed(exports, t_last, r_end, c['step_s'], lambda e, x, y: measure('error_ratio', e, [(x, y)], smatch, c))
        rcv['system_error_ratio'] = measurement.recovery_time(pts, t_last, band, consecutive=int(c['recovery']['consecutive']))
    rt = rcv['system_error_ratio']
    if rt['status'] != 'MEASURED':
        invalid.append('RECOVERY: %s %s' % (rt['status'], rt.get('reason')))
    elif rt.get('recovered') is False:
        notes.append('RECOVERY: system error ratio not back in the baseline band inside [%.0f, %.0f] (recorded, not a class)' % (t_last, r_end))
    rcv['captured'] = rt['status'] == 'MEASURED'
    if c['recovery'].get('members'):
        # Joint recovery (compound_spec.joint_recovery; opt-in so existing records are unchanged): every member's own-target
        # signal back inside its own baseline band after the last member clears; MISSING is recorded, never recovered.
        rcv['members'] = {}
        for sid in order:
            mb, k = members[sid], kind_of[members[sid]['signal']]
            thr = mb['cfg'].get('slow_threshold_s')
            fn = (lambda kk, e, segs, mt, cc, _t=thr: measure(kk, e, segs, mt, cc, thr=_t)) if mb['signal'] == 'datastore_latency' else measure
            mband, mbase = _band(k, exports, bw, mb['match'], c, fn)
            if mband is None:
                mr = measurement.m(None, 'MISSING', reason='baseline band: %s' % mbase.get('reason'))
            else:
                pts = measurement.windowed(exports, t_last, r_end, c['step_s'], lambda e, x, y, _k=k, _m=mb['match'], _f=fn: _f(_k, e, [(x, y)], _m, c))
                mr = measurement.recovery_time(pts, t_last, mband, consecutive=int(c['recovery']['consecutive']))
            rcv['members'][sid] = dict(mr, measure=k, baseline_band=mbase)
            if mr['status'] != 'MEASURED':
                invalid.append('RECOVERY %s: %s %s' % (sid, mr['status'], mr.get('reason')))
        rcv['joint_recovered'] = (rt.get('recovered') is not False and rt['status'] == 'MEASURED' and
                                  all(x['status'] == 'MEASURED' and x.get('recovered') is not False for x in rcv['members'].values()))
    rec['recovery'] = rcv

    if external_verdict:
        rec['external_verdict'] = external_verdict
        o = external_verdict.get('outcome')
        if o == 'REJECT':
            inadm.append('EXTERNAL %s: REJECT' % external_verdict.get('evaluator'))
        elif o != 'PASS':
            invalid.append('EXTERNAL %s: %s' % (external_verdict.get('evaluator'), o))
    return _finish(rec, inadm, invalid, notes, (man, inter_hits, prop_hits, relationship))


def _finish(rec, inadm, invalid, notes, state):
    reasons = ['INADMISSIBLE: ' + r for r in inadm] + ['INVALID_TELEMETRY: ' + r for r in invalid]
    only = None
    if len(rec.get('members_order') or []) > 2:
        rec['manifested'] = None
    if inadm:
        cls = 'INADMISSIBLE'
    elif invalid:
        cls = 'INVALID_TELEMETRY'
    else:
        man, inter_hits, prop_hits, relationship = state
        yes = [s for s in rec['members_order'] if man[s]['status'] == 'MANIFESTED']
        no = [s for s in rec['members_order'] if s not in yes]
        if len(rec['members_order']) > 2:
            rec['manifested'] = yes
        reasons += ['MANIFESTATION %s: %s (%s)' % (s, man[s]['status'], man[s]['reason']) for s in rec['members_order']]
        if not yes:
            cls = 'INADMISSIBLE'
            reasons.append('INADMISSIBLE: no member manifested on its own target: the compound was not realized')
        elif no and len(yes) == 1:
            cls, only = 'ONLY_ONE_MANIFESTED', yes[0]
            reasons.append('ONLY_ONE_MANIFESTED: %s (%s) manifested; %s did not' % (yes[0], man[yes[0]]['fault_id'], ', '.join(no)))
        elif no:   # N >= 3 only
            cls = 'PARTIALLY_MANIFESTED'
            reasons.append('PARTIALLY_MANIFESTED: %s manifested; %s did not' % (', '.join(yes), ', '.join(no)))
        else:
            need_prop = relationship == 'causal_chain'
            reasons += ['INTERACTION ' + h for h in inter_hits] + ['PROPAGATION ' + h for h in prop_hits]
            if inter_hits and (prop_hits or not need_prop):
                cls = 'BOTH_INJECTED_INTERACTING'
            else:
                cls = 'BOTH_INJECTED_NO_MEASURABLE_INTERACTION'
                if not inter_hits:
                    reasons.append('NO_MEASURABLE_INTERACTION: no CI signal has OVERLAP disjoint from the larger member-ALONE value')
                if need_prop and not prop_hits:
                    reasons.append('NO_MEASURABLE_INTERACTION: claimed causal_chain propagation not observed on any pre-registered edge')
    reasons += ['NOTE: ' + n for n in notes]
    rec['classification'] = cls
    rec['only_manifested'] = only
    rec['reasons'] = reasons
    claimed = rec.get('relationship') == 'causal_chain'
    m = rec.get('members') or {}
    rec['proofs'] = {
        'every_fault_manifested': bool(m) and all(x['status'] == 'MANIFESTED' for x in m.values()),
        'timing_correct': (rec.get('timing') or {}).get('status') == 'PASS',
        'combined_effect_measurable': bool(rec.get('combined')) and all(
            v['overlap']['status'] == 'MEASURED' for k, v in rec['combined'].items() if k.endswith(('error_ratio', 'slow_fraction'))),
        'interaction_observed_where_claimed': (bool((rec.get('propagation') or {}).get('observed')) and
                                               cls == 'BOTH_INJECTED_INTERACTING') if claimed else None,
        'remediation_and_recovery_captured': bool(rec.get('remediation')) and not any(r.startswith('REMEDIATION') for r in inadm)
        and bool((rec.get('recovery') or {}).get('captured')),
    }
    ok = cls in CLASSES[:2] and all(v is not False for v in rec['proofs'].values())
    rec['evaluator_acceptance'] = {'status': 'ACCEPTED' if ok else 'NOT_ACCEPTED',
                                   'external': (rec.get('external_verdict') or {}).get('outcome')}
    rec['proofs']['evaluator_acceptance'] = ok
    return common.stamp(rec)


def timeline_for(spec, onset_at=None):
    """spec_timeline input from a V2 experiment spec: the resolved timeline plus relationship and the raw start relations."""
    from . import spec as specmod
    tl = specmod.timeline(spec)
    tl['relationship'] = spec.get('relationship')
    tl['start_relations'] = {s['step_id']: s['start'] for s in spec['steps']}
    if onset_at is not None:
        tl['onset_at'] = onset_at
    return tl


# ---- Sealed-stage adapter (read-only) ------------------------------------------------------------------------------------------

DC1 = {'members': ('F-SERVICE-LATENCY', 'F-POD-CRASH'), 'a_offset_s': 120.0, 'ttl_s': 240.0, 'b_effect_s': 60.0}


def dc1_timeline():
    """DC-1 (arena/internal/dc1): A at +2m, B at +4m (i.e. A.start + 120 s), each TTL 4m; causal_chain."""
    return {'kind': 'overlapping', 'order': ['a', 'b'], 'start_s': {'a': 0.0, 'b': DC1['a_offset_s']},
            'step_end_s': {'a': DC1['ttl_s'], 'b': DC1['a_offset_s'] + DC1['ttl_s']}, 'end_s': DC1['a_offset_s'] + DC1['ttl_s'],
            'overlaps': [('a', 'b')], 'relationship': 'causal_chain',
            'start_relations': {'a': {'at_s': 0}, 'b': {'after': {'step': 'a', 'edge': 'start', 'delay_s': DC1['a_offset_s']}}}}


def dc1_contract(proof, contract_id='dc1-v2-compound-candidate', tolerance_s=2.0, mode=False):
    """Candidate (unsigned) DC-1 contract from a sealed compound_proof {caller_x, callee_y, edge_slots, x_callers}.
    B's manifestation is read on X's calls to Y (the F01 caller observer, as q01c); its effect window is B_EFFECT = 60 s."""
    edge = {'service': proof['caller_x'], 'call_slot': list(proof['edge_slots'])}
    edges = [{'name': '%s->%s' % (proof['caller_x'], proof['callee_y']), 'match': edge}]
    for xc in proof.get('x_callers') or []:
        edges.append({'name': '%s.%s->%s' % (xc['service'], xc['slot'], proof['caller_x']),
                      'match': {'service': xc['service'], 'call_slot': xc['slot']}})
    c = {'schema': CONTRACT_SCHEMA, 'id': contract_id, 'status': 'CANDIDATE_UNSIGNED',
         'timing': {'tolerance_s': tolerance_s, 'clear': 'by_end'},
         'members': {'a': {'signal': 'latency'},
                     'b': {'signal': 'downstream_error_ratio', 'match': edge, 'effect_window_s': DC1['b_effect_s']}},
         'propagation': {'edges': edges}, 'remediation': {'mode': mode}}
    if proof.get('entry_services'):
        c['front_door_match'] = {'service': list(proof['entry_services'])}
    return c


def load_stage(stage_dir):
    """Read a sealed episode stage (episodes/P<seq>, q01c INTERFACE.md section 3): dataset manifest, journals, prometheus-export.
    Read-only. Returns (exports, manifest, journals)."""
    mans = sorted(glob.glob(os.path.join(stage_dir, 'run', 'dataset', '*.json')))
    if len(mans) != 1:
        raise ValueError('expected exactly one dataset manifest under %s/run/dataset, found %d' % (stage_dir, len(mans)))
    with open(mans[0]) as f:
        man = json.load(f)
    jdir = os.path.join(stage_dir, 'run', 'journal', str(man.get('episode_id')))
    journals = {}
    for p in sorted(glob.glob(os.path.join(jdir, '*.json'))):
        with open(p) as f:
            j = json.load(f)
        journals[j.get('fault_id')] = j
    exports = {}
    for name in (HTTP, HIST, DCALLS, DATT, DSHIST, QDEPTH, QCSUM, QCCNT):
        p = os.path.join(stage_dir, 'prometheus-export', name + '.json')
        if os.path.exists(p):
            with open(p) as f:
                exports[name] = json.load(f)
    return exports, man, journals


def evaluate_stage(stage_dir, contract, targets, spec_timeline=None, remediation=None, external_verdict=None):
    """Evaluate a sealed two-fault stage (DC-1 / E4 by default). targets = {fault_id: service} (from the ledgered roots: the
    stage does not carry them). remediation = {fault_id: FaultRemediation} if the run recorded one (else read from the manifest
    fault entry's 'remediation' key when present). Applied/removed instants come from the manifest, cross-checked with journals."""
    exports, man, journals = load_stage(stage_dir)
    ph = man.get('phases') or {}
    tl = spec_timeline or dc1_timeline()
    faults = ph.get('faults') or []
    mfs = []
    for sid, f in zip(tl['order'], faults):
        j = journals.get(f.get('fault_id')) or {}
        tg = (targets or {}).get(f.get('fault_id'))
        tgt = dict(tg) if isinstance(tg, dict) else {'service': tg}   # {fault_id: service} or {fault_id: {'service', 'slot'}}
        mfs.append({'step_id': sid, 'fault_id': f.get('fault_id'), 'target': tgt,
                    'applied_at': f.get('applied_at') or j.get('applied_at'), 'cleared_at': f.get('cleared_at') or j.get('removed_at'),
                    'recovery': f.get('recovery'),
                    'remediation': (remediation or {}).get(f.get('fault_id'), f.get('remediation'))})
    bl = ph.get('baseline') or {}
    rec = evaluate(exports, mfs, tl, [[bl.get('start'), bl.get('end')]] if bl else [], contract, external_verdict)
    rec = {k: v for k, v in rec.items() if k != 'content_sha256'}
    skew = {}
    for f in faults:
        j = journals.get(f.get('fault_id'))
        a, b = ts((j or {}).get('applied_at')), ts(f.get('applied_at'))
        skew[f.get('fault_id')] = abs(a - b) if a is not None and b is not None else None
    rec['source'] = {'stage_dir': stage_dir, 'episode_id': man.get('episode_id'), 'scenario_shape': man.get('scenario_shape'),
                     'scenario_version': man.get('scenario_version'), 'archive_sha256': man.get('archive_sha256'),
                     'journal_applied_skew_s': skew}
    return common.stamp(rec)


# ---- Per-member contract section (I4 members + check skeletons) from per-member I2 records ------------------------------------

# >>> HOOK (Workstream A's compiler; NOT on factory-v2-gen). A's acceptance compiler (gen-a acceptance.py / contract_builder
# build_v2) turns the member check skeletons below into I4 acceptance.checks (criterion, H0/H1, alpha_allocated across ALL members,
# n_required, n_effective_rule, histogram_resolution, disposition_rules). Nothing here imports gen-a code. Until A merges, callers
# pass compile_fn (tests pass a stub); with neither, the section is NEEDS_COMPILER and carries no checks (fail-closed: no invented
# criterion, alpha or n). Signature: compile_fn(skeletons, context) -> [I4 check dict].
A_COMPILER = None

# COMPILED only by A's (non-stub) compiler (governing_ready); any other compile_fn gives STUB_COMPILED, never governing
# (delta review MINOR-B).
MEMBER_SECTION_STATUSES = ('COMPILED', 'STUB_COMPILED', 'NEEDS_COMPILER', 'REFUSED')
COMPOUND_ONLY = ('compound_overlap_error_ratio_excess', 'compound_overlap_slow_fraction_excess', 'compound_propagation_edge_error_ratio',
                 'compound_member_attribution')


def member_contract_section(spec, requirements, timing=None, world=None, derivation_inputs=None, measurement=None, compile_fn=None,
                            plan_rec=None):
    """The per-member part of a compound I4 experiment-contract.v2, from the I7 spec and each member's I2 fault-requirements.v1
    record ({sha256: record}, the members' fault_requirements refs):

      members      {compound_spec: ref(spec), by_step {sid: {family, actuator, target, fault_requirements, derivation_input,
                   planning {signal, separation, contaminated_by, judged_window_s, removal_guard_s, effect_window_s, measures}}}}:
                   planning freezes compound_spec's attribution (the q01c v2 evaluator reads separation / contaminated_by /
                   removal_guard_s from it).
      skeletons    one per I2 measure (role effect | recovery): {id '<sid>.<measure id>', member, role, metric, direction, window,
                   definition, params}: what A's compiler turns into checks.
      checks       compile_fn(skeletons, context) (A's compiler; HOOK above), each verified here: it names a member and a metric that
                   member's skeletons (or an I10 compound_only metric) carry, and alpha_allocated.m counts its holm_family across ALL
                   members (Bonferroni design_alpha = family_alpha / m).
      compiler     {id, hook A_COMPILER | compile_fn, stub, governing_ready}: which compiler produced the checks; only A's
                   (non-stub) compiler makes a section governing_ready; only a governing_ready section is COMPILED (governing
                   True), any other compiler gives STUB_COMPILED (governing False).
      compound_contract_members  compound.evaluate's contract.members block (signal, I7 1.2 signal parameters, effect_window_s,
                   clear) so the offline evaluator runs on the same declaration.
      causes       {class, constraint, detail}: missing / refused / mismatched I2, an attribution metric that is none of the member's
                   effect measures, a missing derivation input, an I1 world-measurement without the member's series, a check that
                   fails the verification. status REFUSED when any cause, else COMPILED or NEEDS_COMPILER."""
    from . import compound_spec as cs
    causes = [{'class': 'STRUCTURE', 'constraint': 'spec', 'detail': p} for p in cs.validate(spec, timing, requirements)]
    out = {'spec': {'schema': spec.get('schema'), 'sha256': spec.get('content_sha256')}, 'skeletons': [], 'checks': [],
           'compound_contract_members': {}, 'causes': causes, 'governing': False}
    if causes:
        out.update(status='REFUSED', members=None)
        return out
    reqs, rc = cs.member_requirements(spec, requirements)
    causes += rc
    if plan_rec is None and timing is not None:
        plan_rec = cs.plan(spec, timing, world, requirements=requirements)
    attr = ((plan_rec or {}).get('attribution') or {}).get('members') or {}
    guard = float(cs._val(cs.DEFAULT_POLICY['removal_guard_s']))
    mm = spec['attribution_plan']['member_metrics']
    by_step = {}
    for m in sorted(spec['members'], key=lambda x: x['step_id']):
        sid = m['step_id']
        req = reqs.get(sid) or {}
        ms = [x for x in req.get('measures') or [] if x['role'] in ('effect', 'recovery')]
        if req and not ms:
            causes.append({'class': 'MEASUREMENT', 'constraint': 'requirements.%s.measures' % sid,
                           'detail': '%s: its I2 record states no effect / recovery measures (I2 1.2 measures)' % sid})
        eff = sorted({x['metric'] for x in ms if x['role'] == 'effect'})
        if req and mm.get(sid) not in eff:
            causes.append({'class': 'ATTRIBUTION', 'constraint': 'attribution_plan.member_metrics.%s' % sid,
                           'detail': 'the spec attributes %s by %s, which is none of its family\'s effect measures %s' % (sid, mm.get(sid), eff)})
        for x in ms:
            sk = {'id': '%s.%s' % (sid, x['id']), 'member': sid, 'role': x['role'], 'metric': x['metric'], 'direction': x['direction'],
                  'window': x['window'], 'definition': x['definition'], 'params': dict(x.get('params') or {}),
                  'requirements_id': req.get('requirements_id')}
            for k in cs.SIGNAL_PARAMS:          # the I7 1.2 member parameter wins over nothing; an I2 param of the same name must agree
                if k in m and k in sk['params'] and sk['params'][k] != m[k]:
                    causes.append({'class': 'STRUCTURE', 'constraint': 'members.%s.%s' % (sid, k),
                                   'detail': '%s: the spec declares %s %r, its I2 measure %s %r' % (sid, k, m[k], x['id'], sk['params'][k])})
            out['skeletons'].append(sk)
        if measurement is not None:
            _, why = cs.i1_member_series(measurement, m)
            causes += [{'class': 'MEASUREMENT', 'constraint': 'measurement.%s' % sid, 'detail': w} for w in why]
        di = (derivation_inputs or {}).get(sid)
        if di is None:
            causes.append({'class': 'MEASUREMENT', 'constraint': 'derivation_input.%s' % sid,
                           'detail': '%s: no derivation-input reference (A\'s derive pipeline, I3 derivation-input.v1)' % sid})
        ews = [x for x in (m.get('effect_window_s'), req.get('effect_window_s')) if x is not None]
        a = attr.get(sid) or {}
        planning = {'schedule': json.loads(json.dumps(m['schedule'])),   # I4 1.10 typed planning: the I7 member schedule
                    'signal': dict({'kind': m['signal']}, **{k: m[k] for k in cs.SIGNAL_PARAMS if k in m}),
                    'separation': a.get('separation'), 'contaminated_by': a.get('contaminated_by'), 'judged_window_s': a.get('judged_window_s'),
                    'removal_guard_s': guard, 'effect_window_s': float(min(ews)) if ews else None,
                    'measures': [x['id'] for x in ms]}
        if a.get('separation') is None:
            causes.append({'class': 'ATTRIBUTION', 'constraint': 'planning.%s.separation' % sid,
                           'detail': '%s: no compound_spec attribution (plan the spec under its executor timing first)' % sid})
        elif a['separation'] == 'NOT_SEPARABLE':
            causes.append({'class': 'ATTRIBUTION', 'constraint': 'planning.%s.separation' % sid, 'detail': a.get('basis') or 'NOT_SEPARABLE'})
        by_step[sid] = {'family': m['family'], 'actuator': req.get('actuator') or families.FAMILIES[m['family']]['actuator'],
                        'target': {'service': m['target']['service'], 'slot': m['target'].get('slot')},
                        'fault_requirements': dict(m['fault_requirements']), 'derivation_input': di, 'planning': planning}
        blk = dict(planning['signal'])
        blk['signal'] = blk.pop('kind')
        if planning['effect_window_s'] is not None:
            blk['effect_window_s'] = planning['effect_window_s']
        if m['schedule'].get('clear') == 'exact':
            blk['clear'] = 'exact'
        out['compound_contract_members'][sid] = blk
    out['members'] = {'compound_spec': out['spec'], 'by_step': by_step}
    fn = compile_fn or A_COMPILER
    # which compiler produced the checks (review MINOR): A's hook, or a caller's function (a test stub says so)
    out['compiler'] = None if fn is None else {
        'id': '%s.%s' % (getattr(fn, '__module__', '?'), getattr(fn, '__qualname__', repr(fn))),
        'hook': 'A_COMPILER' if fn is A_COMPILER else 'compile_fn', 'stub': bool(getattr(fn, 'IS_STUB', False)),
        'governing_ready': fn is A_COMPILER and not getattr(fn, 'IS_STUB', False)}
    if fn is None:
        out['governing'] = False
        out['causes'] = causes
        out['status'] = 'REFUSED' if causes else 'NEEDS_COMPILER'
        return out
    checks = list(fn(out['skeletons'], {'spec': spec, 'members': out['members'], 'requirements': reqs, 'plan': plan_rec}) or [])
    causes += _verify_member_checks(checks, out['skeletons'], by_step)
    out['checks'] = checks
    out['causes'] = causes
    ready = out['compiler']['governing_ready']
    out['status'] = 'REFUSED' if causes else 'COMPILED' if ready else 'STUB_COMPILED'
    out['governing'] = out['status'] == 'COMPILED'
    return out


def _verify_member_checks(checks, skeletons, by_step):
    """Problems of compiled compound checks: unknown member, a metric the member's skeletons do not carry (an I10 compound_only metric
    excepted), duplicate ids, and the multiplicity across members (m = the family's checks over every member, design_alpha =
    family_alpha / m)."""
    why = []
    have = {}
    for sk in skeletons:
        have.setdefault(sk['member'], set()).add(sk['metric'])
    size, ids = {}, set()
    for k in checks:
        size[k['alpha_allocated']['holm_family']] = size.get(k['alpha_allocated']['holm_family'], 0) + 1
    for k in checks:
        at = 'checks.%s' % k.get('id')
        if k.get('id') in ids:
            why.append({'class': 'STRUCTURE', 'constraint': at, 'detail': 'duplicate check id'})
        ids.add(k.get('id'))
        mem = k.get('member')
        if mem not in by_step:
            why.append({'class': 'STRUCTURE', 'constraint': at, 'detail': 'member %r is not a member step' % mem})
        elif k.get('metric') not in have.get(mem, set()) and k.get('metric') not in COMPOUND_ONLY:
            why.append({'class': 'STRUCTURE', 'constraint': at, 'detail': '%s is none of member %s\'s I2 measures %s' % (
                k.get('metric'), mem, sorted(have.get(mem, set())))})
        a = k['alpha_allocated']
        if a['m'] != size[a['holm_family']] or not math.isclose(a['design_alpha'], a['family_alpha'] / a['m'], rel_tol=1e-12):
            why.append({'class': 'STRUCTURE', 'constraint': at + '.alpha_allocated',
                        'detail': 'm %d / design_alpha %g: holm_family %s has %d checks across the members (design_alpha = family_alpha / m)' % (
                            a['m'], a['design_alpha'], a['holm_family'], size[a['holm_family']])})
    return why
