"""Pre-injection detection review (odys.e-research.preinjection-review.v1): EVALUATOR-ONLY analysis of sealed Brain decisions whose
incident opened, or whose trigger evidence is dated, before the fault's injection. Read-only; never used to change Brain constants.

  python3 -I -B ops/factory/v2/tools/preinjection_review.py --run2 ~/odys-work/integration/run-2 \
      --brainviews ~/odys-evidence/v1/brain --scenarios ~/odys-evidence/v1/evaluator/SCENARIOS.json \
      --store ~/factory-store --out ~/odys-work/e-research/preinjection-1

Selection: every run-2 episode whose sealed decision evaluation (eval/EVALUATION.json scores.detection) is
FALSE_POSITIVE_BEFORE_INJECTION or DETECTED_ON_PRE_INJECTION_SIGNAL, or lists trigger evidence before onset. Nothing is discarded;
the sealed verdict is cited unchanged.

Per detection: the decision seal (contracts content_sha256), the brain view hash (decision inputs = file = SCENARIOS), each trigger
evidence item resolved in the view, its timing against the sealed journal onset, how the same signal behaved over the whole sealed
healthy reference (baseline + final captures before onset, evaluator-side), the components and namespace at the trigger instants,
and clock / measurement checks (timestamp resolution, sample grid, scrape gaps, counter resets, capture boundaries, and whether
the fault's own effect on the true target shows within one interval of the journal onset).

Classification (UNDETERMINED is the default). Honesty note: the precedence below was written AFTER the F03 / F04 sealed rate
tables had been inspected during exploration (and revised once after review: persistence now decides); it is not pre-registered.
  1 UNDETERMINED                  a metric trigger could not be reproduced from the view, or its signal kind is not supported here
  2 CLOCK_OR_MEASUREMENT_ISSUE    the lead is within the trigger source's timestamp resolution and the trigger object belongs to
                                  the fault target; or a scrape gap > max_gap, a counter reset or a capture boundary falls on the
                                  trigger instants
  3 BASELINE_FALSE_ALARM          for every metric trigger, the evaluator-side healthy references of the same signal (pre-onset
                                  with the trigger run excluded, and post-recovery) contain a RUN of at least as many consecutive
                                  instants (the trigger's confirming run) at or beyond the trigger level (persistence decides)
  4 INDEPENDENT_ABNORMALITY       a trigger value lies beyond every healthy reference of its signal, with no measurement cause
  5 UNDETERMINED                  otherwise (e.g. the level is reached in the baseline but never with the trigger's persistence)
"""
import argparse
import collections
import glob
import json
import os
import re
import statistics
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2 import common, episode_features as ef, within_episode as we  # noqa: E402
from v2.evaluator import prom  # noqa: E402

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(HERE))))
SCHEMA = 'odys.e-research.preinjection-review.v1'
PRE_VERDICTS = ('FALSE_POSITIVE_BEFORE_INJECTION', 'DETECTED_ON_PRE_INJECTION_SIGNAL')
CLASSES = ('BASELINE_FALSE_ALARM', 'INDEPENDENT_ABNORMALITY', 'CLOCK_OR_MEASUREMENT_ISSUE', 'UNDETERMINED')
STEP_S = 15.0
NOTICE = ('EVALUATOR-ONLY: an analysis of sealed decisions after the fact. It must not be read by Brain or model code and must not '
          'be used to change any Brain or model constant.')
METRIC_RE = re.compile(r'^(?P<signal>.+?) (?P<svc>\S+) confirmed above its baseline band at (?P<at>\S+) '
                       r'\(baseline (?P<base>[-0-9.e]+), anomalous values (?P<vals>[^)]*)\)')
# The Brain's own description of the rule behind each signal text (apps/odys-brain/odys_brain/view.py Signal.is_anomalous), cited so
# the direction is not guessed; the constants are quoted, not used to classify.
SIGNAL_RULES = {'HTTP request rate (req/s)': {'kind': 'http_rate', 'direction': 'decrease',
                                              'brain_rule': 'mu >= 1.0 and v <= 0.5 * mu over the view first 120 s, 2 consecutive '
                                                            '15 s buckets (view.py http_rate; text says "above its band")'}}


def _sha(path):
    return common.sha256_file(path)


