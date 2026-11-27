"""Day 9 fixture projector: raw custody Prometheus exports (5 s range-query step) -> an arena.brainview.v1-shaped,
Brain-safe metric plane. HISTORICAL TRAINING-SOURCE DATA, NOT A SEALED FACTORY VIEW: a fixture proves inference
compatibility only, never detection accuracy (these are the frozen models' own training-source episodes).

Reads per episode only `prometheus-export/<family>.json` of catalogue families and `SCRAPE-TIMESTAMPS.json`
(timestamp(up) per scrape target at every step). Never DERIVED.json, SUMMARY.json, run/dataset/*.json or any
label, split, arm or fault metadata.

Projection = arena/internal/brainview/metrics.go projectSeries, plus the one catalogue extension:
  - only CATALOGUE families (histograms as _bucket/_sum/_count); every other family is not projected
  - exactly the family's label keys, each through brainview.project_label (identity patterns drop the series,
    closed sets map unknown values to "other"); pod, instance, namespace, job and __name__ are dropped
  - series with equal projected labels stay separate (never merged), samples outside [start, end] dropped, NaN/Inf
    dropped (no measurement is ever rendered as zero), samples sorted
  - `at` is the source step instant itself; values are never duplicated, interpolated or relabelled
Freshness (before labels are dropped, by the series' own scrape target = (instance, pod)): a step point is dropped
and counted when its underlying scrape is unknown, not strictly newer than the previous point's scrape, or older than
one step. Variants for incompatibility fixtures: `thin_to_window_end` keeps only the last point of each 15 s window
(the 15 s Factory sampling), `drop_families` removes whole families.
"""
import json
import math
import os

from . import brainview, common

ORIGIN = 'DAY9_CUSTODY_RAW_5S_FIXTURE'
NOTE = ('Not a sealed Factory view. Historical Day 9 training-source data (raw 5 s Prometheus exports from the custody '
        'release asset), projected to the arena.brainview.v1 metric plane. Inference-compatibility proof only: a SCORED '
        'record on this fixture says nothing about detection accuracy.')
WINDOW_S = 15


def _series_files(pe):
    """{series name: path} of the catalogue series present in one export directory."""
    out = {}
    for name in sorted(brainview.SERIES):
        p = os.path.join(pe, name + '.json')
        if os.path.isfile(p):
            out[name] = p
    return out


def scrape_index(path):
    """{(instance, pod): {step t: scrape timestamp}} from SCRAPE-TIMESTAMPS.json."""
    d = common.read_json(path)
    out = {}
    if d.get('status') != 'success':
        return out
    for r in d['data']['result']:
        m = r['metric']
        k = (m.get('instance'), m.get('pod'))
        out.setdefault(k, {}).update({float(t): float(v) for t, v in r['values']})
    return out


def _num(v):
    return int(v) if v == int(v) and abs(v) < 2 ** 53 else v


ROUTING_SLOT = __import__('re').compile(r'^r[0-9]{1,4}$')


