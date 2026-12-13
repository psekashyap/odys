"""One BrainView -> bound odys.model.features.v1 + odys.model.score.v1 records (SHADOW) + an observability summary.

Granularity (contract revision 2, every record bound to view hash, episode, subject, window and observed_through):
  per (stream, service, 15 s window)  for every window a stream can be evaluated in, from the window the service's
                                      first HTTP sample falls in: SCORED, or NOT_SCOREABLE with the row's own reason
  one per (stream, view, run)         when the stream structurally cannot score the view (a required feature is
                                      CADENCE_MISMATCH or NOT_IN_SOURCE) from window e on: ONE NOT_SCOREABLE record
                                      with subject {VIEW, episode_ref}, window = e, the earliest window whose samples
                                      establish the reason, observed_through = the latest sample that determination
                                      read. Its feature record lists exactly the blocking features (contract
                                      `<contract_id>.view-gate`). A run ends when the reason stops holding; a view
                                      whose blocking never lapses gets exactly one record per stream.
  none                                when the input scan fails (truth-like key, off-catalogue series or label value):
                                      the view is refused as a whole and the summary says why.

Gate order per stream, first failure is the reason, every failing gate is listed in the detail:
  bundle trust (hash -> research source -> pins -> load)  ->  golden-vector parity (same artifact and runtime)
  -> feature compatibility at the window (CADENCE_MISMATCH, NOT_IN_SOURCE)  ->  window history
  -> the model's own row status (insufficient warm-up history, unseen capability, no observed input).

Causality: every value a record carries depends only on samples at or before its window end (features.py), the
scorers see one block of the view's rows and read only earlier windows of the same series (N2 warm-up windows 1..6,
rolling features), so a view truncated at T yields the same status, reason and score for every window ending at or
before T (tests/test_odys_models_prefix.py).
"""
import json
import math
import os
import re
import statistics
import time

from . import PRODUCER, PRODUCER_VERSION, brainview, common, features, inventory, parity, trust

FEATURE_SCHEMA, SCORE_SCHEMA = 'odys.model.features.v1', 'odys.model.score.v1'
OBS_SCHEMA = 'odys.models.observability.v1'
MODEL_STATUS_REASON = {1: ('INSUFFICIENT_HISTORY', 'model: fewer than the required warm-up windows of this series are observed'),
                       2: ('FEATURE_CONTRACT_MISMATCH', 'model: capability-routing signature never seen in training'),
                       3: ('MISSING_FEATURES', 'model: no required input observed in this window (the model abstains)')}


class Context:
    """Process-wide state reused across views: verified bundles, parity gates, provenance."""

    def __init__(self, parity_path=None):
        self.specs = inventory.load()
        self.bundles = {sid: trust.Bundle(s) for sid, s in self.specs.items()}
        rec = parity.load_record(parity_path)
        self.parity = {}
        for sid, b in self.bundles.items():
            self.parity[sid] = parity.honoured(rec.get(sid), b) if b.ok else (False, 'GOLDEN_VECTOR_PARITY_UNVERIFIED', 'bundle not trusted')
        self.git_sha = common.git_sha()
        self.names = list(dict.fromkeys(n for s in self.specs.values() for n in s.features))


def _ref(episode_ref, view):
    return episode_ref or ('view-' + view.sha256[:20])


def _num(v):
    return None if v is None or not math.isfinite(v) else float(v)


SERVICE, VIEW = 'SERVICE', 'VIEW'


def _ts(sec_or_none, fallback_ns):
    """A sample time (float s, from integer-ns source stamps) back to RFC 3339, at microsecond precision."""
    return common.format_ts_ns(int(round(sec_or_none * 1e6)) * 1000 if sec_or_none is not None else fallback_ns)