def pointer(doc, ptr):
    cur = doc
    for p in [x.replace('~1', '/').replace('~0', '~') for x in ptr.split('/')[1:]]:
        if isinstance(cur, list):
            cur = cur[int(p)]
        else:
            cur = cur[p]
    return cur


def contracts_seal(rec):
    sys.path.insert(0, os.path.join(REPO, 'contracts'))
    import odys_contracts as oc
    return oc.content_sha256(rec)


# ---------------------------------------------------------------- rates
def view_rates(view, service):
    """{instant: rate} of the summed http_requests_total of one service in the brain view (consecutive samples, reset = new value)."""
    tot = collections.defaultdict(float)
    seen = collections.defaultdict(int)
    for s in view.get('metrics') or []:
        if s.get('name') != 'http_requests_total' or s.get('service') != service:
            continue
        pts = [(ef.ts(p['at']), float(p['value'])) for p in s.get('samples') or []]
        for (t0, v0), (t1, v1) in zip(pts, pts[1:]):
            tot[t1] += (v1 - v0) if v1 >= v0 else v1
            seen[t1] += 1
    return {t: v / STEP_S for t, v in sorted(tot.items())}


def sealed_rates(series, max_gap, service=None):
    """{instant: rate} from the sealed captures (adjacent real samples <= max_gap; service None = namespace)."""
    tot = collections.defaultdict(float)
    for lab, smp in series:
        if lab.get('__name__') != 'http_requests_total' or (service is not None and lab.get('service') != service):
            continue
        for (t0, v0), (t1, v1) in ef.pairs(smp, -1e18, 1e18, max_gap):
            tot[t1] += ((v1 - v0) if v1 >= v0 else v1) / (t1 - t0)
    return dict(sorted(tot.items()))


def _near(t, keys, tol=1.0):
    best = min(keys, key=lambda k: abs(k - t)) if keys else None
    return best if best is not None and abs(best - t) <= tol else None


def _stats(xs):
    if not xs:
        return None
    return {'n': len(xs), 'min': round(min(xs), 6), 'max': round(max(xs), 6), 'mean': round(statistics.fmean(xs), 6),
            'sd': round(statistics.pstdev(xs), 6), 'median': round(statistics.median(xs), 6)}


def _beyond(v, ref, d):
    return v < min(ref) if d == 'decrease' else v > max(ref)


def _at_level(v, lvl, d, eps=1e-9):
    return v <= lvl + eps if d == 'decrease' else v >= lvl - eps


def runs(ts, vals, pred, step=STEP_S):
    """Runs of consecutive instants satisfying pred; instants more than 1.5 steps apart (a scrape gap, the capture gap or an
    excised trigger run between them) are never consecutive."""
    out, cur = [], []
    for t in ts:
        if cur and t - cur[-1] > 1.5 * step:
            out.append(cur)
            cur = []
        if pred(vals[t]):
            cur.append(t)
        else:
            if cur:
                out.append(cur)
            cur = []
    if cur:
        out.append(cur)
    return out