def project(pe, start_s, n_windows, step_s=5.0, thin_to_window_end=False, drop_families=(), diagnostic=None):
    """(doc, stats) for one export directory; the view window is [start_s, start_s + 15 n_windows].
    `diagnostic` (parity attribution only, never a fixture): {'preroll_s': s} keeps samples from start_s - s,
    {'accept_routing_slots': True} keeps call_slot r<n> series the Go pattern ^c[0-9]{1,4}$ drops."""
    diagnostic = diagnostic or {}
    end_s = start_s + WINDOW_S * n_windows
    lo_s = start_s - diagnostic.get('preroll_s', 0.0)
    scr = scrape_index(os.path.join(pe, 'SCRAPE-TIMESTAMPS.json'))
    stats = {'series_in': 0, 'series_out': 0, 'series_dropped_labels': 0, 'series_dropped_by_label': {}, 'points_in_window': 0, 'points_out': 0,
             'dropped_no_scrape_timestamp': 0, 'dropped_scrape_not_newer': 0, 'dropped_scrape_older_than_step': 0,
             'dropped_non_finite': 0, 'thinned': 0, 'families_dropped': sorted(drop_families), 'source_files': {}}
    metrics = []
    for name, path in _series_files(pe).items():
        if name in drop_families or any(name.startswith(f + '_') and name[len(f):] in ('_bucket', '_sum', '_count') for f in drop_families):
            continue
        stats['source_files'][os.path.basename(path)] = common.sha256_file(path)
        d = common.read_json(path)
        if d.get('status') != 'success':
            continue
        for r in d['data']['result']:
            stats['series_in'] += 1
            m = r['metric']
            lab = {}
            ok = True
            for key in sorted(brainview.SERIES[name]):
                v = brainview.project_label(key, m.get(key))
                if v is None and key == 'call_slot' and diagnostic.get('accept_routing_slots') and ROUTING_SLOT.match(m.get(key) or ''):
                    v = m[key]
                if v is None:
                    ok = False
                    break
                lab[key] = v
            if not ok:
                stats['series_dropped_labels'] += 1
                kk = '%s=%s' % (key, 'routing-slot r<n>' if key == 'call_slot' and ROUTING_SLOT.match(m.get(key) or '') else 'invalid')
                stats['series_dropped_by_label'][kk] = stats['series_dropped_by_label'].get(kk, 0) + 1
                continue
            ts = scr.get((m.get('instance'), m.get('pod')), {})
            pts, prev = [], None
            for t, raw in sorted(((float(t), v) for t, v in r['values']), key=lambda p: p[0]):
                st = ts.get(t)
                fresh = st is not None and (prev is None or st > prev) and t - st <= step_s + 1e-9
                reason = None if fresh else ('dropped_no_scrape_timestamp' if st is None else
                                             'dropped_scrape_not_newer' if prev is not None and st <= prev else 'dropped_scrape_older_than_step')
                if st is not None:
                    prev = st if prev is None else max(prev, st)
                if not (lo_s - 1e-9 <= t <= end_s + 1e-9):
                    continue
                stats['points_in_window'] += 1
                if reason:
                    stats[reason] += 1
                    continue
                try:
                    v = float(raw)
                except (TypeError, ValueError):
                    v = math.nan
                if not math.isfinite(v):
                    stats['dropped_non_finite'] += 1
                    continue
                pts.append((t, v))
            if thin_to_window_end:
                last = {}
                for t, v in pts:
                    last[max(0, math.ceil((t - start_s) / WINDOW_S - 1e-9) - 1)] = (t, v)
                stats['thinned'] += len(pts) - len(last)
                pts = sorted(last.values())
            if not pts:
                continue
            ser = dict(lab, name=name)
            ser['samples'] = [{'at': common.format_ts_ns(int(round(t * 1e9))), 'value': _num(v)} for t, v in pts]
            metrics.append(ser)
            stats['series_out'] += 1
            stats['points_out'] += len(pts)
    metrics.sort(key=lambda s: (s['name'], s.get('service', '')))      # Go sortSeries: stable by (name, service)
    ws, we = common.format_ts_ns(int(round(start_s * 1e9))), common.format_ts_ns(int(round(end_s * 1e9)))
    dropped = stats['dropped_no_scrape_timestamp'] + stats['dropped_scrape_not_newer'] + stats['dropped_scrape_older_than_step']
    doc = {'schema_version': brainview.SCHEMA, 'window': {'start': ws, 'end': we},
           'completeness': {'metrics': ({'status': 'COMPLETE', 'covered': {'start': ws, 'end': we}} if not dropped else {'status': 'INCOMPLETE'}),
                            'logs': {'status': 'MISSING'}, 'traces': {'status': 'MISSING'}, 'kubernetes': {'status': 'MISSING'}},
           'logs': [], 'metrics': metrics, 'traces': [], 'kubernetes': {'pods': [], 'deployments': [], 'events': []}}
    return doc, stats


def canonical_bytes(doc):
    return json.dumps(doc, sort_keys=True, separators=(',', ':')).encode()


RC4_KEY_PROBLEM = 'key metrics_from at $.window is not in the brainview allowlist'


def leakage_precheck_rc(doc):
    """(verdict, problems, stats): the pinned precheck on the view; when its ONLY problem is the RC-4 key
    window.metrics_from (unknown to the pinned allowlist), it is re-run on the view without that key and, if that
    passes, the verdict is PASS_RC4 (the key itself is validated by brainview.scan: a timestamp <= start and at most
    15 s before it). Any other problem is FAIL."""
    problems, stats = leakage_precheck(doc)
    if not problems:
        return 'PASS', problems, stats
    if problems == [RC4_KEY_PROBLEM] and doc.get('window', {}).get('metrics_from'):
        d2 = dict(doc, window={k: v for k, v in doc['window'].items() if k != 'metrics_from'})
        p2, st2 = leakage_precheck(d2)
        if not p2 and not brainview.scan(doc):
            return 'PASS_RC4', problems, stats
    return 'FAIL', problems, stats