def _source(view, ref, observed_through):
    iv = view.sample_interval_s or float(features.WINDOW_S)
    return {'schema_version': brainview.SCHEMA, 'sha256': view.sha256, 'episode_ref': ref, 'sample_interval_s': iv,
            'cadence_ok': iv <= inventory.REQUIRED_INTERVAL_S, 'observed_through': observed_through}


def _base_record(ctx, view, ref, rid, data_state, contract_id, names, w, subject, observed_through, feats, quality, scan_ok, produced_at):
    a_ns, b_ns = view.window(w)
    n_missing = sum(f['missing'] for f in feats)
    rec = {
        'schema': FEATURE_SCHEMA,
        'feature_record_id': rid,
        'data_state': data_state,
        'subject': subject,
        'feature_contract': {'contract_id': contract_id, 'names': list(names), 'names_sha256': common.contracts().sha256_obj(list(names)),
                             'n_features': len(names), 'required_interval_s': inventory.REQUIRED_INTERVAL_S},
        'source': _source(view, ref, observed_through),
        'window': {'index': w, 'from': common.format_ts_ns(a_ns), 'to': common.format_ts_ns(b_ns), 'length_s': features.WINDOW_S,
                   'alignment': 'FIXED_GRID_FROM_SOURCE_START'},
        'features': feats,
        'missingness': {'n_missing': n_missing, 'missing_fraction': n_missing / len(feats)},
        'data_quality': quality,
        'leakage': {'label_aligned': False, 'truth_inputs_read': False, 'window_phase_aligned': False,
                    'scan': {'method': brainview.SCAN_METHOD, 'result': 'PASS' if scan_ok else 'FAIL'}},
        'provenance': {'producer': PRODUCER, 'producer_version': PRODUCER_VERSION, 'source_git_sha': ctx.git_sha, 'produced_at': produced_at},
    }
    return common.seal(rec)


def observed_through(view, ft, w):
    return _ts(ft.observed_through[w], view.window(w)[0])


def feature_record(ctx, spec, view, ft, svc, w, ref, data_state, scan_ok, produced_at):
    cells = ft.row(svc, spec.features, w)
    feats = [c.as_feature(n) for n, c in zip(spec.features, cells)]
    return _base_record(ctx, view, ref, 'fr:%s:%s:w%03d:%s' % (ref, svc, w, spec.stream_id), data_state, spec.contract_id, spec.features, w,
                        {'kind': SERVICE, 'id': svc}, observed_through(view, ft, w), feats, dict(ft.quality[svc][w]), scan_ok, produced_at)


def view_feature_record(ctx, spec, view, ft, e, blocking, ref, data_state, scan_ok, produced_at):
    """The VIEW-subject record of a structural abstention: exactly the blocking features, with their reasons at e."""
    reason_of = {n: r for r, ns in blocking.items() for n in ns}
    names = [n for n in spec.features if n in reason_of]
    feats = [{'name': n, 'value': None, 'missing': True, 'missing_reason': reason_of[n], 'inputs': []} for n in names]
    born = [svc for svc in view.services if ft.born(svc, e)]
    q = [ft.quality[svc][e] for svc in born]
    quality = {'sample_coverage': (sum(x['sample_coverage'] for x in q) / len(q)) if q else 0.0,
               'max_gap_s': max((x['max_gap_s'] for x in q), default=0.0),
               'source_completeness': view.source_completeness if q else 'UNAVAILABLE'}
    return _base_record(ctx, view, ref, 'fr:%s:VIEW:w%03d:%s' % (ref, e, spec.stream_id), data_state, spec.contract_id + '.view-gate', names, e,
                        {'kind': VIEW, 'id': ref}, observed_through(view, ft, e), feats, quality, scan_ok, produced_at)


def view_gates(ctx, sid):
    """[(reason, detail)] of the view-level gates that read no sample (bundle trust, parity)."""
    b = ctx.bundles[sid]
    fails = []
    if not b.ok:
        fails.append((b.reason, b.detail))
    ok, reason, detail = ctx.parity[sid]
    if b.ok and not ok:
        fails.append((reason, detail))
    return fails


