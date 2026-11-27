"""Topology- and scale-aware episode features (odys.factory.v2.features.v1), offline, stdlib only, pure functions.

Input: one sealed episode's parsed evidence (the dataset provider, tools/dataset_provider.py, verifies and reads it):
  world      the generator's public world description (WorldFiles world.json of the sealed materialized world): services, edges
             (sync / async with queue), queues, datastores, entry services, regime, load profile
  windows    from the fault journals' applied_at / removed_at, the manifest recovery phase and the observation window:
             healthy   [baseline.start, first applied_at)           same-episode healthy reference
             fault     [first applied_at, last removed_at]
             recovery  (last removed_at, last recovery.end]
             post      (last recovery.end, observation.end]
  series     Prometheus samples [(t, value)] per label set (the sealed baseline + final captures, one clock: unix seconds)
  logs/traces/events   per-record timestamps (RFC 3339, the same UTC clock), counted per window

Rules (project rule L: missing is never upgraded):
  - nothing is interpolated: a counter increase uses only adjacent REAL samples at most max_gap_s apart (telemetry_quality's
    gap tolerance from the same episode's healthy scrape gaps); a pair across a longer gap is unobservable and is skipped;
  - a counter decrease is a reset (Prometheus semantics): the increase is the new value; resets are counted per window;
  - a window with no usable sample pair gives None (MISSING), never 0; a window whose pairs show no increase gives 0.0 (a
    measured zero); ratios with a zero or missing denominator are None;
  - timestamps that do not parse or fall outside the episode span (+- one max_gap) are counted as bad_timestamps and dropped;
  - ingestion lag: seconds from a window's end to the newest sample at or before it (a stale tail is reported, not filled).

No service name or count is fixed: every per-service row is keyed by the names the world declares, aggregates are normalized by
the world's own service count / edges, and the 'distance from the fault target' features are LABEL-CONDITIONED (they need the
evaluator-side target) and are emitted apart from the observational features, never as Brain inputs.

'affected' is data-relative, not a threshold: a service is affected when its fault-window value lies outside the envelope (min..max)
of its own healthy-window per-interval values; it is recovered when its post-recovery value is back inside that envelope.
"""
import collections
import math

from . import common, compound

SCHEMA = common.schema('features')          # odys.factory.v2.features.v1
OK_STATUS = ('2', '3')
WINDOWS = ('healthy', 'fault', 'recovery', 'post')


def ts(x):
    try:
        return compound.ts(x)
    except (TypeError, ValueError, IndexError):
        return None