def leakage_precheck(doc):
    """ops/factory/v2/baseline_observer.leakage_precheck, imported read-only: (problems, stats)."""
    import sys
    p = os.path.join(common.REPO, 'ops', 'factory')
    if p not in sys.path:
        sys.path.insert(0, p)
    from v2 import baseline_observer as bo
    return bo.leakage_precheck(doc)


# ================================================================ candidate shape (RC-1..RC-4), Go-Marshal bytes
SERIES_FIELDS = ('name', 'service', 'endpoint', 'status', 'call_slot', 'queue_slot', 'datastore_slot', 'kind', 'op', 'outcome',
                 'reason', 'attempt', 'le')      # MetricSeries json field order (all but name/service omitempty)
RC_ORIGIN = 'DAY9_CUSTODY_RAW_5S_FIXTURE_RC'
RC_NOTE = ('Not a sealed Factory view. Historical Day 9 training-source data (raw 5 s Prometheus exports from the custody '
           'release asset), projected to the CANDIDATE arena.brainview.v1 shape (RC-1..RC-4). Inference-compatibility proof '
           'only: a SCORED record on this fixture says nothing about detection accuracy.')
PREROLL_S = 15.0


def go_time(ns):
    """Go time.Time MarshalJSON (RFC 3339 with nanoseconds, trailing zeros trimmed), UTC."""
    s = common.format_ts_ns(ns)
    if '.' in s:
        base, frac = s[:-1].split('.')
        frac = frac.rstrip('0')
        s = base + ('.' + frac if frac else '') + 'Z'
    return s


def go_float(v):
    """Go encoding/json float64: shortest round-trip digits, 'f' notation unless |v| < 1e-6 or >= 1e21."""
    if v == 0:
        return '-0' if math.copysign(1.0, v) < 0 else '0'
    a = abs(v)
    r = repr(float(v))
    if a < 1e-6 or a >= 1e21:
        mant, _, exp = r.partition('e')
        e = int(exp)
        return '%se%s%02d' % (mant, '-' if e < 0 else '+', abs(e)) if abs(e) >= 10 else '%se%s%d' % (mant, '-' if e < 0 else '+', abs(e))
    import decimal
    s = format(decimal.Decimal(r), 'f')
    if '.' in s:
        s = s.rstrip('0').rstrip('.')
    return s


def go_json(x):
    """Compact JSON in insertion order with Go number/escaping rules (SetEscapeHTML(false))."""
    if isinstance(x, dict):
        return '{' + ','.join(json.dumps(k, ensure_ascii=False) + ':' + go_json(v) for k, v in x.items()) + '}'
    if isinstance(x, (list, tuple)):
        return '[' + ','.join(go_json(v) for v in x) + ']'
    if isinstance(x, bool):
        return 'true' if x else 'false'
    if x is None:
        return 'null'
    if isinstance(x, int):
        return str(x)
    if isinstance(x, float):
        return go_float(x)
    return json.dumps(x, ensure_ascii=False)


def _go_series(lab, name, pts):
    s = {'name': name, 'service': lab.get('service', '')}
    for k in SERIES_FIELDS[2:]:
        if lab.get(k):
            s[k] = lab[k]
    s['samples'] = [{'at': go_time(int(round(t * 1e9))), 'value': float(v)} for t, v in pts]
    return s


def go_marshal(doc):
    """The bytes arena/internal/brainview.Marshal would write for this metric-only view (struct field order, sorted
    series: name, service, then the series' own JSON bytes; samples by time then value)."""
    return go_json(doc).encode()