def window_gates(ctx, sid, view, ft, w):
    """[(reason, detail)] of the feature-compatibility gates at window w, and {feature reason: [features]}."""
    spec = ctx.specs[sid]
    by = {}
    for n in spec.features:
        r = ft.struct[w][features.parse_name(n)[1]] if ft.struct else None
        if r:
            by.setdefault(r, []).append(n)
    fails = []
    if 'CADENCE_MISMATCH' in by:
        fails.append(('FEATURE_CADENCE_MISMATCH', '%d of %d features are within-window statistics of %d s scrapes; source interval %ss at window %d: %s' % (
            len(by['CADENCE_MISMATCH']), len(spec.features), inventory.REQUIRED_INTERVAL_S, view.interval_w(w), w, ', '.join(by['CADENCE_MISMATCH'][:6]))))
    if 'NOT_IN_SOURCE' in by:
        fails.append(('MISSING_FEATURES', '%d of %d features need a series family absent from this view by window %d (downstream_attempts_total): %s' % (
            len(by['NOT_IN_SOURCE']), len(spec.features), w, ', '.join(by['NOT_IN_SOURCE'][:6]))))
    iv = view.interval_w(w)
    b = view.window(w)[1] / 1e9
    if iv is not None and iv <= inventory.REQUIRED_INTERVAL_S + 1e-6 and not view.has_scrape_ts_by(b):
        # the fixed freshness rule: a 5 s view without scrape_timestamp_seconds has unverifiable freshness
        by.setdefault('STALE_SOURCE', [n for n in spec.features if not any(n in v for v in by.values())])
        fails.append(('STALE_SOURCE', 'a %s s view without scrape_timestamp_seconds by window %d: the freshness of every sample is '
                                      'unverifiable (candidate freshness rule), so no feature is evidence' % (iv, w)))
    return fails, by


def stream_gates(ctx, sid, view, ft, scan_ok=True):
    """Compatibility summary at the last window (observability and tests): ([(reason, detail)], {reason: [features]})."""
    fails = view_gates(ctx, sid)
    if not scan_ok:
        fails.append(('LEAKAGE_CHECK_FAILED', 'input scan %s: %s' % (brainview.SCAN_METHOD, '; '.join(view.scan_problems[:3]))))
    wf, by = window_gates(ctx, sid, view, ft, len(ft.windows) - 1) if ft.windows else ([], {})
    return fails + wf, by


def plan(ctx, sid, view, ft):
    """Per window: ('VIEW', e, fails, blocking) for a window inside a structural run starting at e, or
    ('ROWS', fails) for per-service records (fails = view-level gates only)."""
    vg = view_gates(ctx, sid)
    out, run = [], None
    for w in ft.windows:
        wf, by = window_gates(ctx, sid, view, ft, w)
        if wf:
            if run is None:
                run = (w, vg + wf, by)
            out.append(('VIEW',) + run)
        else:
            run = None
            out.append(('ROWS', vg))
    return out


def score_rows(ctx, sid, view, ft):
    """Run the stream's scorer over every (service, window) row of the view: {(svc, w): (score, status, contrib)}."""
    from . import models
    import numpy as np
    spec = ctx.specs[sid]
    keys = [(svc, w) for svc in view.services for w in ft.windows]
    X = [[c.value if c.value is not None else math.nan for c in ft.row(svc, spec.features, w)] for svc, w in keys]
    R = [[c.value if c.value is not None else math.nan for c in ft.row(svc, features.ROUTING, w)] for svc, w in keys]
    blk = models.block(np.array(X, dtype=float).reshape(len(keys), len(spec.features)), spec.features,
                       [_ref(None, view)] * len(keys), [w for _, w in keys], [s for s, _ in keys], np.array(R, dtype=float).reshape(len(keys), 3))
    s, st, contrib = ctx.bundles[sid].scorer.score(blk)
    return {k: (float(s[i]), int(st[i]), contrib[i] if contrib is not None else None) for i, k in enumerate(keys)}