# ---------------------------------------------------------------- topology
def topology(world):
    """Structure of the world (no fault knowledge): counts, graph edges, async / queue structure, datastores, depth, components."""
    w = world or {}
    svcs = [s.get('name') for s in w.get('services') or [] if s.get('name')]
    edges = []
    for e in w.get('edges') or []:
        if e.get('from') and e.get('to'):
            edges.append({'from': e['from'], 'to': e['to'], 'kind': 'async' if str(e.get('kind', '')).startswith('async') else 'sync',
                          'queue': e.get('queue')})
    for s in w.get('services') or []:            # front-door routes are request edges too
        for r in (s.get('slots') or {}).get('routes') or []:
            for t in r.get('targets') or []:
                edges.append({'from': s['name'], 'to': t, 'kind': 'route', 'queue': None})
    ds = []
    for d in w.get('datastores') or []:
        ds.append({'name': d.get('name'), 'kind': d.get('kind'), 'services': sorted(d.get('services') or [])})
    for d in ds:
        for s in d['services']:
            edges.append({'from': s, 'to': d['name'], 'kind': 'datastore', 'queue': None})
    edges = sorted({(e['from'], e['to'], e['kind'], e['queue'] or '') for e in edges})
    edges = [{'from': a, 'to': b, 'kind': k, 'queue': q or None} for a, b, k, q in edges]
    n = len(svcs)
    entry = sorted(set((w.get('traffic') or {}).get('entry_services') or w.get('entry_services') or []))
    svc_edges = [e for e in edges if e['kind'] in ('sync', 'async', 'route')]
    adj = collections.defaultdict(set)
    for e in svc_edges:
        adj[e['from']].add(e['to'])
    # longest request chain from the entries over sync / route edges (DAG in the generator; cycles are guarded)
    def depth(v, seen):
        best = 0
        for t in adj.get(v, ()):
            if t in seen:
                continue
            best = max(best, 1 + depth(t, seen | {t}))
        return best
    sync_adj = collections.defaultdict(set)
    for e in svc_edges:
        if e['kind'] in ('sync', 'route'):
            sync_adj[e['from']].add(e['to'])
    def sdepth(v, seen):
        return max([1 + sdepth(t, seen | {t}) for t in sync_adj.get(v, ()) if t not in seen] or [0])
    und = collections.defaultdict(set)
    for e in edges:
        und[e['from']].add(e['to'])
        und[e['to']].add(e['from'])
    comps, seen = 0, set()
    for v in svcs:
        if v in seen:
            continue
        comps += 1
        stack = [v]
        while stack:
            x = stack.pop()
            if x in seen:
                continue
            seen.add(x)
            stack.extend(und.get(x, ()))
    kinds = collections.Counter(e['kind'] for e in edges)
    return {'service_count': n, 'services': sorted(svcs), 'entry_services': entry,
            'edge_counts': dict(sorted(kinds.items())), 'edges': edges,
            'density': (kinds.get('sync', 0) + kinds.get('async', 0) + kinds.get('route', 0)) / float(n * (n - 1)) if n > 1 else None,
            'async_ratio': kinds.get('async', 0) / float(kinds.get('sync', 0) + kinds.get('async', 0))
            if kinds.get('sync', 0) + kinds.get('async', 0) else None,
            'queues': [{'name': q.get('name'), 'producer': q.get('producer'), 'consumer': q.get('consumer')} for q in w.get('queues') or []],
            'async_transport': (w.get('async_transport') or {}).get('provider'),
            'datastores': ds, 'datastore_kinds': dict(collections.Counter(d['kind'] for d in ds)),
            'max_request_depth': max([depth(e, {e}) for e in entry] or [0]),
            'max_sync_depth': max([sdepth(e, {e}) for e in entry] or [0]),
            'connected_components': comps, 'regime': w.get('regime'),
            'load_profile': (w.get('load_profile') or {}).get('load_profile') if isinstance(w.get('load_profile'), dict) else w.get('load_profile'),
            'seed': w.get('seed'), 'generator_sha': w.get('generator_sha')}


def distances(topo, sources):
    """Undirected hop distance of every service / resource from the nearest source (None = unreachable)."""
    und = collections.defaultdict(set)
    for e in topo['edges']:
        und[e['from']].add(e['to'])
        und[e['to']].add(e['from'])
        if e.get('queue'):                         # an async edge also touches its queue
            und[e['from']].add(e['queue'])
            und[e['queue']].add(e['to'])
    dist, frontier = {}, [s for s in sources if s]
    for s in frontier:
        dist[s] = 0
    while frontier:
        nxt = []
        for x in frontier:
            for y in und.get(x, ()):
                if y not in dist:
                    dist[y] = dist[x] + 1
                    nxt.append(y)
        frontier = nxt
    return {v: dist.get(v) for v in topo['services']}