# ---------------------------------------------------------------- one metric trigger
def metric_trigger(ev, item, view, inp, onset, sealed, max_gap, caps):
    m = METRIC_RE.match(ev.get('summary') or '')
    out = {'evidence_id': ev['evidence_id'], 'kind': ev['kind'], 'json_pointer': ev['json_pointer'], 'summary': ev['summary'],
           'view_series_labels': {k: v for k, v in item.items() if k != 'samples'}}
    if not m:
        out.update(reproduced=False, problem='summary does not name a signal / values')
        return out
    rule = SIGNAL_RULES.get(m.group('signal'))
    svc, at = m.group('svc'), ef.ts(m.group('at'))
    quoted = [float(x) for x in m.group('vals').split(',') if x.strip()]
    out.update(signal=m.group('signal'), service=svc, confirm_at=m.group('at'), quoted_baseline=float(m.group('base')),
               quoted_values=quoted, rule=rule)
    if rule is None:
        out.update(reproduced=False, problem='signal kind %r not supported by this review' % m.group('signal'))
        return out
    d = rule['direction']
    vr = view_rates(view, svc)
    keys = sorted(vr)
    c = _near(at, keys)
    trig = []
    if c is not None:
        i = keys.index(c)
        trig = keys[max(0, i - len(quoted) + 1):i + 1]
    got = [round(vr[t], 4) for t in trig]
    ok = len(got) == len(quoted) and all(abs(a - b) <= 5e-4 * max(1.0, abs(b)) for a, b in zip(got, quoted))
    t0 = ef.ts((view.get('window') or {}).get('start'))
    # the view's own first 120 s: 15 s buckets 0..8 counted from the window start at millisecond precision (the view's sample
    # times are millisecond-truncated); the first sample of a series has no delta
    t0ms = int(t0 * 1000) / 1000.0 if t0 is not None else None
    band = [vr[t] for t in keys if t0ms is not None and 0 <= int((t - t0ms) // STEP_S + 1e-9) <= 8]
    qb = float(m.group('base'))
    bmean = statistics.fmean(band) if band else None
    out['reproduction'] = {'trigger_instants': [_iso(t) for t in trig], 'recomputed_values': got, 'values_match': ok,
                           'view_band_instants': len(band), 'view_band_mean_recomputed': round(bmean, 4) if band else None,
                           'band_mean_matches_quoted_baseline': bmean is not None and abs(bmean - qb) <= 6e-4 * max(1.0, abs(qb)),
                           'note': 'the view series are summed over every http_requests_total series of the service; the '
                                   'json_pointer names only its primary series'}
    out['reproduced'] = ok
    if not ok:
        return out
    # evaluator-side healthy reference: sealed captures, instants before onset, the trigger run excluded
    sr = sealed_rates(sealed, max_gap, svc)
    sk = [t for t in sorted(sr)]
    strig = [_near(t, sk) for t in trig]
    if None in strig:
        out['problem'] = 'a trigger instant is not a sealed sample instant'
        out['reproduced'] = False
        return out
    precise = [vr[t] for t in trig]                 # the view's unrounded values (the summary rounds to 4 digits)
    lvl = max(precise) if d == 'decrease' else min(precise)
    pre = [t for t in sk if t < onset]
    rr = runs(sk, sr, lambda v: _at_level(v, lvl, d))
    run = next((r for r in rr if strig[0] in r), list(strig))
    ref = [t for t in pre if t not in run]
    refv = [sr[t] for t in ref]
    prior = [r for r in runs(ref, sr, lambda v: _at_level(v, lvl, d)) if r]
    out['healthy_reference'] = {
        'source': 'sealed baseline + final captures, instants before the journal onset, trigger run excluded',
        'stats': _stats(refv), 'trigger_level': lvl, 'direction': d,
        'reference_instants_at_or_beyond_trigger_level': sum(1 for v in refv if _at_level(v, lvl, d)),
        'longest_reference_run_at_trigger_level': max([len(r) for r in prior] or [0]),
        'reference_runs_at_trigger_level': [[_iso(r[0]), len(r)] for r in prior],
        'trigger_run': {'start': _iso(run[0]), 'end': _iso(run[-1]), 'instants': len(run),
                        'extends_past_onset': run[-1] >= onset, 'instants_after_onset': sum(1 for t in run if t >= onset)},
        'brain_band_window_contains_trigger_level': any(_at_level(v, lvl, d) for v in band),
        'brain_band_window_note': 'the band window is the view first 120 s only; the sealed baseline capture before it is not in the view',
        'band_mean_vs_reference_mean': [out['reproduction']['view_band_mean_recomputed'],
                                        round(statistics.fmean(refv), 4) if refv else None]}
    need = len(precise)
    post0 = inp.get('post_recovery_start')
    postv = [t for t in sk if post0 is not None and t > post0]
    post_runs = runs(postv, sr, lambda v: _at_level(v, lvl, d))
    out['post_recovery_reference'] = {'source': 'sealed final capture after the last recovery end', 'stats': _stats([sr[t] for t in postv]),
                                      'instants_at_or_beyond_trigger_level': sum(1 for t in postv if _at_level(sr[t], lvl, d)),
                                      'longest_run_at_trigger_level': max([len(r) for r in post_runs] or [0])}
    out['persistence'] = {'trigger_confirming_run': need,
                          'pre_onset_reference_has_run': out['healthy_reference']['longest_reference_run_at_trigger_level'] >= need,
                          'post_recovery_reference_has_run': out['post_recovery_reference']['longest_run_at_trigger_level'] >= need}
    allref = refv + [sr[t] for t in postv]
    out['trigger_values_beyond_reference'] = [round(v, 6) for v in precise if allref and _beyond(v, allref, d)]
    # components and namespace at the trigger instants
    comp = {}
    services = sorted({lab.get('service') for lab, _ in sealed if lab.get('__name__') == 'http_requests_total' and lab.get('service')})
    for s in services:
        r = sealed_rates(sealed, max_gap, s)
        rv = [r[t] for t in ref if t in r]
        at_t = [r.get(t) for t in strig]
        if not rv or None in at_t:
            continue
        comp[s] = {'at_trigger': [round(v, 4) for v in at_t], 'reference_min': round(min(rv), 4), 'reference_max': round(max(rv), 4),
                   'below_reference_min': any(v < min(rv) - 1e-9 for v in at_t),
                   'at_or_below_half_median': all(v <= 0.5 * statistics.median(rv) for v in at_t)}
    ns = sealed_rates(sealed, max_gap, None)
    nsv = [ns[t] for t in ref if t in ns]
    entry = (inp.get('entry_services') or [None])[0]
    out['components_at_trigger'] = {
        'services_compared': len(comp), 'services_below_their_reference_min': sorted(s for s, x in comp.items() if x['below_reference_min']),
        'services_at_or_below_half_their_median': sorted(s for s, x in comp.items() if x['at_or_below_half_median']),
        'namespace': {'at_trigger': [round(ns.get(t, float('nan')), 4) for t in strig], 'reference': _stats(nsv)},
        'entry_service': entry, 'entry': comp.get(entry), 'per_service': comp}
    # clock / measurement
    nb = [t for t in sk if run[0] - 2 * STEP_S - 1 <= t <= run[-1] + STEP_S + 1]
    gaps = [round(b - a, 3) for a, b in zip(nb, nb[1:])]
    resets = 0
    for lab, smp in sealed:
        if lab.get('__name__') == 'http_requests_total' and lab.get('service') == svc:
            resets += sum(1 for (ta, va), (tb, vb) in zip(smp, smp[1:]) if run[0] - 30 <= tb <= run[-1] and vb < va)
    bounds = [c2 for c1 in caps for c2 in (ef.ts(c1['window_start']), ef.ts(c1['window_end'])) if c2 is not None]
    near_b = [round(t - b, 3) for t in strig for b in bounds if abs(t - b) <= STEP_S + 1e-6]
    vstart = ef.ts((view.get('window') or {}).get('start'))
    frac = sorted({round((t - vstart) % STEP_S, 3) for t in keys}) if vstart is not None else None
    out['clock_measurement'] = {
        'lead_s': round(onset - at, 3), 'lead_intervals': round((onset - at) / STEP_S, 2),
        'sample_grid': {'offsets_from_view_start_mod_15s': frac,
                        'note': 'instants on a fixed grid anchored at the capture window start: query-grid instants of the final '
                                'capture range query, the same clock as the journal (unix seconds, UTC)'},
        'gaps_around_trigger_s': gaps, 'max_gap_s': max_gap, 'scrape_gap_on_trigger': any(g > max_gap for g in gaps),
        'counter_resets_on_trigger': resets, 'capture_boundary_offsets_s': near_b,
        'capture_boundary_on_trigger': bool(near_b),
        'window_alignment_can_explain': (onset - at) <= STEP_S}
    return out


def _iso(t):
    import datetime
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%fZ')[:-4] + 'Z' if t is not None else None


# ---------------------------------------------------------------- one event trigger
def event_trigger(ev, item, view, inp, onset, sealed, targets):
    evs = (view.get('kubernetes') or {}).get('events') or []
    whole = all(re.match(r'^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$', str(e.get('at'))) for e in evs)
    at = ef.ts(item.get('at'))
    same = [{'reason': e.get('reason'), 'object': e.get('object_name')} for e in evs if e.get('at') == item.get('at')]
    obj = item.get('object_name') or ''
    on_target = [t for t in targets if prom.target_pod_re(t).match(obj) or obj.startswith(t + '-')]
    x = we.export_from(sealed)
    base_pods = set()
    for t in on_target:
        for s in x.pods_of(t):
            if any(tt < onset for tt in s.t):
                base_pods.add(s.labels.get('pod'))
    res = 1.0 if whole else None
    lead = onset - at if at is not None else None
    return {'evidence_id': ev['evidence_id'], 'kind': ev['kind'], 'json_pointer': ev['json_pointer'], 'summary': ev['summary'],
            'event': item, 'reproduced': item is not None,
            'clock_measurement': {'lead_s': round(lead, 3) if lead is not None else None, 'timestamp_resolution_s': res,
                                  'all_view_event_times_whole_seconds': whole,
                                  'lead_within_resolution': res is not None and lead is not None and 0 <= lead < res,
                                  'same_second_events': same,
                                  'note': 'Kubernetes event times carry whole seconds: an event in the same second as a sub-second '
                                          'journal onset cannot be ordered before it'},
            'fault_target_relation': {'object': obj, 'fault_targets': targets, 'on_fault_target': bool(on_target),
                                      'object_is_baseline_pod_of_target': obj in base_pods}}


# ---------------------------------------------------------------- classification
def classify(items):
    ev = []
    if not items:
        return 'UNDETERMINED', ['no trigger evidence item']
    if any(not it.get('reproduced') for it in items):
        return 'UNDETERMINED', ['trigger %s not reproduced: %s' % (it['evidence_id'], it.get('problem')) for it in items
                                if not it.get('reproduced')]
    clock = []
    for it in items:
        cm = it.get('clock_measurement') or {}
        if it['kind'] != 'METRIC' and cm.get('lead_within_resolution') and (it.get('fault_target_relation') or {}).get('on_fault_target'):
            clock.append('%s: lead %.3f s < the %s s timestamp resolution, on the fault target %s' % (
                it['evidence_id'], cm['lead_s'], cm['timestamp_resolution_s'], it['fault_target_relation']['object']))
        if it['kind'] == 'METRIC' and (cm.get('scrape_gap_on_trigger') or cm.get('counter_resets_on_trigger')
                                       or cm.get('capture_boundary_on_trigger')):
            clock.append('%s: gap %s / resets %s / capture boundary %s on the trigger instants' % (
                it['evidence_id'], cm.get('scrape_gap_on_trigger'), cm.get('counter_resets_on_trigger'), cm.get('capture_boundary_offsets_s')))
    if clock:
        return 'CLOCK_OR_MEASUREMENT_ISSUE', clock
    mets = [it for it in items if it['kind'] == 'METRIC']
    if mets and len(mets) == len(items):
        if any(((it.get('healthy_reference') or {}).get('stats') or {}).get('n', 0) < 3 for it in mets):
            return 'UNDETERMINED', ['a healthy reference has fewer than 3 instants']
        beyond = [it for it in mets if it['trigger_values_beyond_reference']]
        persist = [it for it in mets if it['persistence']['pre_onset_reference_has_run'] or it['persistence']['post_recovery_reference_has_run']]
        if beyond:
            return 'INDEPENDENT_ABNORMALITY', ['%s %s: values %s beyond every healthy reference (pre-onset min %s)' % (
                it['evidence_id'], it['service'], it['trigger_values_beyond_reference'], it['healthy_reference']['stats']['min'])
                for it in beyond]
        if len(persist) < len(mets):
            return 'UNDETERMINED', ['%s %s: level %s reached by %d pre-onset / %d post-recovery reference instant(s), but no reference '
                                    'run of %d consecutive instants at that level (longest %d pre-onset, %d post-recovery); trigger '
                                    'run %d instant(s)' % (
                it['evidence_id'], it['service'], round(it['healthy_reference']['trigger_level'], 4),
                it['healthy_reference']['reference_instants_at_or_beyond_trigger_level'],
                it['post_recovery_reference']['instants_at_or_beyond_trigger_level'], it['persistence']['trigger_confirming_run'],
                it['healthy_reference']['longest_reference_run_at_trigger_level'],
                it['post_recovery_reference']['longest_run_at_trigger_level'], it['healthy_reference']['trigger_run']['instants'])
                for it in mets]
        return 'BASELINE_FALSE_ALARM', ['%s %s: trigger level %s with its %d-instant persistence occurs in a healthy reference '
                                        '(longest run at that level: %d pre-onset, %d post-recovery; trigger run %d instant(s)%s); '
                                        'lead %s intervals' % (
            it['evidence_id'], it['service'], round(it['healthy_reference']['trigger_level'], 4),
            it['persistence']['trigger_confirming_run'], it['healthy_reference']['longest_reference_run_at_trigger_level'],
            it['post_recovery_reference']['longest_run_at_trigger_level'], it['healthy_reference']['trigger_run']['instants'],
            ', longer than any reference run' if it['healthy_reference']['trigger_run']['instants'] > max(
                it['healthy_reference']['longest_reference_run_at_trigger_level'],
                it['post_recovery_reference']['longest_run_at_trigger_level']) else '',
            it['clock_measurement']['lead_intervals']) for it in mets]
    return 'UNDETERMINED', ['no rule decides this combination of trigger kinds']


# ---------------------------------------------------------------- run
def candidates(run2):
    out = []
    for p in sorted(glob.glob(os.path.join(run2, 'ep-*', 'eval', 'EVALUATION.json'))):
        ev = common.read_json(p)
        det = (ev.get('scores') or {}).get('detection') or {}
        if det.get('verdict') in PRE_VERDICTS or det.get('trigger_evidence_before_onset'):
            out.append((os.path.dirname(os.path.dirname(p)), ev, det))
    return out


def review_one(epdir, ev, det, brainviews, scen, store):
    eid = os.path.basename(epdir)
    dec_p = os.path.join(epdir, 'eval', 'DECISION.v2.json')
    dec = common.read_json(dec_p)
    seal_ok = contracts_seal(dec) == (dec.get('seal') or {}).get('content_sha256') == (ev.get('decision') or {}).get('content_sha256')
    bv = os.path.join(brainviews, '%s.brainview.json' % eid)
    bsha = _sha(bv) if os.path.isfile(bv) else None
    ent = scen.get(eid) or {}
    bv_ok = bsha is not None and bsha == dec['inputs']['brainview_sha256'] == ent.get('brainview_sha256')
    inp, ctxt = we.load_episode(store, ent) if ent else ({'gate_problems': ['NOT_IN_SCENARIOS']}, None)
    rec = {'episode_id': eid, 'scenario': ent.get('scenario'), 'sealed_detection_unchanged': det,
           'verification': {'decision_seal_ok': seal_ok, 'decision_content_sha256': (dec.get('seal') or {}).get('content_sha256'),
                            'brainview_sha256': bsha, 'brainview_binding_ok': bv_ok, 'episode_gate_problems': inp.get('gate_problems'),
                            'scenario_binding': (ctxt or {}).get('scenario_binding')},
           'decision': {'decision_id': dec.get('decision_id'), 'opened_at': dec['incident']['opened_at'], 'decided_at': dec['decided_at'],
                        'outcome': dec['outcome'], 'trigger_evidence_ids': dec['incident']['trigger_evidence_ids'],
                        'leading_hypotheses': [{k: h.get(k) for k in ('suspected_component', 'mechanism', 'status', 'posterior')}
                                               for h in dec['hypotheses'] if h.get('status') in ('LEADING', 'SUPPORTED')]}}
    gate = []
    if not seal_ok:
        gate.append('decision seal does not verify')
    if not bv_ok:
        gate.append('brain view binding does not verify')
    if inp.get('gate_problems'):
        gate.append('episode verification: %s' % '; '.join(inp['gate_problems']))
    journals = inp.get('journals') or []
    onset = min([ef.ts(j.get('applied_at')) for j in journals if ef.ts(j.get('applied_at')) is not None] or [None])
    targets = sorted({(f.get('target') or {}).get('service') for f in inp.get('truth_faults') or [] if (f.get('target') or {}).get('service')})
    rec['timing'] = {'journal_onset': _iso(onset) if onset else None,
                     'journal_applied_at': [j.get('applied_at') for j in journals],
                     'manifest_applied_at': [f.get('applied_at') for f in ((inp.get('manifest') or {}).get('phases') or {}).get('faults') or []],
                     'opened_minus_onset_s': round(ef.ts(dec['incident']['opened_at']) - onset, 3) if onset else None,
                     'decided_minus_onset_s': round(ef.ts(dec['decided_at']) - onset, 3) if onset else None}
    rec['fault_targets_evaluator_side'] = targets
    rends = [ef.ts((f.get('recovery') or {}).get('end')) for f in ((inp.get('manifest') or {}).get('phases') or {}).get('faults') or []]
    post0 = max(rends) if rends and None not in rends else None
    if gate or onset is None:
        rec.update(classification='UNDETERMINED', classification_evidence=gate or ['no journal onset'], triggers=[])
        return rec
    view = common.read_json(bv)
    max_gap = float((inp.get('telemetry') or {}).get('max_gap_s') or 30.0)
    caps = (ctxt or {}).get('missingness', {}).get('captures') or []
    evm = {e['evidence_id']: e for e in dec['evidence']}
    items = []
    world_entry = inp.get('entry_services')
    for tid in dec['incident']['trigger_evidence_ids']:
        e = evm.get(tid)
        if e is None:
            items.append({'evidence_id': tid, 'kind': None, 'reproduced': False, 'problem': 'not in decision evidence'})
            continue
        try:
            item = pointer(view, e['json_pointer'])
        except (KeyError, IndexError, ValueError, TypeError):
            items.append({'evidence_id': tid, 'kind': e['kind'], 'reproduced': False, 'problem': 'pointer does not resolve'})
            continue
        if e['kind'] == 'METRIC':
            items.append(metric_trigger(e, item, view, dict(inp, entry_services=world_entry, post_recovery_start=post0), onset,
                                        inp['series'], max_gap, caps))
        else:
            items.append(event_trigger(e, item, view, inp, onset, inp['series'], targets))
    for it in items:
        if it.get('service') is not None:
            it['component_is_fault_target'] = it['service'] in targets
    # does the fault's own effect show on the true target within one interval of onset? (clock agreement, evaluator side)
    agree = []
    for t in targets:
        sr = sealed_rates(inp['series'], max_gap, t)
        x = we.export_from(inp['series'])
        ks = sorted(sr)
        before = [k for k in ks if k < onset][-2:]
        after = [k for k in ks if k >= onset][:2]
        rows = []
        for a, b in zip(before + after, (before + after)[1:]):
            r, why = x.non2xx_ratio({'service': t}, (a, b))
            rows.append({'interval_end_minus_onset_s': round(b - onset, 3), 'non2xx_ratio': None if why else round(r, 4),
                         'rate': round(sr.get(b, float('nan')), 4)})
        bmax = max([r2['non2xx_ratio'] for r2 in rows if r2['interval_end_minus_onset_s'] <= 0 and r2['non2xx_ratio'] is not None]
                   or [0.0])
        first = [r2 for r2 in rows if 0 < r2['interval_end_minus_onset_s'] <= STEP_S + 1.0]
        agree.append({'target': t, 'intervals': rows,
                      'non2xx_rise_in_first_interval_after_onset': bool(first and first[0]['non2xx_ratio'] is not None
                                                                         and first[0]['non2xx_ratio'] > bmax),
                      'note': 'a rise in the first sealed interval ending after the journal onset shows the journal and metric '
                              'clocks agree to one interval; no rise is uninformative (the mechanism may not raise non-2xx)'})
    rec['target_intervals_around_onset'] = agree
    rec['triggers'] = items
    rec['classification'], rec['classification_evidence'] = classify(items)
    assert rec['classification'] in CLASSES
    return rec


def run(run2, brainviews, scenarios, store, out):
    out = os.path.realpath(out)
    for root in (os.path.realpath(store), REPO):
        if out == root or out.startswith(root + os.sep):
            raise we.Refused('--out must lie outside %s' % root)
    if os.path.exists(out) and os.listdir(out):
        raise we.Refused('--out %s exists and is not empty (write-once)' % out)
    scen = {e['episode_id']: e for e in common.read_json(scenarios)['scenarios']}
    cands = candidates(run2)
    recs = [review_one(d, ev, det, brainviews, scen, store) for d, ev, det in cands]
    for r in recs:
        w = (scen.get(r['episode_id']) or {})
        r['world_entry_note'] = None if w else 'not in SCENARIOS'
    rep = {'schema': SCHEMA, 'data_state': 'REPLAY', 'evaluator_only': True, 'notice': NOTICE,
           'selection': {'verdicts': list(PRE_VERDICTS), 'found': len(recs),
                         'sealed_verdicts': {r['episode_id']: r['sealed_detection_unchanged'].get('verdict') for r in recs},
                         'note': 'nothing discarded; the sealed verdicts are cited unchanged'},
           'precedence': ['UNDETERMINED (not reproduced)', 'CLOCK_OR_MEASUREMENT_ISSUE', 'INDEPENDENT_ABNORMALITY (beyond every reference)',
                          'UNDETERMINED (level reached, persistence never observed)', 'BASELINE_FALSE_ALARM (level and persistence '
                          'observed in a healthy reference)', 'UNDETERMINED'],
           'precedence_provenance': 'written after exploratory inspection of the F03 / F04 sealed rate tables; revised once after '
                                    'review (persistence decides); not pre-registered',
           'inputs': {'run2': run2, 'scenarios_sha256': _sha(scenarios), 'run2_summary_sha256':
                      _sha(os.path.join(run2, 'evaluator', 'SUMMARY.json')) if os.path.isfile(os.path.join(run2, 'evaluator', 'SUMMARY.json')) else None},
           'code': {p: _sha(os.path.join(REPO, p)) for p in ('ops/factory/v2/tools/preinjection_review.py', 'ops/factory/v2/within_episode.py')},
           'episodes': recs}
    rep = common.stamp(rep)
    os.makedirs(out, exist_ok=True)
    jp = os.path.join(out, 'PREINJECTION-REVIEW.json')
    with open(jp, 'w') as f:
        json.dump(rep, f, indent=1, sort_keys=True)
        f.write('\n')
    md = ['# Pre-injection detection review (evaluator-only, REPLAY)', '', NOTICE, '',
          'Selected %d run-2 detection(s) (sealed verdicts cited unchanged).' % len(recs), '']
    for r in recs:
        md += ['## %s %s: %s' % (r['scenario'], r['episode_id'], r['classification']), '',
               '- sealed verdict %s, opened %s s vs journal onset %s' % (r['sealed_detection_unchanged'].get('verdict'),
                                                                      r['timing'].get('opened_minus_onset_s'), r['timing'].get('journal_onset'))]
        md += ['- evidence: %s' % x for x in r['classification_evidence']]
        for it in r.get('triggers') or []:
            hr = it.get('healthy_reference') or {}
            md.append('- trigger %s %s: %s' % (it['evidence_id'], it['kind'], it['summary']))
            if hr:
                md.append('  - healthy reference %s; trigger run %s instants (past onset: %s); longest reference run at level %s; '
                          'band window contains level: %s' % (hr['stats'], hr['trigger_run']['instants'],
                                                             hr['trigger_run']['extends_past_onset'],
                                                             hr['longest_reference_run_at_trigger_level'],
                                                             hr['brain_band_window_contains_trigger_level']))
                ca = it.get('components_at_trigger') or {}
                md.append('  - namespace at trigger %s vs reference %s; services below their reference min: %s' % (
                    ca.get('namespace', {}).get('at_trigger'), ca.get('namespace', {}).get('reference'),
                    ca.get('services_below_their_reference_min')))
            md.append('  - clock/measurement: %s' % json.dumps({k: v for k, v in (it.get('clock_measurement') or {}).items()
                                                               if k not in ('note', 'sample_grid')}, sort_keys=True))
        md.append('')
    mp = os.path.join(out, 'PREINJECTION-REVIEW.md')
    with open(mp, 'w') as f:
        f.write('\n'.join(md))
    for p in (jp, mp):
        os.chmod(p, 0o444)
    with open(os.path.join(out, 'SHA256SUMS'), 'w') as f:
        for p in (jp, mp):
            f.write('%s  %s\n' % (_sha(p), os.path.basename(p)))
    os.chmod(os.path.join(out, 'SHA256SUMS'), 0o444)
    return rep


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('--run2', default=os.path.expanduser('~/odys-work/integration/run-2'))
    ap.add_argument('--brainviews', default=os.path.expanduser('~/odys-evidence/v1/brain'))
    ap.add_argument('--scenarios', default=os.path.expanduser('~/odys-evidence/v1/evaluator/SCENARIOS.json'))
    ap.add_argument('--store', default=os.path.expanduser('~/factory-store'))
    ap.add_argument('--out', required=True)
    a = ap.parse_args(argv)
    try:
        print(NOTICE)
        rep = run(a.run2, a.brainviews, a.scenarios, a.store, a.out)
    except we.Refused as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3
    for r in rep['episodes']:
        print('%s %s %s %s' % (r['scenario'], r['episode_id'], r['sealed_detection_unchanged'].get('verdict'), r['classification']))
    print('content_sha256 %s' % rep['content_sha256'])
    return 0


if __name__ == '__main__':
    sys.exit(main())