def score_record(ctx, spec, fr, w, data_state, status, score, ns, contrib, started_at, duration_ms, produced_at):
    b = ctx.bundles[spec.stream_id]
    pe = parity.m5_sc_provenance(ctx.parity[spec.stream_id])
    golden_m5 = parity.m5_golden_pass(ctx.parity[spec.stream_id]) and (spec.threshold or {}).get('defined') is False
    if status == 'SCORED' and spec.stream_id in parity.M5_SC_STREAMS and pe is None and not golden_m5:
        # M5 scores only in SHADOW and only under one of two gate results: the pinned golden parity record
        # (parity.m5_golden_record: the stream has no threshold, so its verdict is NO_THRESHOLD, and the Brain never fuses
        # it), or the experimental evidence class named on the record, which the admission gate (contracts
        # score_admission, Mission Control odysrec) refuses as decision evidence. Under any other gate result it abstains.
        status, score, contrib = 'NOT_SCOREABLE', None, None
        ns = {'reason': 'GOLDEN_VECTOR_PARITY_UNVERIFIED',
              'detail': 'an M5 SCORED record requires the pinned golden parity record (%s) or parity_evidence (%s); '
                        'neither for this stream, so it abstains' % (os.path.basename(parity.M5_RECORD_PIN), parity.M5_SC_CLASS)}
    binding = {'brainview_sha256': fr['source']['sha256'], 'episode_ref': fr['source']['episode_ref'], 'subject': dict(fr['subject']),
               'window': {'from': fr['window']['from'], 'to': fr['window']['to']}, 'observed_through': fr['source']['observed_through']}
    thr = dict(spec.threshold)
    verdict = None
    if status == 'SCORED':
        if not thr['defined']:
            verdict = 'NO_THRESHOLD'
        else:
            high = spec.direction == 'HIGHER_IS_MORE_ANOMALOUS'
            verdict = 'ANOMALOUS' if (score > thr['value'] if high else score < thr['value']) else 'NOT_ANOMALOUS'
    method = getattr(b.scorer, 'contribution_method', None) if b.scorer is not None else None
    supported = status == 'SCORED' and contrib is not None and method is not None
    rec = {
        'schema': SCORE_SCHEMA,
        'score_id': 'sc' + fr['feature_record_id'][2:],
        'data_state': data_state,
        'mode': 'SHADOW',
        'binding': binding,
        'stream': {'stream_id': spec.stream_id, 'frozen_candidate_id': spec.candidate_name, 'kind': spec.kind, 'direction': spec.direction},
        'artifact': b.artifact,
        'feature_record': {'feature_record_id': fr['feature_record_id'], 'content_sha256': fr['seal']['content_sha256'],
                           'contract_id': fr['feature_contract']['contract_id']},
        'status': status,
        'score': score if status == 'SCORED' else None,
        'not_scoreable': ns,
        'threshold': thr,
        'verdict': verdict,
        'contributions': {'supported': bool(supported), 'method': method if supported else None,
                          'values': [{'feature': n, 'contribution': v} for n, v in (contrib or []) if math.isfinite(v)] if supported else []},
        'runtime': {'started_at': started_at, 'duration_ms': round(duration_ms, 4), 'python': common.python_version(),
                    'packages': dict(b.packages), 'platform': common.platform_id()},
        'data_quality': {'missing_fraction': fr['missingness']['missing_fraction'], 'cadence_ok': fr['source']['cadence_ok']},
        'produced_at': produced_at,
    }
    if pe is not None and status == 'SCORED':
        rec['parity_evidence'] = pe        # a non-golden evidence class, named on the record itself
    return common.seal(rec)