def project_rc(pe, start_s, n_windows, thin_to_window_end=False, drop_families=(), stale_run=None):
    """(doc, stats) in the candidate shape: window [start_s, start_s + 15 n] with metrics_from = start_s - 15 s; every
    catalogue family incl. RC-1 attempts and RC-3 r<n> slots; RC-2 scrape_timestamp_seconds per pod = SCRAPE-TIMESTAMPS
    timestamp(up) of that pod's scrape target at the step points of the same pod's inflight_requests series (a join on
    the same scrape, not a measurement of inflight_requests). No sample is dropped for freshness (the Go collector does
    not drop; consumers apply the freshness rule). stale_run = (service, from_s, to_s): SYNTHETIC edit, the service's
    scrape timestamps in that range re-read the previous scrape."""
    lo_s, end_s = start_s - PREROLL_S, start_s + WINDOW_S * n_windows
    scr = scrape_index(os.path.join(pe, 'SCRAPE-TIMESTAMPS.json'))
    stats = {'series_in': 0, 'series_out': 0, 'series_dropped_labels': 0, 'series_dropped_by_label': {}, 'points_out': 0,
             'preroll_points': 0, 'dropped_non_finite': 0, 'thinned': 0, 'families_dropped': sorted(drop_families),
             'scrape_ts_series': 0, 'scrape_ts_points': 0, 'scrape_ts_unjoined_points': 0, 'synthetic_stale_points': 0, 'source_files': {}}
    out = []

    def keep_pts(raw_values):
        pts = []
        for t, raw in sorted(((float(t), v) for t, v in raw_values), key=lambda p: p[0]):
            if not (lo_s - 1e-9 <= t <= end_s + 1e-9):
                continue
            try:
                v = float(raw)
            except (TypeError, ValueError):
                v = math.nan
            if not math.isfinite(v):
                stats['dropped_non_finite'] += 1
                continue
            pts.append((t, v))
        return pts

    def thin(pts):
        if not thin_to_window_end:
            return pts
        last = {}
        for t, v in pts:
            last[math.ceil((t - start_s) / WINDOW_S - 1e-9) - 1] = (t, v)
        stats['thinned'] += len(pts) - len(last)
        return sorted(last.values())

    files = _series_files(pe)
    for name, path in files.items():
        if name in drop_families or any(name.startswith(f + '_') and name[len(f):] in ('_bucket', '_sum', '_count') for f in drop_families):
            continue
        if name == brainview.SCRAPE_TS:
            continue
        stats['source_files'][os.path.basename(path)] = common.sha256_file(path)
        d = common.read_json(path)
        if d.get('status') != 'success':
            continue
        for r in d['data']['result']:
            stats['series_in'] += 1
            m = r['metric']
            lab, ok = {}, True
            for key in sorted(brainview.SERIES[name]):
                v = brainview.project_label(key, m.get(key))
                if v is None:
                    ok = False
                    stats['series_dropped_by_label']['%s=invalid' % key] = stats['series_dropped_by_label'].get('%s=invalid' % key, 0) + 1
                    break
                lab[key] = v
            if not ok:
                stats['series_dropped_labels'] += 1
                continue
            pts = keep_pts(r['values'])
            if name == 'inflight_requests' and brainview.SCRAPE_TS not in drop_families:
                ts = scr.get((m.get('instance'), m.get('pod')), {})
                sp = []
                for t, _ in pts:
                    if t in ts:
                        sp.append((t, ts[t]))
                    else:
                        stats['scrape_ts_unjoined_points'] += 1
                if stale_run and lab['service'] == stale_run[0]:
                    prev = None
                    for i, (t, s) in enumerate(sp):
                        if prev is not None and stale_run[1] <= t <= stale_run[2]:
                            sp[i] = (t, prev)
                            stats['synthetic_stale_points'] += 1
                        prev = sp[i][1]
                sp = thin(sp)
                if sp:
                    out.append(_go_series({'service': lab['service']}, brainview.SCRAPE_TS, sp))
                    stats['scrape_ts_series'] += 1
                    stats['scrape_ts_points'] += len(sp)
            pts = thin(pts)
            if not pts:
                continue
            out.append(_go_series(lab, name, pts))
            stats['series_out'] += 1
            stats['points_out'] += len(pts)
            stats['preroll_points'] += sum(1 for t, _ in pts if t < start_s)
    if brainview.SCRAPE_TS not in drop_families:
        stats['source_files']['SCRAPE-TIMESTAMPS.json'] = common.sha256_file(os.path.join(pe, 'SCRAPE-TIMESTAMPS.json'))
    for s_ in out:
        s_['samples'].sort(key=lambda x: (common.parse_ts_ns(x['at']), x['value']))
    out.sort(key=lambda s_: (s_['name'], s_['service'], go_json(s_).encode()))
    ws, we, mf = (go_time(int(round(x * 1e9))) for x in (start_s, end_s, lo_s))
    doc = {'schema_version': brainview.SCHEMA, 'window': {'start': ws, 'end': we, 'metrics_from': mf},
           'completeness': {'logs': {'status': 'MISSING'}, 'metrics': {'status': 'COMPLETE', 'covered': {'start': ws, 'end': we}},
                            'traces': {'status': 'MISSING'}, 'kubernetes': {'status': 'MISSING'}},
           'logs': [], 'metrics': out, 'traces': [], 'kubernetes': {'pods': [], 'deployments': [], 'events': []}}
    return doc, stats