# ---------------------------------------------------------------- windows
def windows(manifest, journals, observation_window=None):
    """{name: [a, b] | None} plus per-fault windows and reasons for any window that cannot be dated (left None, never guessed)."""
    ph = (manifest or {}).get('phases') or {}
    why = []
    bl = ph.get('baseline') or {}
    ob = ph.get('observation') or {}
    applied = [ts(j.get('applied_at')) for j in journals]
    removed = [ts(j.get('removed_at')) for j in journals]
    if not journals:
        why.append('no fault journal: fault / recovery windows cannot be dated')
    if any(a is None for a in applied):
        why.append('a fault journal has no parseable applied_at')
    if any(r is None for r in removed):
        why.append('a fault journal has no parseable removed_at (fault removal unverified)')
    a0 = min([a for a in applied if a is not None] or [None]) if journals and all(a is not None for a in applied) else None
    r1 = max(removed) if journals and all(r is not None for r in removed) else None
    rec_end = [ts((f.get('recovery') or {}).get('end')) for f in ph.get('faults') or []]
    re1 = max(rec_end) if rec_end and all(x is not None for x in rec_end) else None
    if re1 is None:
        why.append('the manifest records no recovery end for every fault')
    obs_end = ts((observation_window or {}).get('end')) or ts(ob.get('end'))
    b0 = ts(bl.get('start')) or ts(ob.get('start'))
    w = {'healthy': [b0, a0] if b0 is not None and a0 is not None and a0 > b0 else None,
         'fault': [a0, r1] if a0 is not None and r1 is not None and r1 > a0 else None,
         'recovery': [r1, re1] if r1 is not None and re1 is not None and re1 > r1 else None,
         'post': [re1, obs_end] if re1 is not None and obs_end is not None and obs_end > re1 else None}
    if w['healthy'] is None:
        why.append('no healthy reference window (baseline start before the first applied_at)')
    per = []
    for j in journals:
        per.append({'fault_id': j.get('fault_id'), 'applied_at': j.get('applied_at'), 'removed_at': j.get('removed_at'),
                    'window': [ts(j.get('applied_at')), ts(j.get('removed_at'))]})
    return {'windows': w, 'per_fault': per, 'reasons': why,
            'span': [b0, obs_end] if b0 is not None and obs_end is not None else None}


# ---------------------------------------------------------------- series arithmetic
def pairs(samples, a, b, max_gap):
    """Adjacent REAL sample pairs with both ends inside [a, b] and at most max_gap apart."""
    s = [(t, v) for t, v in samples if a - 1e-6 <= t <= b + 1e-6]
    return [(s[i], s[i + 1]) for i in range(len(s) - 1) if s[i + 1][0] - s[i][0] <= max_gap + 1e-6]


def increase(samples, a, b, max_gap):
    """(increase or None, covered seconds, resets) of a counter over [a, b]."""
    ps = pairs(samples, a, b, max_gap)
    if not ps:
        return None, 0.0, 0
    inc, cov, resets = 0.0, 0.0, 0
    for (t0, v0), (t1, v1) in ps:
        if v1 < v0:
            resets += 1
            inc += v1
        else:
            inc += v1 - v0
        cov += t1 - t0
    return inc, cov, resets


def interval_rates(samples, a, b, max_gap):
    return [((v1 - v0) if v1 >= v0 else v1) / (t1 - t0) for (t0, v0), (t1, v1) in pairs(samples, a, b, max_gap) if t1 > t0]


def hist_quantile(buckets, q):
    """Prometheus histogram_quantile over {le: count} cumulative increases; None when no observation."""
    items = sorted(((float('inf') if k in ('+Inf', 'inf') else float(k)), v) for k, v in buckets.items() if v is not None)
    if not items or items[-1][1] <= 0:
        return None
    total = items[-1][1]
    rank = q * total
    prev_le, prev_c = 0.0, 0.0
    for le, c in items:
        if c >= rank:
            if math.isinf(le):
                return prev_le
            return prev_le + (le - prev_le) * ((rank - prev_c) / (c - prev_c) if c > prev_c else 0.0)
        prev_le, prev_c = le, c
    return prev_le


def _div(a, b):
    return None if a is None or b in (None, 0) else a / b