def _dist(vals):
    if not vals:
        return {'n': 0, 'min': None, 'p05': None, 'p50': None, 'p95': None, 'max': None, 'mean': None}
    v = sorted(vals)
    q = lambda p: v[min(len(v) - 1, int(round(p * (len(v) - 1))))]
    return {'n': len(v), 'min': v[0], 'p05': q(0.05), 'p50': q(0.5), 'p95': q(0.95), 'max': v[-1], 'mean': statistics.fmean(v)}


def _fname(rid):
    return re.sub(r'[^A-Za-z0-9._-]', '_', rid) + '.json'


def run_view(ctx, path, out_dir, episode_ref=None, data_state='REPLAY', extra_gate=None, validate=True, view=None, write=True):
    """Score one view. Returns the observability summary; obs['_records'] holds [(feature record, score record)]
    when write is False (tests). Output (write=True):
      scores/<score_id>.json, features/<feature_record_id>.json  every bound record (one file each, contract-checkable)
      samples/<stream>.{features,score}.json                     one record pair per stream (back-compatible)
      observability.json, feature-catalog.json                   per-episode summary and feature catalogue"""
    t_start = time.monotonic()
    view = view or brainview.View(path, episode_ref)
    ref = _ref(episode_ref, view)
    if data_state != 'SYNTHETIC' and view.off_catalogue:
        view.scan_problems = list(view.scan_problems) + ['series outside the arena.brainview.v1 catalogue: %s' % ', '.join(view.off_catalogue[:5])]
    if extra_gate:
        view.scan_problems = list(view.scan_problems) + [extra_gate]
    scan_ok = not view.scan_problems
    obs = {'schema': OBS_SCHEMA, 'episode_ref': ref, 'data_state': data_state, 'mode': 'SHADOW',
           'source': {'schema_version': brainview.SCHEMA, 'sha256': view.sha256, 'sample_interval_s': view.sample_interval_s,
                      'n_windows': view.n_windows, 'n_services': len(view.services), 'n_series': view.n_series,
                      'grid_alignment': view.grid, 'metrics_completeness': view.metrics_completeness,
                      'scan': {'method': brainview.SCAN_METHOD, 'result': 'PASS' if scan_ok else 'FAIL', 'problems': view.scan_problems[:10]}},
           'streams': {}, 'feature_missing_reasons': {}, 'disagreement': None, 'records': {'features': 0, 'scores': 0, 'scores_invalid': 0}}
    if write:
        for d in ('scores', 'features', 'samples'):
            os.makedirs(os.path.join(out_dir, d), exist_ok=True)
    if not scan_ok:
        # refused as a whole: the scan read every series, so no window-bound record could state what it depended on
        for sid in ctx.specs:
            obs['streams'][sid] = {'status_counts': {'SCORED': 0, 'NOT_SCOREABLE': 0}, 'reasons': {}, 'refused': 'LEAKAGE_CHECK_FAILED',
                                   'view_gates': [{'reason': 'LEAKAGE_CHECK_FAILED', 'detail': '; '.join(view.scan_problems[:3])}]}
        obs['refused'] = {'reason': 'LEAKAGE_CHECK_FAILED', 'problems': view.scan_problems[:10]}
        obs['produced_at'] = common.now_ts()
        if write:
            with open(os.path.join(out_dir, 'observability.json'), 'w') as fh:
                json.dump(obs, fh, indent=1, sort_keys=True)
        else:
            obs['_records'] = []
        return obs
    ft = features.FeatureTable(view, ctx.names)
    t_feat = time.monotonic()
    produced_at = common.now_ts()
    verdicts, kept = {}, []
    for sid, spec in ctx.specs.items():
        ts0 = time.monotonic()
        pl = plan(ctx, sid, view, ft)
        rows, err = None, None
        if any(p[0] == 'ROWS' and not p[1] for p in pl):
            try:
                rows = score_rows(ctx, sid, view, ft)
            except Exception as e:     # an inference failure is recorded per row, never hidden
                err = '%s: %s' % (type(e).__name__, str(e)[:300])
        gate_ms = (time.monotonic() - ts0) * 1000.0
        n_rows = max(1, sum(1 for svc in view.services for w in ft.windows if ft.born(svc, w)))
        per_row_ms = gate_ms / n_rows
        started = common.now_ts()
        fails_last, blocking_last = stream_gates(ctx, sid, view, ft)
        st = {'status_counts': {'SCORED': 0, 'NOT_SCOREABLE': 0}, 'reasons': {}, 'view_gates': [{'reason': r, 'detail': d} for r, d in fails_last],
              'blocking_features': blocking_last, 'view_records': [], 'runtime_ms': {'total': round(gate_ms, 3), 'per_record': round(per_row_ms, 5)},
              'cadence': {'required_interval_s': inventory.REQUIRED_INTERVAL_S, 'source_interval_s': view.sample_interval_s,
                          'cadence_ok': (view.sample_interval_s or 1e9) <= inventory.REQUIRED_INTERVAL_S},
              'parity': ctx.parity[sid][2] if ctx.parity[sid][0] else ctx.parity[sid][1],
              'artifact_sha256': ctx.bundles[sid].artifact_sha256, 'threshold_defined': spec.threshold['defined'], 'verdict_counts': {}}
        scores, mfrac, sample_done = [], [], False
        pairs = []
        for w, p in zip(ft.windows, pl):
            if p[0] == 'VIEW':
                _, e, fails, by = p
                if e != w:
                    continue
                fr = view_feature_record(ctx, spec, view, ft, e, by, ref, data_state, scan_ok, produced_at)
                ns = {'reason': fails[0][0], 'detail': ('subject VIEW: the stream cannot score this view from window %d on; ' % e +
                                                        '; '.join('%s: %s' % f for f in fails))[:2000]}
                rec = score_record(ctx, spec, fr, e, data_state, 'NOT_SCOREABLE', None, ns, None, started, gate_ms, produced_at)
                pairs.append((fr, rec, None))
                st['view_records'].append({'window': e, 'reason': ns['reason'], 'score_id': rec['score_id']})
                continue
            fails = p[1]
            for svc in view.services:
                if not ft.born(svc, w):
                    continue
                fr = feature_record(ctx, spec, view, ft, svc, w, ref, data_state, scan_ok, produced_at)
                status, score, ns, contrib = 'NOT_SCOREABLE', None, None, None
                if fails:
                    ns = {'reason': fails[0][0], 'detail': '; '.join('%s: %s' % f for f in fails)[:2000]}
                elif err:
                    ns = {'reason': 'INFERENCE_ERROR', 'detail': err}
                elif w < spec.min_window_index:
                    ns = {'reason': 'INSUFFICIENT_HISTORY', 'detail': 'window %d < min_window_index %d' % (w, spec.min_window_index)}
                elif any(f['missing_reason'] == 'STALE_SOURCE' for f in fr['features']):
                    stale = [f['name'] for f in fr['features'] if f['missing_reason'] == 'STALE_SOURCE']
                    ns = {'reason': 'STALE_SOURCE', 'detail': '%d of %d features read a stale or unverified sample (freshness rule): %s' % (
                        len(stale), len(fr['features']), ', '.join(stale[:6]))}
                else:
                    sc, code, contrib = rows[(svc, w)]
                    if code == 0 and math.isfinite(sc):
                        status, score = 'SCORED', sc
                    else:
                        r, d = MODEL_STATUS_REASON.get(code, ('INFERENCE_ERROR', 'non-finite score with status %s' % code))
                        ns = {'reason': r, 'detail': d}
                rec = score_record(ctx, spec, fr, w, data_state, status, score, ns, contrib, started, per_row_ms, produced_at)
                pairs.append((fr, rec, svc))
        for fr, rec, svc in pairs:
            if validate:
                pr = common.check(fr) + common.check(rec)
                if pr:
                    obs['records']['scores_invalid'] += 1
                    raise ValueError('invalid record %s: %s' % (fr['feature_record_id'], pr[:3]))
            if write:
                with open(os.path.join(out_dir, 'features', _fname(fr['feature_record_id'])), 'w') as fh:
                    json.dump(fr, fh, sort_keys=True)
                with open(os.path.join(out_dir, 'scores', _fname(rec['score_id'])), 'w') as fh:
                    json.dump(rec, fh, sort_keys=True)
            else:
                kept.append((fr, rec))
            obs['records']['features'] += 1
            obs['records']['scores'] += 1
            mfrac.append(fr['missingness']['missing_fraction'])
            status, ns = rec['status'], rec['not_scoreable']
            st['status_counts'][status] += 1
            if ns:
                st['reasons'][ns['reason']] = st['reasons'].get(ns['reason'], 0) + 1
            if status == 'SCORED':
                scores.append(rec['score'])
                st['verdict_counts'][rec['verdict']] = st['verdict_counts'].get(rec['verdict'], 0) + 1
                if rec['verdict'] in ('ANOMALOUS', 'NOT_ANOMALOUS'):
                    verdicts.setdefault((svc, fr['window']['index']), {})[sid] = rec['verdict']
            for f in fr['features']:
                if f['missing']:
                    obs['feature_missing_reasons'][f['missing_reason']] = obs['feature_missing_reasons'].get(f['missing_reason'], 0) + 1
            if write and not sample_done and (fr['subject']['kind'] == VIEW or fr['window']['index'] >= spec.min_window_index or fr['window']['index'] == ft.windows[-1]):
                for kind, r_ in (('features', fr), ('score', rec)):
                    with open(os.path.join(out_dir, 'samples', '%s.%s.json' % (sid, kind)), 'w') as fh:
                        json.dump(r_, fh, indent=1, sort_keys=True)
                sample_done = True
        st['missing_fraction'] = {'mean': statistics.fmean(mfrac) if mfrac else None, 'min': min(mfrac, default=None), 'max': max(mfrac, default=None)}
        st['score_distribution'] = _dist(scores)
        obs['streams'][sid] = st
    pairs_, n_cmp = {}, 0
    for v in verdicts.values():
        ids = sorted(v)
        for i in range(len(ids)):
            for j in range(i + 1, len(ids)):
                k = '%s|%s' % (ids[i], ids[j])
                d = pairs_.setdefault(k, {'n': 0, 'disagree': 0})
                d['n'] += 1
                d['disagree'] += v[ids[i]] != v[ids[j]]
                n_cmp += 1
    for d in pairs_.values():
        d['rate'] = d['disagree'] / d['n'] if d['n'] else None
    obs['disagreement'] = {'method': 'pairwise verdict disagreement on (service, window) rows where both streams are SCORED with a threshold',
                           'n_comparisons': n_cmp, 'pairs': pairs_, 'rate': (sum(d['disagree'] for d in pairs_.values()) / n_cmp) if n_cmp else None}
    obs['runtime_ms'] = {'features': round((t_feat - t_start) * 1000, 1), 'total': round((time.monotonic() - t_start) * 1000, 1)}
    obs['produced_at'] = common.now_ts()
    obs['provenance'] = {'producer': PRODUCER, 'producer_version': PRODUCER_VERSION, 'source_git_sha': ctx.git_sha}
    if write:
        with open(os.path.join(out_dir, 'feature-catalog.json'), 'w') as fh:
            json.dump(features.catalog(ctx.names, view), fh, indent=1, sort_keys=True)
        with open(os.path.join(out_dir, 'observability.json'), 'w') as fh:
            json.dump(obs, fh, indent=1, sort_keys=True)
    else:
        obs['_records'] = kept
    return obs