# ---------------------------------------------------------------- the feature record
def _by_label(series, name, key):
    out = collections.defaultdict(list)
    for lab, smp in series:
        if lab.get('__name__') == name:
            out[lab.get(key)].append((lab, smp))
    return out


def extract(world, wins, series, max_gap, logs=None, traces=None, events=None, targets=None, quantile=0.95):
    """The odys.factory.v2.features.v1 record. series = [(labels, [(t, v)])] (sorted samples, parsed, bad timestamps removed by
    the caller and counted in `quality`)."""
    topo = topology(world)
    W = wins['windows']
    names = topo['services']
    per = {}
    req = _by_label(series, 'http_requests_total', 'service')
    hist = _by_label(series, 'http_request_duration_seconds_bucket', 'service')
    for s in names:
        row = {}
        for wn in WINDOWS:
            w = W.get(wn)
            if w is None:
                row[wn] = None
                continue
            tot = err = None
            resets, cov = 0, []
            for lab, smp in req.get(s, []):
                inc, c, r = increase(smp, w[0], w[1], max_gap)
                resets += r
                if inc is None:
                    continue
                cov.append(c)
                tot = (tot or 0.0) + inc
                if not str(lab.get('status', '')).startswith(OK_STATUS):
                    err = (err or 0.0) + inc
            if tot is not None and err is None:
                err = 0.0                                   # measured: requests seen, none non-2xx/3xx
            covered = max(cov) if cov else 0.0
            bk = collections.defaultdict(float)
            seen_b = False
            for lab, smp in hist.get(s, []):
                inc, _, _ = increase(smp, w[0], w[1], max_gap)
                if inc is not None:
                    seen_b = True
                    bk[lab.get('le')] += inc
            row[wn] = {'requests': tot, 'errors': err, 'covered_s': covered, 'counter_resets': resets,
                       'rps': _div(tot, covered), 'error_rate': _div(err, tot),
                       'latency_p%d_s' % int(quantile * 100): hist_quantile(bk, quantile) if seen_b else None}
        h = row.get('healthy') or {}
        hw = W.get('healthy')
        env = interval_envelope(req.get(s, []), hist.get(s, []), hw, max_gap, quantile) if hw else {}
        for wn in ('fault', 'recovery', 'post'):
            x = row.get(wn)
            if x is None:
                continue
            lk = 'latency_p%d_s' % int(quantile * 100)
            x['throughput_rel_healthy'] = _div(x['rps'], h.get('rps'))
            x['latency_rel_healthy'] = _div(x[lk], h.get(lk))
            x['error_rate_delta'] = None if x['error_rate'] is None or h.get('error_rate') is None else x['error_rate'] - h['error_rate']
        row['healthy_envelope'] = env
        per[s] = row
    lk = 'latency_p%d_s' % int(quantile * 100)

    def agg(wn, svcs):
        rows = [per[s][wn] for s in svcs if per.get(s) and per[s].get(wn)]
        tot = [r['requests'] for r in rows if r['requests'] is not None]
        err = [r['errors'] for r in rows if r['errors'] is not None]
        return {'services_observed': len(tot), 'services': len(svcs), 'requests': sum(tot) if tot else None,
                'error_rate': _div(sum(err) if err else None, sum(tot) if tot else None),
                'mean_latency_rel_healthy': _mean([r.get('latency_rel_healthy') for r in rows]),
                'mean_throughput_rel_healthy': _mean([r.get('throughput_rel_healthy') for r in rows])}
    entry = topo['entry_services'] or names
    agg_rows = {wn: {'all': agg(wn, names), 'entry_critical_path': agg(wn, entry)} for wn in WINDOWS if W.get(wn)}
    for wn, a in agg_rows.items():
        hr = (agg_rows.get('healthy') or {}).get('all', {})
        a['all']['aggregate_rps'] = _sum_rps(per, names, wn)
        a['all']['workload_normalized_throughput'] = _div(a['all']['aggregate_rps'], _sum_rps(per, names, 'healthy'))
        a['all']['rps_per_service'] = _div(a['all']['aggregate_rps'], topo['service_count'])
    # queues: depth growth relative to consumption. The runtime labels queue metrics by the CONSUMER service (+ queue_slot); the
    # world's queue table maps consumer -> queue. A depth sample whose queue_depth_known is 0 at that instant is unknown, not zero.
    qd = _by_label(series, 'queue_depth', 'service')
    qk = _by_label(series, 'queue_depth_known', 'service')
    qc = _by_label(series, 'queue_consume_duration_seconds_count', 'service')
    qname = {x['consumer']: x['name'] for x in topo['queues'] if x.get('consumer') and x.get('name')}
    queues = {}
    for svc in sorted(set(k for k in list(qd) + list(qc) if k) | set(qname)):
        unknown = {t for _, smp in qk.get(svc, []) for t, v in smp if v == 0}
        qrow = {'queue': qname.get(svc), 'consumer': svc}
        for wn in WINDOWS:
            w = W.get(wn)
            if w is None:
                continue
            depth = sorted((t, v) for _, smp in qd.get(svc, []) for t, v in smp if w[0] <= t <= w[1] and t not in unknown)
            cons = None
            for _, smp in qc.get(svc, []):
                inc, _, _ = increase(smp, w[0], w[1], max_gap)
                if inc is not None:
                    cons = (cons or 0.0) + inc
            growth = depth[-1][1] - depth[0][1] if len(depth) >= 2 else None
            qrow[wn] = {'depth_first': depth[0][1] if depth else None, 'depth_last': depth[-1][1] if depth else None,
                        'depth_max': max(v for _, v in depth) if depth else None, 'depth_growth': growth, 'consumed': cons,
                        'growth_rel_consumption': _div(growth, cons) if growth is not None else None,
                        'depth_samples': len(depth), 'depth_unknown_samples': sum(1 for t in unknown if w[0] <= t <= w[1])}
        queues[qname.get(svc) or ('consumer:' + svc)] = qrow
    lag = {}
    allt = sorted({t for _, smp in series for t, _ in smp})
    for wn in WINDOWS:
        w = W.get(wn)
        if w is None or not allt:
            continue
        before = [t for t in allt if t <= w[1] + 1e-6]
        lag[wn] = (w[1] - before[-1]) if before else None
    obs = {'logs': _count(logs, W), 'traces': _count(traces, W), 'events': _count(events, W)}
    # recovery relative to the affected structure (data-relative envelope; see module doc)
    affected, recovered = [], []
    keys = (('rps', 'rps'), ('error_rate', 'error_rate'), ('latency', lk))
    for s in names:
        env = per[s].get('healthy_envelope') or {}
        f, p = per[s].get('fault'), per[s].get('post') or per[s].get('recovery')
        if not f:
            continue
        out_of = [ek for ek, fk in keys if env.get(ek) and f.get(fk) is not None and not env[ek][0] <= f[fk] <= env[ek][1]]
        if out_of:
            affected.append(s)
            if p and all(p.get(fk) is not None and env[ek][0] <= p[fk] <= env[ek][1] for ek, fk in keys if ek in out_of):
                recovered.append(s)
    rec_struct = {'affected_services': affected, 'affected_share': _div(float(len(affected)), topo['service_count']),
                  'recovered_affected_share': _div(float(len(recovered)), len(affected)) if affected else None,
                  'rule': 'affected = a fault-window rps / error rate / p95 outside the service own healthy per-scrape-interval '
                          'envelope (min..max); recovered = every such value back inside it after recovery'}
    label_cond = None
    if targets:
        dist = distances(topo, targets)
        by_d = collections.defaultdict(list)
        for s in names:
            d = dist.get(s)
            by_d['unreachable' if d is None else str(d) if d < 3 else '3+'].append(s)
        label_cond = {'targets': sorted(targets), 'distance': dist, 'by_distance': {}}
        for k, svcs in sorted(by_d.items()):
            label_cond['by_distance'][k] = {wn: agg(wn, svcs) for wn in ('fault', 'recovery', 'post') if W.get(wn)}
            label_cond['by_distance'][k]['affected'] = sorted(set(svcs) & set(affected))
        label_cond['note'] = ('LABEL-CONDITIONED: computed with the evaluator-side fault target; for evaluation and labelling only, '
                              'never a Brain input')
    return {'schema': SCHEMA, 'topology': {k: v for k, v in topo.items() if k != 'edges'}, 'graph_edges': topo['edges'],
            'windows': W, 'window_reasons': wins['reasons'], 'per_fault_windows': wins['per_fault'],
            'per_service': per, 'aggregate': agg_rows, 'queues': queues, 'ingestion_lag_s': lag, 'observations': obs,
            'recovery_structure': rec_struct, 'label_conditioned': label_cond,
            # review 1 MAJOR-2: the fault / recovery / post windows are cut at the fault journals' applied_at / removed_at
            # (injection ground truth), so every windowed feature is LABEL-ALIGNED: for evaluation, labelling and offline
            # analysis only, never a Brain or model INPUT. A label-free representation (fixed clock windows) is required
            # before any model consumes these records.
            'label_alignment': {'status': 'LABEL_ALIGNED', 'window_source': 'fault journal applied_at / removed_at',
                                'model_input_allowed': False},
            'parameters': {'max_gap_s': max_gap, 'quantile': quantile}}


def _sum_rps(per, names, wn):
    xs = [per[s][wn]['rps'] for s in names if per.get(s) and per[s].get(wn) and per[s][wn].get('rps') is not None]
    return sum(xs) if xs else None


def interval_envelope(req, hist, w, max_gap, q):
    """Per-scrape-interval healthy [min, max] of rps, error rate and the q-latency of one service (adjacent real samples only)."""
    by_t = collections.defaultdict(lambda: [0.0, 0.0])
    for lab, smp in req:
        bad = not str(lab.get('status', '')).startswith(OK_STATUS)
        for (t0, v0), (t1, v1) in pairs(smp, w[0], w[1], max_gap):
            inc = (v1 - v0) if v1 >= v0 else v1
            by_t[(t0, t1)][0] += inc
            by_t[(t0, t1)][1] += inc if bad else 0.0
    rps = [n / (k[1] - k[0]) for k, (n, _) in by_t.items() if k[1] > k[0]]
    er = [e / n for n, e in by_t.values() if n > 0]
    hb = collections.defaultdict(lambda: collections.defaultdict(float))
    for lab, smp in hist:
        for (t0, v0), (t1, v1) in pairs(smp, w[0], w[1], max_gap):
            hb[(t0, t1)][lab.get('le')] += (v1 - v0) if v1 >= v0 else v1
    lat = [x for x in (hist_quantile(b, q) for b in hb.values()) if x is not None]
    return {'rps': [min(rps), max(rps)] if rps else None, 'error_rate': [min(er), max(er)] if er else None,
            'latency': [min(lat), max(lat)] if lat else None, 'intervals': len(by_t)}


def _mean(xs):
    xs = [x for x in xs if x is not None]
    return sum(xs) / len(xs) if xs else None


def _count(recs, W):
    """recs = [(t or None, is_error)] -> per window {records, errors} (None when the source is absent), plus bad timestamps."""
    if recs is None:
        return None
    out = {'total': len(recs), 'bad_timestamps': sum(1 for t, _ in recs if t is None)}
    for wn in WINDOWS:
        w = W.get(wn)
        if w is None:
            continue
        inw = [e for t, e in recs if t is not None and w[0] <= t <= w[1]]
        out[wn] = {'records': len(inw), 'errors': sum(1 for e in inw if e),
                   'records_per_s': len(inw) / (w[1] - w[0]) if w[1] > w[0] else None}
    return out
